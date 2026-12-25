package file

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/internal/capacity"
	"github.com/observiq/blitz/internal/capacity/capacitytest"
	"github.com/observiq/blitz/output"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

func measured(t *testing.T, path string, maxData int64, rotateMB int) capacity.Report {
	t.Helper()
	o, err := New(zap.NewNop(), path, 1, RotationOptions{MaxSizeMB: rotateMB, MaxBackups: 50}, embed.TelemetrySettings{})
	require.NoError(t, err)
	return measure(t, o, maxData)
}

func measure(t *testing.T, o *File, maxData int64) capacity.Report {
	t.Helper()
	// So long that a pipe has only a small part of a second in its buffer.
	line := output.LogRecord{Message: strings.Repeat("x", 4999)}
	return capacitytest.Run{Output: o, MaxData: maxData, Write: func(ctx context.Context) error { return o.WriteLog(ctx, line) }}.Measure(t)
}

// TestCapacityLimit has a pipe instead of a disk with a known speed.
func TestCapacityLimit(t *testing.T) {
	const limit = 2000
	synctest.Test(t, func(t *testing.T) {
		o, err := New(zap.NewNop(), filepath.Join(t.TempDir(), "x.log"), 1, RotationOptions{}, embed.TelemetrySettings{})
		require.NoError(t, err)
		l := &capacitytest.Reader{Schedule: capacitytest.Schedule{Limit: limit}}
		o.writer = l.Pipe(t, nil)
		r := measure(t, o, 0)
		capacitytest.RequireLimit(t, limit, capacity.ProofWritten, r)
		require.Equal(t, capacity.StopPlateau, r.StopReason)
		l.RequireAll(t, r)
	})
}

// TestCapacityKeepsTheDataLimit has all files of a rotation together.
func TestCapacityKeepsTheDataLimit(t *testing.T) {
	dir := t.TempDir()
	r := measured(t, filepath.Join(dir, "x.log"), 9_001_000, 2)
	require.Equal(t, capacity.StopData, r.StopReason)
	files, err := os.ReadDir(dir)
	require.NoError(t, err)
	require.Greater(t, len(files), 3)
	var written int64
	for _, f := range files {
		info, err := f.Info()
		require.NoError(t, err)
		written += info.Size()
	}
	require.EqualValues(t, 9_000_000, written)
}

func TestRecordsAfterTheEnd(t *testing.T) {
	ended := capacitytest.NewEnded()
	path := filepath.Join(t.TempDir(), "x.log")
	o, err := New(ended.Logger, path, 1, RotationOptions{}, ended.Tel)
	require.NoError(t, err)
	ended.Require(t, o, func(ctx context.Context) error { return o.WriteLog(ctx, output.LogRecord{Message: "x"}) }, func() {},
		"blitz.output.entries_received")
	require.NoError(t, o.Stop(t.Context()))
	require.NoFileExists(t, path)
}
