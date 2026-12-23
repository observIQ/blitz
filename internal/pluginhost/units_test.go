package pluginhost

import (
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hashicorp/go-hclog"
	pluginv1 "github.com/observiq/blitz/proto/blitz/plugin/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

func TestInheritedFrom(t *testing.T) {
	environ := []string{"Path=C:\\x", "PATH=/bin", "LC_ALL=C", "BLITZ_OUTPUT_HEC_TOKEN=secret", "SystemRoot=C:\\Windows", "TZ=UTC", "ODD"}
	assert.Equal(t, []string{"PATH=/bin", "LC_ALL=C", "TZ=UTC"}, inheritedFrom(environ, false))
	assert.Equal(t, []string{"Path=C:\\x", "PATH=/bin", "SystemRoot=C:\\Windows", "TZ=UTC"}, inheritedFrom(environ, true))
}

func TestCheckAddress(t *testing.T) {
	dir := t.TempDir()
	socket := filepath.Join(dir, "s")
	for _, tc := range []struct {
		network, address string
		windows, ok      bool
	}{
		{"unix", socket, false, true},
		{"unix", socket, true, true},
		{"unix", filepath.Join(dir, "..", "s"), false, false},
		{"unix", "@abstract", false, false},
		{"unix", filepath.Join(dir, "missing", "s"), false, false},
		{"tcp", "127.0.0.1:1234", false, false},
		{"tcp", "127.0.0.1:1234", true, true},
		{"tcp", "[::1]:1234", true, true},
		{"tcp", "0.0.0.0:1234", true, false},
		{"tcp", "192.0.2.1:1234", true, false},
		{"tcp", "example.com:1234", true, false},
		{"tcp", "nonsense", true, false},
	} {
		err := checkAddress(tc.network, tc.address, dir, tc.windows)
		assert.Equal(t, tc.ok, err == nil, "%+v: %v", tc, err)
	}
	require.Error(t, checkAddress("unix", socket, filepath.Join(dir, "missing"), false))
}

func TestLineWriter(t *testing.T) {
	var lines []string
	w := &lineWriter{emit: func(line string) { lines = append(lines, line) }}
	long := strings.Repeat("x", maxLineLength)
	for _, part := range []string{"one\ntw", "o\r\n\n", long[:10], long[10:] + "yz\n", "last"} {
		n, err := w.Write([]byte(part))
		require.NoError(t, err)
		require.Equal(t, len(part), n)
	}
	assert.Equal(t, []string{"one", "two", long, "yz"}, lines)
	w.flush()
	w.flush()
	assert.Equal(t, []string{"one", "two", long, "yz", "last"}, lines)
}

func TestTail(t *testing.T) {
	var last tail
	last.add(`{"@level":"debug","@message":"plugin address"}`)
	last.add(`{"@level":"trace","@message":"x"}`)
	assert.Empty(t, last.String())
	for range tailLines {
		last.add("old")
	}
	last.add(strings.Repeat("€", tailLineLength)) // the limit is in the middle of a character
	last.add(`{"@level":"error","@message":"no license"}`)
	lines := strings.Split(last.String(), "\n")
	assert.Len(t, lines, tailLines)
	assert.Equal(t, strings.Repeat("€", tailLineLength/3)+"...", lines[tailLines-2])
	assert.Contains(t, lines[tailLines-1], "no license")
}

func TestHCLogGoesToZap(t *testing.T) {
	core, logs := observer.New(zapcore.DebugLevel)
	logger := newHCLogger(zap.New(core))
	logger.Named("stdio").Trace("chunk") // go-plugin's own chatter
	fromPlugin := logger.Named(stderrName)
	fromPlugin.Trace("t")
	fromPlugin.Debug("d")
	fromPlugin.Info("i", "level", "mine", 7, "seven", "odd")
	fromPlugin.Warn("w")
	logger.Error("e", "plugin", stderrName, "id", "7")

	type line struct {
		level   zapcore.Level
		message string
		fields  map[string]any
	}
	var got []line
	for _, entry := range logs.All() {
		got = append(got, line{entry.Level, entry.Message, entry.ContextMap()})
	}
	plugin := map[string]any{"source": "plugin stderr"}
	assert.Equal(t, []line{
		{zapcore.DebugLevel, "t", plugin},
		{zapcore.DebugLevel, "d", plugin},
		{zapcore.InfoLevel, "i", map[string]any{
			"source": "plugin stderr", "details": map[string]any{"level": "mine", "7": "seven"},
		}},
		{zapcore.WarnLevel, "w", plugin},
		{zapcore.ErrorLevel, "e", map[string]any{"source": "go-plugin", "details": map[string]any{"id": "7"}}},
	}, got)
}

// go-plugin does not parse lines that the logger would drop anyway.
func TestHCLogLevel(t *testing.T) {
	for level, want := range map[zapcore.Level]hclog.Level{
		zapcore.DebugLevel: hclog.Trace,
		zapcore.InfoLevel:  hclog.Info,
		zapcore.WarnLevel:  hclog.Warn,
		zapcore.ErrorLevel: hclog.Error,
	} {
		core, _ := observer.New(level)
		assert.Equal(t, want, newHCLogger(zap.New(core)).GetLevel())
	}
}

func TestSameCapabilities(t *testing.T) {
	describe := func(change func(*pluginv1.DescribeResponse)) *pluginv1.DescribeResponse {
		desc := &pluginv1.DescribeResponse{
			InterfaceVersions: []uint32{1}, Name: "x", Version: "1",
			Producer:   &pluginv1.ProducerCapability{TypeUrls: []string{"a", "b"}},
			Translator: &pluginv1.TranslatorCapability{Translations: []*pluginv1.Translation{{FromTypeUrl: "a"}, {FromTypeUrl: "b"}}},
			DatagenProvider: &pluginv1.DatagenProviderCapability{Claims: []*pluginv1.SurfaceClaim{
				{Surface: "seed.users"}, {Surface: "seed.users", Priority: 1},
			}},
		}
		if change != nil {
			change(desc)
		}
		return desc
	}
	first := describe(nil)
	for name, tc := range map[string]struct {
		same   bool
		change func(*pluginv1.DescribeResponse)
	}{
		"nothing":            {true, func(*pluginv1.DescribeResponse) {}},
		"version":            {true, func(d *pluginv1.DescribeResponse) { d.Version = "2"; d.InterfaceVersions = []uint32{1, 2} }},
		"order of types":     {true, func(d *pluginv1.DescribeResponse) { d.Producer.TypeUrls = []string{"b", "a"} }},
		"order of claims":    {true, func(d *pluginv1.DescribeResponse) { c := d.DatagenProvider.Claims; c[0], c[1] = c[1], c[0] }},
		"order of pairs":     {true, func(d *pluginv1.DescribeResponse) { c := d.Translator.Translations; c[0], c[1] = c[1], c[0] }},
		"another capability": {false, func(d *pluginv1.DescribeResponse) { d.Effector = &pluginv1.EffectorCapability{} }},
		"another type":       {false, func(d *pluginv1.DescribeResponse) { d.Producer.TypeUrls = []string{"a", "c"} }},
		"another priority":   {false, func(d *pluginv1.DescribeResponse) { d.DatagenProvider.Claims[1].Priority = 2 }},
		"another name":       {false, func(d *pluginv1.DescribeResponse) { d.Name = "y" }},
	} {
		assert.Equal(t, tc.same, sameCapabilities(first, describe(tc.change)), name)
	}
	assert.Equal(t, []string{"a", "b"}, first.GetProducer().GetTypeUrls())
}

func TestRestartDelay(t *testing.T) {
	policy := RestartPolicy{InitialDelay: time.Second, MaxDelay: 5 * time.Second}
	for before, want := range map[int]time.Duration{0: 1, 1: 2, 2: 4, 3: 5, 1000: 5} {
		assert.Equal(t, want*time.Second, restartDelay(policy, before))
	}
	assert.Equal(t, time.Second, restartDelay(RestartPolicy{InitialDelay: time.Minute, MaxDelay: time.Second}, 0))
}

func TestChildThatIsKilledBeforeItStarts(t *testing.T) {
	c := newChild(&exec.Cmd{Path: "/does/not/matter"}, &lineWriter{})
	c.kill()
	require.ErrorContains(t, c.Start(context.Background()), "before it was started")
	assert.Empty(t, c.ID())
	c.finish()
}

type brokenMeterProvider struct{ noop.MeterProvider }

func (brokenMeterProvider) Meter(string, ...metric.MeterOption) metric.Meter { return brokenMeter{} }

type brokenMeter struct{ noop.Meter }

func (brokenMeter) Int64Gauge(string, ...metric.Int64GaugeOption) (metric.Int64Gauge, error) {
	return nil, errors.New("no gauges here")
}

func TestNewReportsMetricErrors(t *testing.T) {
	_, err := New(Options{MeterProvider: brokenMeterProvider{}})
	require.ErrorContains(t, err, "no gauges here")
}

func TestDefaults(t *testing.T) {
	h, err := New(Options{Timeouts: Timeouts{Data: time.Hour}})
	require.NoError(t, err)
	assert.NotNil(t, h.opts.Logger)
	assert.NotNil(t, h.opts.Clock)
	assert.Equal(t, Timeouts{
		Startup: 30 * time.Second, Lifecycle: 30 * time.Second, Data: time.Hour, Stop: 10 * time.Second, Health: 5 * time.Second,
	}, h.opts.Timeouts)
	assert.Equal(t, RestartPolicy{MaxRestarts: 5, InitialDelay: time.Second, MaxDelay: 30 * time.Second, ResetAfter: time.Minute}, h.opts.Restart)
	assert.Equal(t, 10*time.Second, h.opts.HealthInterval)
}
