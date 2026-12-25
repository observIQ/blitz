//go:build unix

package file

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/output"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

// TestStopDoesNotWaitForAWriteForever pins that Blitz can end although the file, here a
// pipe that nobody reads, takes nothing.
func TestStopDoesNotWaitForAWriteForever(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pipe")
	require.NoError(t, syscall.Mkfifo(path, 0o600))
	pipe, err := os.OpenFile(path, os.O_RDWR, 0) // #nosec G304 -- of this test
	require.NoError(t, err)
	defer func() { _ = pipe.Close() }()
	f, err := New(zap.NewNop(), path, 1, RotationOptions{MaxSizeMB: 100}, embed.TelemetrySettings{})
	require.NoError(t, err)
	line := output.LogRecord{Message: string(make([]byte, 60000))}
	for range DefaultFileChannelSize {
		require.NoError(t, f.WriteLog(t.Context(), line))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- f.Stop(ctx) }()
	select {
	case err := <-done:
		require.ErrorIs(t, err, context.DeadlineExceeded)
	case <-time.After(5 * time.Second):
		t.Fatal("Stop hangs")
	}
}
