package blitzplugin

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"testing/slogtest"

	"github.com/hashicorp/go-hclog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newTestHandler(out *bytes.Buffer) slog.Handler {
	return &logHandler{logger: hclog.New(&hclog.LoggerOptions{Level: hclog.Trace, Output: out, JSONFormat: true})}
}

func TestLogHandler(t *testing.T) {
	var out bytes.Buffer
	logger := slog.New(newTestHandler(&out))
	// Names that the format uses itself must not get in the way.
	logger.With("time", 1).WithGroup("door").With("id", 7).Error("stuck", "msg", "x", slog.Group("lock", "level", "low"),
		"cause", errors.New("rust"))
	var got map[string]any
	require.NoError(t, json.Unmarshal(out.Bytes(), &got))
	assert.NotEmpty(t, got["@timestamp"])
	delete(got, "@timestamp")
	assert.Equal(t, map[string]any{
		"@level": "error", "@message": "stuck", "time": 1.0, "door.id": 7.0, "door.msg": "x", "door.lock.level": "low", "door.cause": "rust",
	}, got)

	for level, want := range map[slog.Level]string{slog.LevelInfo: "info", slog.LevelWarn + 1: "warn", slog.LevelError + 1: "error"} {
		out.Reset()
		logger.Log(t.Context(), level, "a")
		require.NoError(t, json.Unmarshal(out.Bytes(), &got))
		assert.Equal(t, want, got["@level"])
	}
	out.Reset()
	logger.Debug("a")
	assert.Empty(t, out.String())
}

// The rules of package slog, on names in the form a.b.c.
func TestLogHandlerFollowsTheRules(t *testing.T) {
	var out bytes.Buffer
	slogtest.Run(t, func(*testing.T) slog.Handler {
		out.Reset()
		return newTestHandler(&out)
	}, func(t *testing.T) map[string]any {
		var line map[string]any
		require.NoError(t, json.Unmarshal(out.Bytes(), &line))
		line[slog.TimeKey], line[slog.LevelKey], line[slog.MessageKey] = line["@timestamp"], line["@level"], line["@message"]
		if strings.HasSuffix(t.Name(), "/zero-time") {
			delete(line, slog.TimeKey) // hclog always writes the time.
		}
		return nested(line)
	})
}

// nested turns {"a.b": 1} into {"a": {"b": 1}}.
func nested(line map[string]any) map[string]any {
	result := map[string]any{}
	for key, value := range line {
		names := strings.Split(key, ".")
		inner := result
		for _, name := range names[:len(names)-1] {
			if _, ok := inner[name]; !ok {
				inner[name] = map[string]any{}
			}
			inner = inner[name].(map[string]any)
		}
		inner[names[len(names)-1]] = value
	}
	return result
}
