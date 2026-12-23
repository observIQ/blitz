package blitzplugin_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/observiq/blitz/internal/pluginhost"
	pluginv1 "github.com/observiq/blitz/proto/blitz/plugin/v1"
	"github.com/observiq/blitz/sdk/go/blitzplugin"
	"github.com/observiq/blitz/sdk/go/blitzplugin/plugintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/types/known/structpb"
)

// TestBlitzRunsAPlugin runs a plugin in the host of Blitz itself.
func TestBlitzRunsAPlugin(t *testing.T) {
	core, logs := observer.New(zapcore.DebugLevel)
	host, err := pluginhost.New(pluginhost.Options{
		Logger:         zap.New(core),
		HealthInterval: 5 * time.Millisecond,
		Restart:        pluginhost.RestartPolicy{InitialDelay: time.Millisecond},
	})
	require.NoError(t, err)
	defer func() { assert.NoError(t, host.Stop(context.Background())) }()
	self, err := os.Executable()
	require.NoError(t, err)
	plugin, err := host.Launch(t.Context(), pluginhost.Spec{Path: self, Env: []string{envTestPlugin + "=serve", promptExit}})
	require.NoError(t, err)
	assert.Equal(t, "process", plugin.Name())

	const seed = -7
	directory := t.TempDir()
	config, err := structpb.NewStruct(map[string]any{"directory": directory, "mode": "crash"})
	require.NoError(t, err)
	environment := &pluginv1.EnvironmentContext{Environment: plugintest.Environment(), Revision: 1}
	require.NoError(t, plugin.Run(t.Context(), &pluginv1.InitializeRequest{Config: config, Seed: seed, EnvironmentContext: environment}))
	running := filepath.Join(directory, "running")
	assert.FileExists(t, running)

	produce := func(index uint64) ([]string, error) {
		var records []*blitzplugin.Record
		err := plugin.Generate(t.Context(), tickRequest(index), func(part []*pluginv1.Record) error {
			records = append(records, part...)
			return nil
		})
		return values(t, records), err
	}
	// The host of a tick depends on nothing but the seed, the index and the
	// environment, so a restart must not show.
	want := func(index uint64) []string {
		return []string{blitzplugin.Choice(blitzplugin.DeriveRandom(seed, index), environment.GetEnvironment().GetSystems()).GetHostname()}
	}
	got, err := produce(0)
	require.NoError(t, err)
	assert.Equal(t, want(0), got)
	first := plugin.Status().PID
	_, err = produce(1)
	assertStatus(t, err, codes.Unavailable, "")
	require.Eventually(t, func() bool {
		status := plugin.Status()
		return status.State == pluginhost.StateRunning && status.Restarts == 1
	}, patience, tick)
	assert.NotEqual(t, first, plugin.Status().PID)
	got, err = produce(1)
	require.NoError(t, err)
	assert.Equal(t, want(1), got)

	environment.Environment.Systems, environment.Revision = environment.Environment.Systems[2:], 2
	require.NoError(t, plugin.UpdateEnvironment(t.Context(), environment))
	got, err = produce(2)
	require.NoError(t, err)
	assert.Equal(t, []string{"ws-01"}, got)

	require.NoError(t, plugin.Stop(t.Context()))
	assert.NoFileExists(t, running)
	assert.Equal(t, 1, plugin.Status().Restarts)
	assert.Equal(t, 1, logs.FilterMessage("stopping").FilterLevelExact(zapcore.InfoLevel).Len(), "Blitz logs it with its level")
}
