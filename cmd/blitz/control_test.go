package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/internal/config"
	"github.com/observiq/blitz/internal/control"
	"github.com/observiq/blitz/internal/dispatch"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

func TestParseChanges(t *testing.T) {
	changes, err := parseChanges([]string{"generators[1].rate=10ms", "generators[1].workers=4", "output.batchSize=x=y"})
	require.NoError(t, err)
	require.Equal(t, map[string]map[string]any{"generators[1]": {"rate": "10ms", "workers": 4}, "output": {"batchSize": "x=y"}}, changes)
	for _, arg := range []string{"generator.rate", "rate=1s", ".rate=1s", "generator.=1s", ""} {
		_, err := parseChanges([]string{arg})
		require.EqualError(t, err, strconv.Quote(arg)+" must be ENTRY.SETTING=VALUE, such as generator.rate=10ms")
	}
	_, err = parseChanges([]string{"generator.rate=1s", "generator.rate=2s"})
	require.EqualError(t, err, "generator.rate is there twice")
}

func TestExitCode(t *testing.T) {
	require.Equal(t, 1, exitCode(errors.New("x")))
	err := exitError{control.ErrRefused, exitRefused}
	require.Equal(t, 3, exitCode(err))
	require.ErrorIs(t, err, control.ErrRefused)
}

// controllerOf returns the controller for a run with this config file, whose generators
// and outputs are built but not started.
func controllerOf(t *testing.T, yaml string) (ctl *control.Controller, path string) {
	t.Helper()
	path = writeConfig(t, yaml)
	cfg, err := loadConfig(viper.GetViper(), path)
	require.NoError(t, err)
	require.NoError(t, cfg.Validate())
	tel := embed.NopTelemetry()
	out, _, err := buildOutputs(zap.NewNop(), cfg.EffectiveOutputs(), tel)
	require.NoError(t, err)
	t.Cleanup(func() { _ = out.Stop(t.Context()) })
	env, err := dispatch.BuildEnvironment(zap.NewNop(), cfg.Environment, cfg.EffectiveGenerators())
	require.NoError(t, err)
	outputs := &runOutputs{builtIn: out}
	var generators []embed.ProducerModule
	for _, g := range cfg.EffectiveGenerators() {
		gen, err := createGenerator(zap.NewNop(), g, 0, consumersFor(out, tel), env, nil, tel)
		require.NoError(t, err)
		generators = append(generators, gen)
	}
	return newController(zap.NewNop(), cfg, generators, outputs, &finiteCounts{}, cfg, path), path
}

const hecAt = "{type: hec, hec: {host: localhost, port: 1, token: t, enableTLS: false, enableAck: false}}"

func TestControllerNamesTheEntriesAsTheErrorsDo(t *testing.T) {
	ctl, _ := controllerOf(t, "generator: {type: json}\noutput: "+hecAt)
	s := ctl.Status()
	require.Equal(t, "generator", s.Generators[0].Entry)
	require.Equal(t, "output", s.Outputs[0].Entry)
	require.Equal(t, 100, *s.Outputs[0].BatchSize)

	ctl, _ = controllerOf(t, "generators: [{type: nop}, {type: hostmetrics}, {type: hardware}, {type: winevt}]\noutputs: [{type: nop}, "+hecAt+"]")
	s = ctl.Status()
	require.Equal(t, []control.EntryStatus{
		{Entry: "outputs[0]", Type: "nop", Fixed: onlyHEC},
		{Entry: "outputs[1]", Type: "hec", Workers: s.Outputs[1].Workers, BatchSize: s.Outputs[1].BatchSize},
	}, s.Outputs)
	require.Equal(t, 1, *s.Outputs[1].Workers)
	require.Equal(t, "this generator has no load that can change", s.Generators[0].Fixed)
	require.Equal(t, "generators[1]", s.Generators[1].Entry)
	require.Empty(t, s.Generators[3].Fixed)
	_, err := ctl.Reload()
	require.NoError(t, err)
	_, err = ctl.Restart()
	require.EqualError(t, err, "this run has no count that could start over, set generator.count")
}

func TestReloadRefusesMoreThanTheLoad(t *testing.T) {
	const first = "generator: {type: json, json: {rate: 1h}}\noutput: "
	ctl, path := controllerOf(t, first+hecAt)
	rate := time.Minute
	_, err := ctl.Change(map[string]control.Change{"generator": {Rate: &rate}})
	require.NoError(t, err)
	const secret = "do-not-show-this"
	for yaml, want := range map[string]string{
		"generator: [": "failed to read config file",
		"generator: {type: json, json: {rate: 0s}}\noutput: " + hecAt: "failed to validate config",
		"generator: {type: json, json: {rate: 5m, type: pii}}\nonFinish: idle\noutput: {type: hec, hec: {host: localhost, port: 1, token: " + secret + ", enableTLS: false, enableAck: false}}": "the configuration changes more than the load, which needs a restart of Blitz: generator.json.type, output.hec.token, onFinish",
	} {
		require.NoError(t, os.WriteFile(path, []byte(yaml), 0o600))
		status, err := ctl.Reload()
		require.ErrorContains(t, err, want)
		require.NotContains(t, err.Error(), secret)
		require.Equal(t, "1m0s", status.Generators[0].Rate)
	}
	require.NoError(t, os.WriteFile(path, []byte("generator: {type: json, json: {rate: 5m, workers: 2}}\noutput: "+hecAt), 0o600))
	status, err := ctl.Reload()
	require.NoError(t, err)
	require.Equal(t, "5m0s", status.Generators[0].Rate)
	require.Equal(t, 2, *status.Generators[0].Workers)

	_, err = reload(control.Options{}, config.NewConfig(), "")
	require.EqualError(t, err, "blitz was started without a configuration file")
	require.NoError(t, os.Remove(path))
	_, err = ctl.Reload()
	require.ErrorIs(t, err, os.ErrNotExist)
}

func TestControlCommandWithoutBlitz(t *testing.T) {
	orig := configFile
	t.Cleanup(func() { configFile = orig })
	configFile = writeConfig(t, "control: {socket: '"+filepath.Join(t.TempDir(), "own", "s")+"'}")
	run := func(args ...string) (string, error) {
		cmd := newControlCommand()
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetArgs(args)
		err := cmd.Execute()
		return out.String(), err
	}
	_, err := run("status")
	require.Equal(t, exitUnreachable, exitCode(err))
	help, err := run()
	require.NoError(t, err)
	require.Contains(t, help, "It finds blitz through the same control.* settings")
	for _, args := range [][]string{{"nonsense"}, {"set"}, {"set", "x"}, {"status", "x"}} {
		_, err = run(args...)
		require.Error(t, err)
		require.Equal(t, 1, exitCode(err))
	}
	configFile = writeConfig(t, "control: {transport: tcp}")
	_, err = run("status")
	require.ErrorContains(t, err, "control.transport must be one of")
	require.Equal(t, 1, exitCode(err))
	configFile = filepath.Join(t.TempDir(), "none")
	_, err = run("status")
	require.ErrorIs(t, err, os.ErrNotExist)
}
