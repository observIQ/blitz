package file

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/internal/stoptest"
	"github.com/observiq/blitz/output"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

func stopping(t *testing.T) (*File, stoptest.Output) {
	t.Helper()
	o, err := New(zap.NewNop(), filepath.Join(t.TempDir(), "x.log"), 1, RotationOptions{}, embed.TelemetrySettings{})
	require.NoError(t, err)
	return o, stoptest.Output{Stop: o.Stop, Write: func(ctx context.Context) error { return o.WriteLog(ctx, output.LogRecord{Message: "x"}) }}
}

func TestStopWhileOthersWrite(t *testing.T) {
	_, checked := stopping(t)
	stoptest.Busy(t, checked)
}

// A worker can run for the first time once Stop has begun.
func TestAWorkerThatRunsAfterStop(t *testing.T) {
	o, _ := stopping(t)
	require.NoError(t, o.Stop(context.Background()))
	o.fileWorker(1)
	require.NoFileExists(t, o.path)
}

// stuckWriter takes nothing until release closes.
type stuckWriter struct{ release chan struct{} }

func (w stuckWriter) Write(p []byte) (int, error) {
	<-w.release
	return len(p), nil
}

func (stuckWriter) Close() error { return nil }

func TestStopWithAFullQueue(t *testing.T) {
	o, checked := stopping(t)
	w := stuckWriter{make(chan struct{})}
	o.writer = w
	stoptest.Full(t, checked, DefaultFileChannelSize+1, func() { close(w.release) }) // the worker has one
}
