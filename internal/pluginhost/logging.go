package pluginhost

import (
	"bytes"
	"fmt"
	"io"
	"strings"
	"sync"

	"github.com/hashicorp/go-hclog"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

const (
	// stderrName is what the host calls the plugin to go-plugin. go-plugin names
	// the logger of the plugin's standard error after it.
	stderrName = "stderr"

	maxLineLength  = 64 << 10
	tailLines      = 10
	tailLineLength = 500
)

// newHCLogger returns the logger for go-plugin. Everything it gets ends up in
// logger.
func newHCLogger(logger *zap.Logger) hclog.Logger {
	level := hclog.Error
	for zapLevel, hclogLevel := range map[zapcore.Level]hclog.Level{
		zapcore.DebugLevel: hclog.Trace, zapcore.InfoLevel: hclog.Info, zapcore.WarnLevel: hclog.Warn,
	} {
		if logger.Core().Enabled(zapLevel) {
			level = min(level, hclogLevel)
		}
	}
	l := hclog.NewInterceptLogger(&hclog.LoggerOptions{Level: level, Output: io.Discard})
	l.RegisterSink(&zapSink{logger: logger})
	return l
}

// zapSink passes hclog messages on to zap.
type zapSink struct {
	logger *zap.Logger
}

// Accept implements hclog.SinkAdapter.
func (s *zapSink) Accept(name string, level hclog.Level, msg string, args ...any) {
	fromPlugin := name == stderrName
	zapLevel := zapcore.DebugLevel
	switch level {
	case hclog.Trace:
		if !fromPlugin {
			return // go-plugin reports every chunk of output it copies.
		}
	case hclog.Info:
		zapLevel = zapcore.InfoLevel
	case hclog.Warn:
		zapLevel = zapcore.WarnLevel
	case hclog.Error:
		zapLevel = zapcore.ErrorLevel
	}
	source := "go-plugin"
	if fromPlugin {
		source = "plugin " + stderrName
	}
	// A plugin picks the names of its fields. In a group of their own they cannot
	// clash with those of the log entry.
	details := make([]zap.Field, 0, len(args)/2)
	for i := 0; i+1 < len(args); i += 2 {
		if !fromPlugin && args[i] == "plugin" {
			continue // That is stderrName, and the entry names the plugin already.
		}
		details = append(details, zap.Any(fmt.Sprint(args[i]), args[i+1]))
	}
	fields := []zap.Field{zap.String("source", source)}
	if len(details) > 0 {
		fields = append(fields, zap.Dict("details", details...))
	}
	s.logger.Log(zapLevel, msg, fields...)
}

// lineWriter cuts what is written to it into lines. It cuts lines that are too
// long into pieces.
type lineWriter struct {
	emit func(line string)

	mu      sync.Mutex
	pending []byte
}

// Write implements io.Writer. It never fails.
func (w *lineWriter) Write(data []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.pending = append(w.pending, data...)
	for {
		end := bytes.IndexByte(w.pending, '\n')
		next := end + 1
		if end < 0 || end > maxLineLength {
			if len(w.pending) < maxLineLength {
				return len(data), nil
			}
			end, next = maxLineLength, maxLineLength
		}
		w.line(end)
		w.pending = w.pending[next:]
	}
}

// flush emits what came after the last newline.
func (w *lineWriter) flush() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.line(len(w.pending))
	w.pending = nil
}

func (w *lineWriter) line(end int) {
	if line := strings.TrimRight(string(w.pending[:end]), "\r"); line != "" {
		w.emit(line)
	}
}

// tail keeps the last lines of a plugin's standard error, for the error that
// says why the plugin died.
type tail struct {
	mu    sync.Mutex
	lines []string
}

func (t *tail) add(line string) {
	// The plugin side of go-plugin logs its progress there, which explains nothing.
	if strings.HasPrefix(line, `{"@level":"debug"`) || strings.HasPrefix(line, `{"@level":"trace"`) {
		return
	}
	if len(line) > tailLineLength {
		line = strings.ToValidUTF8(line[:tailLineLength], "") + "..."
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.lines) == tailLines {
		t.lines = t.lines[1:]
	}
	t.lines = append(t.lines, line)
}

func (t *tail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return strings.Join(t.lines, "\n")
}
