package config_test

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/observiq/blitz/config"
	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/internal/condition"
	internalconfig "github.com/observiq/blitz/internal/config"
	"github.com/observiq/blitz/internal/datagen"
	"github.com/observiq/blitz/internal/dispatch"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

// mockConsumer captures records for assertions.
type mockConsumer struct {
	mu      sync.Mutex
	batches int
}

func (m *mockConsumer) ConsumeLogs(_ context.Context, records []embed.LogRecord) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.batches++
	_ = records
	return nil
}

func TestLoad_ValidYAML(t *testing.T) {
	yaml := []byte(`
generator:
  type: apache-common
  apache-common:
    workers: 1
    rate: 1s
output:
  type: nop
logging:
  type: stdout
metrics:
  port: 19000
`)
	cfg, err := config.Load(yaml, config.LoadOpts{})
	require.NoError(t, err)
	require.NotNil(t, cfg)
	assert.Equal(t, "apache-common", string(cfg.Generator.Type))
	assert.Equal(t, 1, cfg.Generator.Apache.Workers)
}

func TestLoad_InvalidYAML(t *testing.T) {
	_, err := config.Load([]byte("not: valid: yaml: ::"), config.LoadOpts{})
	require.Error(t, err)
}

func TestLoad_FailsValidation(t *testing.T) {
	// Invalid generator type triggers Validate failure.
	yaml := []byte(`
generator:
  type: this-generator-does-not-exist
output:
  type: nop
logging:
  type: stdout
metrics:
  port: 19000
`)
	_, err := config.Load(yaml, config.LoadOpts{})
	require.Error(t, err)
}

func TestLoad_EnvOverrideAppliesAfterYAML(t *testing.T) {
	// YAML sets workers=1, EnvOverrides bumps it to 4. The host pretends
	// to have collected BLITZ_GENERATOR_APACHE-COMMON_WORKERS=4 from its
	// own env-loading layer and translated it to the YAML path.
	yaml := []byte(`
generator:
  type: apache-common
  apache-common:
    workers: 1
    rate: 1s
output:
  type: nop
logging:
  type: stdout
metrics:
  port: 19000
`)
	cfg, err := config.Load(yaml, config.LoadOpts{
		EnvOverrides: map[string]string{
			"generator.apache-common.workers": "4",
		},
	})
	require.NoError(t, err)
	assert.Equal(t, 4, cfg.Generator.Apache.Workers, "EnvOverrides should overlay onto YAML values")
}

func TestLoadModules_NilConsumer(t *testing.T) {
	yaml := []byte(`
generator:
  type: apache-common
  apache-common:
    workers: 1
    rate: 1s
output:
  type: nop
logging:
  type: stdout
metrics:
  port: 19000
`)
	_, err := config.LoadModules(yaml, config.EmbedOpts{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "LogConsumer")
}

func TestLoadModules_SingleProducer(t *testing.T) {
	yaml := []byte(`
generator:
  type: apache-common
  apache-common:
    workers: 1
    rate: 1s
output:
  type: nop
logging:
  type: stdout
metrics:
  port: 19000
`)
	consumer := &mockConsumer{}
	mods, err := config.LoadModules(yaml, config.EmbedOpts{
		Logger:      zap.NewNop(),
		LogConsumer: consumer,
	})
	require.NoError(t, err)
	require.Len(t, mods, 1)
	assert.Equal(t, "apache", mods[0].Name())
}

func TestLoadModules_MultiGenerator(t *testing.T) {
	yaml := []byte(`
generators:
  - type: apache-common
    apache-common: {workers: 1, rate: 1s}
  - type: nginx
    nginx: {workers: 1, rate: 1s}
  - type: postgres
    postgres: {workers: 1, rate: 1s}
output:
  type: nop
logging:
  type: stdout
metrics:
  port: 19000
`)
	consumer := &mockConsumer{}
	mods, err := config.LoadModules(yaml, config.EmbedOpts{LogConsumer: consumer})
	require.NoError(t, err)
	require.Len(t, mods, 3)
	names := []string{mods[0].Name(), mods[1].Name(), mods[2].Name()}
	assert.ElementsMatch(t, []string{"apache", "nginx", "postgres"}, names)
}

func TestLoadModules_HostMetricsRequiresMetricConsumer(t *testing.T) {
	// hostmetrics is a metric Producer; LoadModules must require
	// EmbedOpts.MetricConsumer rather than accepting a log-only opts.
	yaml := []byte(`
generator:
  type: hostmetrics
  hostmetrics:
    rate: 1s
    os: linux
output:
  type: nop
logging:
  type: stdout
metrics:
  port: 19000
`)
	_, err := config.LoadModules(yaml, config.EmbedOpts{LogConsumer: &mockConsumer{}})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "MetricConsumer")
}

// nopMetricConsumer accepts and discards metric points.
type nopMetricConsumer struct{}

func (nopMetricConsumer) ConsumeMetrics(context.Context, []embed.MetricPoint) error { return nil }

// TestLoadModules_WarnsOnRemovedSettings pins that the embed path warns about
// a removed setting, as the CLI does, rather than ignoring it silently.
func TestLoadModules_WarnsOnRemovedSettings(t *testing.T) {
	yaml := []byte(`
generator:
  type: hostmetrics
  hostmetrics:
    workers: 4
    rate: 1s
    os: linux
output:
  type: nop
logging:
  type: stdout
metrics:
  port: 19000
`)
	core, logs := observer.New(zap.WarnLevel)
	_, err := config.LoadModules(yaml, config.EmbedOpts{Logger: zap.New(core), MetricConsumer: nopMetricConsumer{}})
	require.NoError(t, err)
	assert.Equal(t, 1, logs.FilterMessage(internalconfig.HostMetricsWorkersRemoved).Len())
}

func TestLoadModules_TracesRequiresTraceConsumer(t *testing.T) {
	// traces is a trace Producer; LoadModules must require
	// EmbedOpts.TraceConsumer rather than accepting a log-only opts.
	yaml := []byte(`
generator:
  type: traces
  traces:
    workers: 1
    rate: 1s
output:
  type: nop
logging:
  type: stdout
metrics:
  port: 19000
`)
	_, err := config.LoadModules(yaml, config.EmbedOpts{LogConsumer: &mockConsumer{}})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "TraceConsumer")
}

func TestLoadModules_RejectsWinevt(t *testing.T) {
	yaml := []byte(`
generator:
  type: winevt
  winevt:
    workers: 1
    rate: 1s
output:
  type: nop
logging:
  type: stdout
metrics:
  port: 19000
`)
	_, err := config.LoadModules(yaml, config.EmbedOpts{LogConsumer: &mockConsumer{}})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "winevt")
	assert.Contains(t, err.Error(), "DEPRECATED")
	assert.Contains(t, err.Error(), "`wel` generator")
}

func TestLoadModules_PartialResultNotReturnedOnError(t *testing.T) {
	// First generator is valid (apache), second is not (winevt). The
	// returned slice must be nil — never the partial first-generator
	// result that would silently lose the second.
	yaml := []byte(`
generators:
  - type: apache-common
    apache-common: {workers: 1, rate: 1s}
  - type: winevt
    winevt: {workers: 1, rate: 1s}
output:
  type: nop
logging:
  type: stdout
metrics:
  port: 19000
`)
	mods, err := config.LoadModules(yaml, config.EmbedOpts{LogConsumer: &mockConsumer{}})
	require.Error(t, err)
	assert.Nil(t, mods, "must not return a partial module slice on error")
}

// TestLoadAcceptsUnquotedRemoteWriteVersion pins that an unquoted YAML
// version (2.0, which YAML reads as a number and viper hands over as "2") is
// accepted, as the docs' quoted form is.
func TestLoadAcceptsUnquotedRemoteWriteVersion(t *testing.T) {
	for _, v := range []string{"1.0", "2.0"} {
		_, err := config.Load([]byte("output:\n  type: prometheus-remote-write\n  prometheus-remote-write:\n    endpoint: http://127.0.0.1:9090/api/v1/write\n    version: "+v+"\nlogging:\n  type: stdout\nmetrics:\n  port: 19000\n"), config.LoadOpts{})
		require.NoError(t, err, v)
	}
}

// TestLoad_ListEntrySeedsFollowTheContract pins the seed contract for
// generators: list entries: an omitted seed is random (-1), an explicit 0 is
// deterministic, like the singular form.
func TestLoad_ListEntrySeedsFollowTheContract(t *testing.T) {
	cfg, err := config.Load([]byte(`
generators:
  - type: hostmetrics
    hostmetrics: {workers: 1, rate: 1s, os: linux}
  - type: traces
    traces: {workers: 1, rate: 1s}
  - type: hostmetrics
    hostmetrics: {workers: 1, rate: 1s, os: linux, seed: 0}
output:
  type: nop
logging:
  type: stdout
metrics:
  port: 19000
`), config.LoadOpts{})
	require.NoError(t, err)
	require.Len(t, cfg.Generators, 3)
	assert.Equal(t, int64(-1), cfg.Generators[0].HostMetrics.Seed, "omitted hostmetrics seed is random")
	assert.Equal(t, int64(-1), cfg.Generators[1].Traces.Seed, "omitted traces seed is random")
	assert.Equal(t, int64(0), cfg.Generators[2].HostMetrics.Seed, "explicit 0 is deterministic")
}

// TestLoad_ExpandedRandomSeedResolvesOnce pins that Load resolves a random
// seed on an OS-expanded hostmetrics entry once, so its hosts replay.
func TestLoad_ExpandedRandomSeedResolvesOnce(t *testing.T) {
	cfg, err := config.Load([]byte(`
generators:
  - type: hostmetrics
    hostmetrics: {workers: 1, rate: 1s, os: "linux,windows", seed: -1}
output:
  type: nop
logging:
  type: stdout
metrics:
  port: 19000
`), config.LoadOpts{})
	require.NoError(t, err)
	gens := cfg.EffectiveGenerators()
	require.Len(t, gens, 2)
	assert.GreaterOrEqual(t, gens[0].HostMetrics.Seed, int64(0), "resolved at load")
	assert.Equal(t, gens, cfg.EffectiveGenerators())
}

// Load applies the same declared defaults as the CLI, so a singular stanza
// that omits a key gets that key's default, exactly as a list entry does.
func TestLoad_SingularGeneratorGetsDefaults(t *testing.T) {
	cfg, err := config.Load([]byte("generator:\n  type: json\n"), config.LoadOpts{})
	require.NoError(t, err)
	assert.Equal(t, 1, cfg.Generator.JSON.Workers, "unset workers gets the type default")
}

func TestLoad_SingularOutputGetsDefaults(t *testing.T) {
	cfg, err := config.Load([]byte(`
generator:
  type: json
  json:
    workers: 1
    rate: 1s
output:
  type: tcp
  tcp:
    host: localhost
    port: 5000
`), config.LoadOpts{})
	require.NoError(t, err)
	assert.Equal(t, 1, cfg.Output.TCP.Workers, "unset workers gets the type default")
}

func TestLoad_RejectsOutputAndOutputs(t *testing.T) {
	_, err := config.Load([]byte(`
generator:
  type: json
output:
  type: nop
outputs:
  - type: nop
`), config.LoadOpts{})
	require.Error(t, err, "embedded Load must reject singular and plural forms together, like the CLI")
	assert.Contains(t, err.Error(), "set either output or outputs, not both")
}

// TestLoad_RejectsSingularOverrideWithOutputs pins that an embedded override
// of the singular form counts as setting it, as a CLI env var or flag does.
func TestLoad_RejectsSingularOverrideWithOutputs(t *testing.T) {
	_, err := config.Load([]byte("generator:\n  type: json\noutputs:\n  - type: nop\n"),
		config.LoadOpts{EnvOverrides: map[string]string{"output.type": "tcp", "output.tcp.host": "h"}})
	require.ErrorContains(t, err, "set either output or outputs, not both")
}

func TestLoad_RejectsEmptyOutputsList(t *testing.T) {
	_, err := config.Load([]byte("generator:\n  type: json\noutputs: []\n"), config.LoadOpts{})
	require.ErrorContains(t, err, "outputs must not be empty")
}

func TestLoad_RejectsSingularOverrideEqualToDefaultWithOutputs(t *testing.T) {
	// An override set to the default value is still an explicit singular form.
	_, err := config.Load([]byte("generator:\n  type: json\noutputs:\n  - type: stdout\n"),
		config.LoadOpts{EnvOverrides: map[string]string{"output.type": "nop"}})
	require.ErrorContains(t, err, "set either output or outputs, not both")
}

// TestLoad_OutputsEntryMigratesDeprecatedKey pins that a list entry's legacy
// otlpGrpc: sub-key is honored, as it is on the singular form, rather than
// dropped in favor of the type defaults.
func TestLoad_OutputsEntryMigratesDeprecatedKey(t *testing.T) {
	cfg, err := config.Load([]byte(`generator:
  type: json
outputs:
  - type: otlp-grpc
    otlpGrpc:
      host: collector.example
      port: 5317
`), config.LoadOpts{})
	require.NoError(t, err)
	require.Len(t, cfg.Outputs, 1)
	assert.Equal(t, "collector.example", cfg.Outputs[0].OTLPGrpc.Host)
	assert.Equal(t, 5317, cfg.Outputs[0].OTLPGrpc.Port)
}

// TestLoad_RejectsSingularOverrideWithGenerators pins that an embedded
// override of the singular generator form counts as setting it.
func TestLoad_RejectsSingularOverrideWithGenerators(t *testing.T) {
	_, err := config.Load([]byte("generators:\n  - type: json\noutput:\n  type: nop\n"),
		config.LoadOpts{EnvOverrides: map[string]string{"generator.type": "nginx"}})
	require.ErrorContains(t, err, "set either generator or generators, not both")
}

func TestLoad_RejectsGeneratorAndGenerators(t *testing.T) {
	_, err := config.Load([]byte(`
generator:
  type: json
generators:
  - type: json
`), config.LoadOpts{})
	require.ErrorContains(t, err, "set either generator or generators, not both",
		"embedded Load must reject singular and plural forms together, like the CLI")
}

func TestLoad_RejectsSingularOverrideEqualToDefaultWithGenerators(t *testing.T) {
	// An override set to the default value is still an explicit singular form.
	_, err := config.Load([]byte("generators:\n  - type: json\noutput:\n  type: nop\n"),
		config.LoadOpts{EnvOverrides: map[string]string{"generator.type": "nop"}})
	require.ErrorContains(t, err, "set either generator or generators, not both")
}

// TestLoad_GeneratorsEntryMigratesDeprecatedKey is the generators: mirror of
// TestLoad_OutputsEntryMigratesDeprecatedKey, for the legacy paloAlto: key.
func TestLoad_GeneratorsEntryMigratesDeprecatedKey(t *testing.T) {
	cfg, err := config.Load([]byte(`generators:
  - type: palo-alto
    paloAlto:
      workers: 7
output:
  type: nop
`), config.LoadOpts{})
	require.NoError(t, err)
	require.Len(t, cfg.Generators, 1)
	assert.Equal(t, 7, cfg.Generators[0].PaloAlto.Workers)
}

type flowSink struct{}

func (flowSink) ConsumeFlows(context.Context, []embed.FlowRecord) error { return nil }

func TestLoadModules_FlowUsesFlowConsumer(t *testing.T) {
	yaml := []byte(`
generator:
  type: flow
  flow:
    workers: 1
    rate: 1s
output:
  type: nop
logging:
  type: stdout
metrics:
  port: 19000
`)
	mods, err := config.LoadModules(yaml, config.EmbedOpts{FlowConsumer: flowSink{}})
	require.NoError(t, err)
	require.Len(t, mods, 1)
}

// TestLoadModules_FlowRequiresFlowConsumer pins the documented contract: a
// flow generator with no EmbedOpts.FlowConsumer is rejected at load.
func TestLoadModules_FlowRequiresFlowConsumer(t *testing.T) {
	_, err := config.LoadModules([]byte(`
generator:
  type: flow
  flow:
    workers: 1
    rate: 1s
output:
  type: nop
`), config.EmbedOpts{})
	require.ErrorContains(t, err, "FlowConsumer")
}

type recordingConsumer struct {
	mu   sync.Mutex
	recs []embed.LogRecord
}

func (r *recordingConsumer) ConsumeLogs(_ context.Context, recs []embed.LogRecord) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.recs = append(r.recs, recs...)
	return nil
}

func (r *recordingConsumer) first() (embed.LogRecord, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.recs) == 0 {
		return embed.LogRecord{}, false
	}
	return r.recs[0], true
}

// TestLoadModules_PaloAltoGetsEnvironmentFirewall pins the embedded path end
// to end: the environment is built to hold a Palo Alto device, and the
// generator describes it.
func TestLoadModules_PaloAltoGetsEnvironmentFirewall(t *testing.T) {
	yaml := []byte(`
generator:
  type: palo-alto
  palo-alto:
    workers: 1
    rate: 10ms
output:
  type: nop
logging:
  type: stdout
metrics:
  port: 19000
`)
	cons := &recordingConsumer{}
	mods, err := config.LoadModules(yaml, config.EmbedOpts{LogConsumer: cons})
	require.NoError(t, err)
	require.Len(t, mods, 1)
	require.NoError(t, mods[0].Start(context.Background()))
	require.Eventually(t, func() bool { _, ok := cons.first(); return ok }, 5*time.Second, 10*time.Millisecond)
	require.NoError(t, mods[0].Stop(context.Background()))
	rec, _ := cons.first()
	assert.Regexp(t, `^pa-fw-\d{2}$`, rec.Metadata.Resource["host.name"])
}

// TestLoadModulesIsTheLaunch pins that the machines of an embedded Blitz boot when the
// host loads its modules.
func TestLoadModulesIsTheLaunch(t *testing.T) {
	cons := &pointsConsumer{points: make(chan []embed.MetricPoint, 1)}
	before := time.Now().Round(0)
	mods, err := config.LoadModules([]byte("generator: {type: hostmetrics, hostmetrics: {rate: 10ms, os: linux, scrapers: [process]}}"), config.EmbedOpts{MetricConsumer: cons})
	require.NoError(t, err)
	after := time.Now()
	require.NoError(t, mods[0].Start(context.Background()))
	points := <-cons.points
	require.NoError(t, mods[0].Stop(context.Background()))
	booted := time.Now()
	for _, p := range points {
		if at := p.Metadata.StartTime; p.Name == "process.cpu.time" && at.Before(booted) {
			booted = at // the first process starts with the machine
		}
	}
	require.WithinRange(t, booted, before, after)
}

type pointsConsumer struct{ points chan []embed.MetricPoint }

func (c *pointsConsumer) ConsumeMetrics(_ context.Context, points []embed.MetricPoint) error {
	select {
	case c.points <- points:
	default:
	}
	return nil
}

// TestLoadModules_FollowsConditions pins that an embedding host gets the same
// hooks as the CLI.
func TestLoadModules_FollowsConditions(t *testing.T) {
	before := dispatch.EffectsOf
	t.Cleanup(func() { dispatch.EffectsOf = before })
	dispatch.EffectsOf = func(env *datagen.Environment) []condition.Effect {
		var out []condition.Effect
		for _, m := range env.Machines() {
			out = append(out, condition.Effect{Target: datagen.Endpoint{MachineID: m.ID}, Attributes: map[string]string{"os.version": "patched"}})
		}
		return out
	}
	consumer := &recordingConsumer{}
	modules, err := config.LoadModules([]byte("generator: {type: json, json: {workers: 1, rate: 1ms}}\noutput: {type: nop}\nmetrics: {port: 19000}\n"), config.EmbedOpts{Logger: zap.NewNop(), LogConsumer: consumer})
	require.NoError(t, err)
	require.Len(t, modules, 1)
	require.NoError(t, modules[0].Start(context.Background()))
	t.Cleanup(func() { require.NoError(t, modules[0].Stop(context.Background())) })
	require.Eventually(t, func() bool {
		consumer.mu.Lock()
		defer consumer.mu.Unlock()
		return len(consumer.recs) > 0
	}, 5*time.Second, 5*time.Millisecond)
	consumer.mu.Lock()
	defer consumer.mu.Unlock()
	require.Equal(t, "patched", consumer.recs[0].Metadata.Resource["os.version"])
}

// TestLoadModules_ChangeEvents runs a timeline and compares it, as the log tells
// it, with what the generators send: nothing while a machine or program is down,
// and the new version from then on.
func TestLoadModules_ChangeEvents(t *testing.T) {
	compared := map[string]int{}
	missing := func() (out []string) {
		for _, what := range []string{"deploy before", "deploy after", "upgrade before", "upgrade after", "patch after"} {
			if compared[what] == 0 {
				out = append(out, what)
			}
		}
		return out
	}
	// The first two are enough: an upgrade of nginx on Fedora, and a deploy. Many
	// distributions have no later nginx. An update of the releases can leave a host without
	// one too, so there are more.
	for _, seed := range []int{51, 4, 109, 12, 139, 43} {
		if len(missing()) == 0 {
			break
		}
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) { compareChanges(t, seed, compared) })
	}
	require.Empty(t, missing(), "no records: %v", compared)
}

// compareChanges counts the records that it compared with a change, by kind.
func compareChanges(t *testing.T, seed int, compared map[string]int) {
	core, logs := observer.New(zapcore.InfoLevel)
	consumer := &recordingConsumer{}
	modules, err := config.LoadModules(fmt.Appendf(nil, `
environment:
  counts: {systems: 6}
  domain_name: corp.example.com
  seed_config: {shared: %d}
  change_events: {enabled: true, duration: 6s}
generators:
  - {type: json, json: {workers: 1, rate: 5ms}}
  - {type: nginx, nginx: {workers: 1, rate: 5ms}}
output: {type: nop}
metrics: {port: 19000}
`, seed), config.EmbedOpts{Logger: zap.New(core), LogConsumer: consumer})
	require.NoError(t, err)
	for _, m := range modules {
		require.NoError(t, m.Start(context.Background()))
		t.Cleanup(func() { require.NoError(t, m.Stop(context.Background())) })
	}
	planned := logs.FilterMessage("change events planned").All()
	require.Len(t, planned, 1)
	last := planned[0].ContextMap()["last"].(time.Time)
	require.Eventually(t, func() bool { return time.Now().After(last.Add(2 * time.Second)) }, 20*time.Second, 50*time.Millisecond)
	consumer.mu.Lock()
	defer consumer.mu.Unlock()

	// Records are stamped just before or after the state is read.
	const slack = 200 * time.Millisecond
	changes := logs.FilterMessage("change event").All()
	for i, entry := range changes {
		c := entry.ContextMap()
		kind := c["kind"].(string)
		attribute := map[string]string{"deploy": "service.version", "upgrade": "service.version", "patch": "os.version"}[kind]
		outage, _ := c["outage"].(time.Duration)
		if attribute == "" || outage == 0 {
			continue
		}
		software, _ := c["software"].(string)
		// Until the next change of the same thing.
		down, up, until := c["time"].(time.Time), c["time"].(time.Time).Add(outage), last.Add(time.Hour)
		for _, later := range changes[i+1:] {
			if l := later.ContextMap(); l["machine"] == c["machine"] && l["kind"] == kind && l["software"] == c["software"] {
				until = l["time"].(time.Time)
				break
			}
		}
		for _, r := range consumer.recs {
			res := r.Metadata.Resource
			if "system/"+res["host.name"].(string) != c["machine"] || (software != "" && res["service.name"] != c["subject"]) {
				continue
			}
			at := r.Metadata.Timestamp
			require.False(t, at.After(down.Add(slack)) && at.Before(up.Add(-slack)), "a record while %v is down for a %s", c["machine"], kind)
			if at.After(up.Add(slack)) && at.Before(until.Add(-slack)) {
				if kind == "patch" && res["os.version"] != c["to"] {
					require.Equal(t, c["to"], res["os.build_id"])
				} else {
					require.Equal(t, c["to"], res[attribute])
				}
				compared[kind+" after"]++
			}
			if at.Before(down.Add(-slack)) && kind != "patch" {
				require.NotEqual(t, c["to"], res[attribute])
				compared[kind+" before"]++
			}
		}
	}
}

// TestLoadModules_Failures compares the failures and what follows from them, as
// the log tells it, with what the generators send: nothing from what is down or
// cut off, only errors from what lost something it needs.
func TestLoadModules_Failures(t *testing.T) {
	core, logs := observer.New(zapcore.InfoLevel)
	consumer := &recordingConsumer{}
	modules, err := config.LoadModules([]byte(`
environment:
  counts: {systems: 6}
  domain_name: corp.example.com
  seed_config: {shared: 23} # a host is silent, and the web server fails at another time
  change_events: {duration: 12s}
  failures: {enabled: true}
generators:
  - {type: json, json: {workers: 1, rate: 5ms}}
  - {type: nginx, nginx: {workers: 1, rate: 5ms}}
output: {type: nop}
metrics: {port: 19000}
`), config.EmbedOpts{Logger: zap.New(core), LogConsumer: consumer})
	require.NoError(t, err)
	for _, m := range modules {
		require.NoError(t, m.Start(context.Background()))
		t.Cleanup(func() { require.NoError(t, m.Stop(context.Background())) })
	}
	planned := logs.FilterMessage("failures planned").All()
	require.Len(t, planned, 1)
	last := planned[0].ContextMap()["last_end"].(time.Time)
	require.Eventually(t, func() bool { return time.Now().After(last.Add(2 * time.Second)) }, 30*time.Second, 50*time.Millisecond)
	consumer.mu.Lock()
	defer consumer.mu.Unlock()

	// One entry for each machine or program that a line names.
	type hit struct {
		machine, software, state string
		from, until              time.Time
	}
	var hits []hit
	ids := map[any]bool{}
	for _, entry := range logs.FilterMessage("failure").All() {
		f := entry.ContextMap()
		ids[f["id"]] = true
		for _, target := range f["targets"].([]any) {
			on := target.(map[string]any)
			software, _ := on["software"].(string)
			lead, _ := f["lead"].(time.Duration)
			hits = append(hits, hit{on["machine"].(string), software, f["state"].(string), f["start"].(time.Time).Add(lead), f["end"].(time.Time)})
		}
	}
	for _, entry := range logs.FilterMessage("failure consequence").All() {
		c := entry.ContextMap()
		for _, id := range c["causes"].([]any) {
			require.True(t, ids[id], "%v is no failure", id)
		}
		software, _ := c["software"].(string)
		hits = append(hits, hit{c["machine"].(string), software, c["state"].(string), c["start"].(time.Time), c["end"].(time.Time)})
	}

	// Records are stamped just before or after the state is read.
	const slack = 200 * time.Millisecond
	silent, errors, healthy := 0, 0, 0
	for _, r := range consumer.recs {
		on, isNginx, at := "system/"+r.Metadata.Resource["host.name"].(string), r.Metadata.Resource["telemetry.source"] == "nginx", r.Metadata.Timestamp
		program := "Node.js" // what the json generator speaks for on its host
		if isNginx {
			program = "nginx"
		}
		undisturbed := true
		for _, h := range hits {
			if h.machine != on || h.software != "" && h.software != program || at.Before(h.from.Add(-slack)) || at.After(h.until.Add(slack)) {
				continue
			}
			undisturbed = false
			if at.Before(h.from.Add(slack)) || at.After(h.until.Add(-slack)) {
				continue
			}
			require.False(t, h.state == "down" || h.state == "unreachable", "a record from %v, which is %s", on, h.state)
			if h.state == "failing" && isNginx {
				require.Contains(t, []string{"ERROR", "FATAL"}, r.Metadata.Severity)
				errors++
			}
		}
		if undisturbed && isNginx && r.Metadata.Severity == "INFO" {
			healthy++
		}
	}
	for _, h := range hits {
		for _, r := range consumer.recs {
			if h.software == "" && h.machine == "system/"+r.Metadata.Resource["host.name"].(string) && (h.state == "down" || h.state == "unreachable") {
				silent++
				break
			}
		}
	}
	require.Positive(t, silent, "no host of a generator was down")
	require.Positive(t, errors)
	require.Positive(t, healthy)
}

// The machines of an environment run the newest releases, and one Linux distribution, which
// follows from the seed.
func TestLoad_OSReleases(t *testing.T) {
	distributions := map[string]bool{}
	for seed := range 20 {
		cfg, err := config.Load(fmt.Appendf(nil, `
environment:
  counts: {systems: 40}
  seed_config: {shared: %d}
generator: {type: json, json: {workers: 1, rate: 1s}}
output: {type: nop}
metrics: {port: 19000}
`, seed), config.LoadOpts{})
		require.NoError(t, err)
		env, err := cfg.Environment.Build(nil, nil, nil, 0)
		require.NoError(t, err)
		releases := map[string]map[string]bool{} // names by type
		for _, s := range env.Systems {
			kind := string(s.OSInfo.Type)
			if s.OSInfo.Type == datagen.OSWindows {
				kind += " " + strconv.FormatBool(s.Role == datagen.RoleWorkstation)
			}
			if releases[kind] == nil {
				releases[kind] = map[string]bool{}
			}
			releases[kind][s.OSInfo.Name] = true
		}
		for kind, names := range releases {
			require.Len(t, names, 1, kind)
		}
		for name := range releases["linux"] {
			distributions[name] = true
		}
	}
	require.Greater(t, len(distributions), 3)
}

// TestLoad_OTLPGrpcTLS pins what an embedding host gets: enableTLS uses TLS by
// itself, in the singular form and in a list entry, and tls.insecure beside it
// is an error, also from an override.
func TestLoad_OTLPGrpcTLS(t *testing.T) {
	const (
		single   = "output:\n  type: otlp-grpc\n  otlp-grpc:\n    enableTLS: true\n"
		list     = "outputs:\n  - type: otlp-grpc\n    otlp-grpc:\n      enableTLS: true\n"
		conflict = "tls.insecure turns TLS off"
	)
	for name, tc := range map[string]struct {
		yaml      string
		overrides map[string]string
		wantErr   string
	}{
		"single":              {yaml: single},
		"list":                {yaml: list},
		"single and insecure": {yaml: single + "    tls:\n      insecure: true\n", wantErr: conflict},
		"list and insecure":   {yaml: list + "      tls:\n        insecure: true\n", wantErr: conflict},
		"override":            {yaml: single, overrides: map[string]string{"output.otlp-grpc.tls.insecure": "true"}, wantErr: conflict},
	} {
		t.Run(name, func(t *testing.T) {
			cfg, err := config.Load([]byte(tc.yaml), config.LoadOpts{EnvOverrides: tc.overrides})
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			require.True(t, cfg.EffectiveOutputs()[0].OTLPGrpc.EnableTLS)
			require.False(t, cfg.EffectiveOutputs()[0].OTLPGrpc.Insecure)
		})
	}
}

// The machines run what environment.os_mix lists. A mistake in it stops the start.
func TestLoad_OSMix(t *testing.T) {
	const base = `
generator: {type: json, json: {workers: 1, rate: 1s}}
output: {type: nop}
metrics: {port: 19000}
environment:
  counts: {systems: 20}
`
	cfg, err := config.Load([]byte(base+`
  os_mix:
    - {os: rhel, version: "9", percent: 70}
    - {os: windows_server, version: "2022", percent: 30}
`), config.LoadOpts{})
	require.NoError(t, err)
	env, err := cfg.Environment.Build(nil, nil, nil, 0)
	require.NoError(t, err)
	releases := map[string]int{}
	for _, s := range env.Systems {
		major, _, _ := strings.Cut(s.OSInfo.Version, ".")
		releases[s.OSInfo.Name+" "+major]++
	}
	require.Equal(t, map[string]int{"Red Hat Enterprise Linux 9": 14, "Microsoft Windows Server 2022 10": 6}, releases)

	for mix, want := range map[string]string{
		"[{os: rhel, version: 9}, {os: ubuntu, version: '22.04'}]": "",
		"[{os: windows_server, version: 2022, percent: 100}]":      "",
		"[{os: rhel, version: 9.10}]":                              `environment.os_mix[0] (rhel): version 9.1 is not text: put it in quotes, such as version: "9.10"`,
		"[{os: ubuntu, version: 22.04}]":                           "environment.os_mix[0] (ubuntu): version 22.04 is not text",
		"[{os: rhel, percentage: 100}]":                            `environment.os_mix[0] (rhel): unknown key "percentage", want os, version and percent`,
		"[{version: '9'}]":                                         "environment.os_mix[0] has no os",
		"[{os: rhel, percent: 0}]":                                 "environment.os_mix[0] (rhel): percent must be above 0, got 0",
		"[{os: rhel, percent: 33.5}, {os: debian, percent: 66}]":   "add up to 99.5, not to 100",
		"[{os: rhel, percent: 99}, {os: debian, percent: 1}]":      "environment.os_mix[1] (debian): 1% of 20 systems is no machine",
		"[]": "environment.os_mix is empty: list the systems, or leave it out",
	} {
		_, err := config.Load([]byte(base+"  os_mix: "+mix+"\n"), config.LoadOpts{})
		if want == "" {
			require.NoError(t, err, mix)
			continue
		}
		require.ErrorContains(t, err, want, mix)
	}

	// The generators count as well.
	_, err = config.LoadModules([]byte(base+"  os_mix: [{os: esxi}]\n"), config.EmbedOpts{LogConsumer: &mockConsumer{}})
	require.ErrorContains(t, err, "environment.os_mix lists no system for a server that runs applications, which a generator needs")
}

const pluginYAML = "generator:\n  type: json\nplugins:\n  - name: acme\n    config: {SiteName: North}\n"

func TestLoad_KeepsPlugins(t *testing.T) {
	cfg, err := config.Load([]byte(pluginYAML), config.LoadOpts{})
	require.NoError(t, err)
	require.Len(t, cfg.Plugins, 1)
	require.Equal(t, "North", cfg.Plugins[0].Settings.Struct().GetFields()["SiteName"].GetStringValue())

	_, err = config.Load([]byte("plugins: acme\n"), config.LoadOpts{})
	require.ErrorContains(t, err, "plugins must be a list")
	_, err = config.Load([]byte("plugins: [{name: ../acme}]\n"), config.LoadOpts{})
	require.ErrorContains(t, err, `name "../acme"`)
}

// TestLoadModules_RefusesPlugins pins that a host is told, rather than left
// without the plugins its config lists.
func TestLoadModules_RefusesPlugins(t *testing.T) {
	_, err := config.LoadModules([]byte(pluginYAML), config.EmbedOpts{LogConsumer: &mockConsumer{}})
	require.ErrorIs(t, err, config.ErrPluginsNotEmbeddable)
}
