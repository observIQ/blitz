package blitzplugin

import (
	"context"
	"log"
	"log/slog"

	"github.com/hashicorp/go-hclog"
)

// useLogger makes slog and log write in the format that go-plugin reads, so that
// Blitz knows the level of each line. It leaves alone what the author has set up.
func useLogger(logger hclog.Logger) {
	if slog.Default() != initialLogger {
		return
	}
	output, flags := log.Writer(), log.Flags()
	slog.SetDefault(slog.New(&logHandler{logger: logger})) // This redirects package log too.
	if output != initialLogOutput {
		log.SetOutput(output)
		log.SetFlags(flags)
	}
}

// logHandler is a slog.Handler that writes with an hclog.Logger.
type logHandler struct {
	logger hclog.Logger
	group  string // of the names that follow, with a dot at the end
}

func (h *logHandler) Enabled(_ context.Context, level slog.Level) bool {
	return level >= slog.LevelInfo
}

func (h *logHandler) Handle(_ context.Context, record slog.Record) error {
	var pairs []any
	record.Attrs(func(attr slog.Attr) bool {
		pairs = h.appendPairs(pairs, h.group, attr)
		return true
	})
	level := hclog.Info
	switch {
	case record.Level >= slog.LevelError:
		level = hclog.Error
	case record.Level >= slog.LevelWarn:
		level = hclog.Warn
	}
	h.logger.Log(level, record.Message, pairs...)
	return nil
}

func (h *logHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	var pairs []any
	for _, attr := range attrs {
		pairs = h.appendPairs(pairs, h.group, attr)
	}
	return &logHandler{logger: h.logger.With(pairs...), group: h.group}
}

func (h *logHandler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h // Safety net: slog.Logger does not call it then.
	}
	return &logHandler{logger: h.logger, group: h.group + name + "."}
}

func (h *logHandler) appendPairs(pairs []any, group string, attr slog.Attr) []any {
	value := attr.Value.Resolve()
	if value.Kind() != slog.KindGroup {
		if attr.Equal(slog.Attr{}) {
			return pairs
		}
		return append(pairs, group+attr.Key, value.Any())
	}
	if attr.Key != "" { // The members of a group without a name belong to the one around it.
		group += attr.Key + "."
	}
	for _, member := range value.Group() {
		pairs = h.appendPairs(pairs, group, member)
	}
	return pairs
}
