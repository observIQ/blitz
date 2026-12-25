package stdout

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/observiq/blitz/internal/capacity"
	"github.com/observiq/blitz/internal/capacity/capacitytest"
	"github.com/observiq/blitz/output"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

func TestCapacityLimit(t *testing.T) {
	const limit = 2000
	// So long that a pipe has only a small part of a second in its buffer.
	text := strings.Repeat("x", 4999)
	for name, write := range map[string]func(context.Context, *StdoutOutput) error{
		"logs": func(ctx context.Context, o *StdoutOutput) error {
			return o.WriteLog(ctx, output.LogRecord{Message: text})
		},
		"traces": func(ctx context.Context, o *StdoutOutput) error {
			return o.WriteTrace(ctx, output.TraceRecord{Name: text})
		},
	} {
		capacitytest.InBubble(t, name, func(t *testing.T) {
			l := &capacitytest.Reader{Schedule: capacitytest.Schedule{Limit: limit}}
			// A flush would wait for the lock of a write, which a bubble does not see as a wait.
			o, err := New(zap.NewNop(), WithFlushInterval(time.Hour))
			require.NoError(t, err)
			o.stdout = l.Pipe(t, nil)
			r := capacitytest.Run{Output: o, Write: func(ctx context.Context) error { return write(ctx, o) }}.Measure(t)
			capacitytest.RequireLimit(t, limit, capacity.ProofWritten, r)
			require.Equal(t, capacity.StopPlateau, r.StopReason)
			l.RequireAll(t, r)
		})
	}
}

func TestRecordsAfterTheEnd(t *testing.T) {
	for name, text := range map[string]string{"on a flush": "x", "when a batch is full": strings.Repeat("x", batchSize)} {
		t.Run(name, func(t *testing.T) {
			ended := capacitytest.NewEnded()
			o, err := New(ended.Logger, WithFlushInterval(time.Hour), WithTelemetry(ended.Tel))
			require.NoError(t, err)
			t.Cleanup(func() { _ = o.Stop(context.Background()) })
			ended.Require(t, o, func(ctx context.Context) error { return o.WriteLog(ctx, output.LogRecord{Message: text}) }, o.flush,
				"blitz.output.entries_received")
		})
	}
}
