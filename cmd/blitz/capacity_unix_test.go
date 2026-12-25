//go:build !windows

package main

// This test interrupts a real blitz process, which Windows cannot.

import (
	"encoding/json"
	"syscall"
	"testing"
	"time"

	"github.com/observiq/blitz/internal/capacity"
	"github.com/stretchr/testify/require"
)

func TestCapacityEndsOnASignal(t *testing.T) {
	s := &limitedHEC{limit: 10000, base: 20 * time.Millisecond}
	cmd, stdout, stderr := capacityRun{args: []string{"--max-data", "1GB", "--step", "1s", "--json"}}.command(t, s)
	require.NoError(t, cmd.Start())
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	require.Eventually(t, func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.events > 5000 // The first step is over.
	}, coordinationWait, 5*time.Millisecond)
	require.NoError(t, cmd.Process.Signal(syscall.SIGTERM))
	select {
	case err := <-exited:
		require.NoError(t, err, stderr.String())
	case <-time.After(coordinationWait):
		require.Fail(t, "blitz capacity did not stop")
	}
	var r capacity.Report
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &r), stdout.String())
	require.Equal(t, capacity.StopSignal, r.StopReason)
	require.True(t, r.LowerBound)
	require.EqualValues(t, s.events, r.Sent.Events, "requests on their way are part of the report")
	require.NotContains(t, stdout.String()+stderr.String(), capacityToken)
}
