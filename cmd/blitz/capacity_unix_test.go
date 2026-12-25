//go:build !windows

package main

// These tests interrupt a real blitz process, which Windows cannot.

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/observiq/blitz/internal/capacity"
	"github.com/observiq/blitz/internal/capacity/capacitytest"
	"github.com/stretchr/testify/require"
)

func TestCapacityEndsOnASignal(t *testing.T) {
	t.Parallel()
	s := &capacitytest.HEC{Limit: 10000, Base: 20 * time.Millisecond}
	cmd, stdout, stderr := capacityRun{args: []string{"--max-data", "1GB", "--step", "1s", "--json"}}.command(t, s)
	require.NoError(t, cmd.Start())
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	require.Eventually(t, func() bool {
		return s.Total() > 5000 // The first step is over.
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
	require.EqualValues(t, s.Events, r.Sent.Events, "requests on their way are part of the report")
	require.NotContains(t, stdout.String()+stderr.String(), capacitytest.HECToken)
}

// TestCapacityOfEveryKindEndsOnASignal pins a clean end and a report for each way of
// raising the load, also when nobody takes the data.
func TestCapacityOfEveryKindEndsOnASignal(t *testing.T) {
	t.Parallel()
	receiver := &capacitytest.Reader{Schedule: capacitytest.Schedule{Limit: 20000}}
	stuck, w, err := os.Pipe()
	require.NoError(t, err)
	t.Cleanup(func() { _ = stuck.Close(); _ = w.Close() })
	for n := 0; n == 0; { // On a busy computer the time can be over before the write begins.
		require.NoError(t, w.SetWriteDeadline(time.Now().Add(50*time.Millisecond)))
		n, err = w.Write(make([]byte, 1<<20))
		require.ErrorIs(t, err, os.ErrDeadlineExceeded, "the pipe is full")
	}
	for name, run := range map[string]*outputRun{
		"workers":       {output: fmt.Sprintf("{type: tcp, tcp: {host: 127.0.0.1, port: %d}}", receiver.Listen(t, nil))},
		"rate":          {output: "{type: nop}"},
		"scrape":        {output: "{type: prometheus-scrape, prometheus-scrape: {listenAddress: '127.0.0.1:0'}}", generator: "{type: hostmetrics}"},
		"a stuck write": {output: "{type: stdout}", stdout: w},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			run.args = []string{"--max-data", "2GB", "--step", "1s"}
			logs := &lockedBuffer{}
			cmd := run.command(t)
			cmd.Stderr = logs
			require.NoError(t, cmd.Start())
			exited := make(chan error, 1)
			go func() { exited <- cmd.Wait() }()
			t.Cleanup(func() { _ = cmd.Process.Kill() })
			measured := name == "workers" || name == "rate"
			require.Eventually(t, func() bool {
				if measured {
					return strings.Contains(logs.String(), "Measured a step")
				}
				return strings.Contains(logs.String(), "The measurement has begun")
			}, coordinationWait, 5*time.Millisecond, "%s", logs)
			require.NoError(t, cmd.Process.Signal(syscall.SIGTERM))
			select {
			case err := <-exited:
				require.Equal(t, measured, err == nil, "%v\n%s", err, logs)
			case <-time.After(3 * coordinationWait): // Blitz itself waits half a minute for a stuck generator.
				require.Fail(t, "blitz capacity did not stop")
			}
			report, err := os.ReadFile(run.report)
			require.NoError(t, err)
			require.Contains(t, string(report), "Stopped because: interrupted")
		})
	}
}
