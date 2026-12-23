package main

import (
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/observiq/blitz/internal/config"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

// listenOn takes a port in the way that Blitz does.
func listenOn(port int) (net.Listener, error) {
	return net.Listen("tcp", fmt.Sprintf("0.0.0.0:%d", port)) // #nosec G102 -- as Blitz does
}

func TestATakenMetricsPortEndsTheRun(t *testing.T) {
	port := freePort(t)
	other, err := listenOn(port)
	require.NoError(t, err)
	defer func() { _ = other.Close() }()
	out := filepath.Join(t.TempDir(), "out.log")
	config := fmt.Sprintf("generator: {type: json, count: 5, json: {rate: 1ms}}\noutput: {type: file, file: {path: '%s'}}\nmetrics: {port: %d}\n", out, port)

	err = runWithConfig(t, writeConfig(t, config))
	require.ErrorContains(t, err, fmt.Sprintf("0.0.0.0:%d", port))
	require.ErrorContains(t, err, "metrics.port")
	require.ErrorContains(t, err, "something else uses the port")
	_, err = os.Stat(out)
	require.ErrorIs(t, err, os.ErrNotExist, "something was written")

	require.NoError(t, other.Close())
	require.NoError(t, runWithConfig(t, writeConfig(t, config)), "the port is free now")
	written, err := os.ReadFile(out) // #nosec G304 -- test temp file
	require.NoError(t, err)
	require.NotEmpty(t, written)
}

func TestAStartThatFailsGivesTheMetricsPortBack(t *testing.T) {
	port := freePort(t)
	err := runWithConfig(t, writeConfig(t, fmt.Sprintf("generator: {type: hostmetrics}\noutput: {type: udp, udp: {host: 127.0.0.1, port: 9}}\nmetrics: {port: %d}\n", port)))
	require.ErrorContains(t, err, "signal compatibility")
	l, err := listenOn(port)
	require.NoError(t, err)
	require.NoError(t, l.Close())
}

func TestTheMetricsPortServes(t *testing.T) {
	cfg := &config.Config{Metrics: config.Metrics{Port: freePort(t)}}
	stop, err := setupMetrics(t.Context(), cfg, zap.NewNop())
	require.NoError(t, err)
	defer stop()
	resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/metrics", cfg.Metrics.Port)) // #nosec G107 -- an address of the test
	require.NoError(t, err)
	// What it says does not matter here. It is an error if this process has already run
	// Blitz, since the metrics of every run are in one registry.
	require.NoError(t, resp.Body.Close())

	stop()
	l, err := listenOn(cfg.Metrics.Port)
	require.NoError(t, err)
	require.NoError(t, l.Close())
}

// Only a port that is taken is one that something else uses.
func TestTheReasonForNoMetricsPort(t *testing.T) {
	cfg := &config.Config{Metrics: config.Metrics{Port: 1 << 16}}
	_, err := setupMetrics(t.Context(), cfg, zap.NewNop())
	require.ErrorContains(t, err, "metrics.port")
	require.NotContains(t, err.Error(), "something else")
}
