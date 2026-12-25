package hostmetrics

import (
	"context"
	"fmt"
	"math/rand"
	"slices"
	"sync"
	"time"

	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/generator"
	"github.com/observiq/blitz/generator/count"
	"github.com/observiq/blitz/generator/resource"
	"github.com/observiq/blitz/internal/condition"
	"github.com/observiq/blitz/internal/datagen"
	"github.com/observiq/blitz/internal/generator/pacing"
	"github.com/observiq/blitz/internal/generator/workload"
	"github.com/observiq/blitz/internal/traffic"
	"github.com/observiq/blitz/telemetry"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.uber.org/zap"
)

const generatorType = "hostmetrics"

// Config configures the host-metrics generator.
type Config struct {
	// Logger is the zap logger used for diagnostic output. Required.
	Logger *zap.Logger
	// Workers is ignored: one simulated host runs one worker, and Rate is the
	// load knob. Parallel workers only emitted duplicate series for the same
	// host.
	//
	// Deprecated: ignored; kept so existing embed callers still compile.
	Workers int
	// Rate is the scrape interval. Required, > 0.
	Rate time.Duration
	// OS is the simulated operating system: any value datagen.ParseOSType
	// accepts, and linux when empty or unrecognized. When Identity is set its
	// own OS is used; dispatch only hands this generator an identity of the
	// configured OS.
	OS string
	// Hostname is the simulated hostname. When set it wins: it replaces only
	// the hostname of Identity (OS, arch and the rest stay), or names the
	// synthesized host when Identity is nil. When empty, Identity's hostname
	// is used, or a random hostname in the OS style when Identity is nil.
	Hostname string
	// Identity, when non-nil, is the resolved simulated host this generator's
	// metrics describe. Its full host.* / os.* / deployment.*
	// projection becomes the static resource on every emitted point. When nil,
	// a minimal identity is synthesized from OS + Hostname, preserving the
	// standalone-CLI behavior.
	Identity *datagen.SystemIdentity
	// Environment, when non-nil, holds Identity (its own pointer, not a copy).
	// The process scraper reads there which generators run on the machine and
	// which machines talk to it, so bind every generator first.
	Environment *datagen.Environment
	// Hook tells the state of that host, and through it that of the programs on
	// it. Nil means that nothing happens to them.
	Hook *condition.Hook
	// Launched is when Blitz was launched, which is when a host booted that has not
	// rebooted since. Zero means now.
	Launched time.Time
	// Traffic tells what the host sends to other machines and gets from them. Nil
	// makes the network scraper make its values up.
	Traffic *traffic.Host
	// ScraperNames restricts emission to a named subset. Empty selects every
	// scraper except process, which has to be named.
	ScraperNames []string
	// Consumer receives every scraped batch. Required.
	Consumer embed.MetricConsumer
	// Seed seeds the scrape-value RNG.
	// Negative → randomize: resolved once in New to time.Now().UnixNano()
	// and logged as "seed" at Start.
	// 0 or positive → deterministic (the RNG uses Seed as given).
	//
	// Programmatic Go callers see the literal value here. The config
	// layer defaults an omitted `seed:` to -1, so YAML, env, and flag
	// users get random data unless they set a seed; an explicit 0 is
	// deterministic.
	Seed int64
	// Telemetry supplies the OTel providers blitz routes its own
	// self-telemetry through. The zero value falls back to the process
	// global providers.
	Telemetry embed.TelemetrySettings
}

// Generator implements embed.ProducerModule for host metrics.
type Generator struct {
	embed.ProducerMarker

	logger   *zap.Logger
	scrapes  *pacing.Load
	osType   string
	hostname string
	static   *resource.StaticResources
	scrapers []Scraper
	consumer embed.MetricConsumer
	seed     int64
	metrics  *generator.Metrics
	wg       sync.WaitGroup
	stopCh   chan struct{}
	tracker  *count.Tracker
	// machine is the state behind the process scraper, nil without it.
	machine *machine
	// interval is the time that the next scrape covers. Only the worker uses it.
	interval time.Duration
	// load is that of the machine when a hardware generator shows it too, so that
	// high utilization and high power draw fall together. Otherwise it is nil.
	load *workload.Load
}

// Compile-time assertion that *Generator implements embed.ProducerModule.
var _ embed.ProducerModule = (*Generator)(nil)

// New creates a new host-metrics generator. The supplied
// embed.MetricConsumer receives every scraped batch — callers wrap
// existing output.MetricWriter values with output.WriterAsMetricConsumer
// for standalone CLI use.
func New(cfg Config) (*Generator, error) {
	if cfg.Logger == nil {
		return nil, fmt.Errorf("logger cannot be nil")
	}
	if cfg.Consumer == nil {
		return nil, fmt.Errorf("MetricConsumer cannot be nil")
	}
	if cfg.Rate <= 0 {
		return nil, fmt.Errorf("rate must be greater than 0, got %s", cfg.Rate)
	}

	metrics, err := generator.NewMetrics(cfg.Telemetry.MeterProvider)
	if err != nil {
		return nil, fmt.Errorf("build generator metrics: %w", err)
	}

	// Resolve a negative (random) seed once, so the whole run derives
	// from one logged value and rerunning with it reproduces the run.
	if cfg.Seed < 0 {
		cfg.Seed = time.Now().UnixNano()
	}
	// Resolve the simulated host: the Environment identity when supplied, with
	// a set Hostname replacing only its hostname; otherwise a minimal identity
	// synthesized from the OS/Hostname knobs. Either way the resource
	// projection is built once here and reused for the generator's lifetime.
	var sys *datagen.SystemIdentity
	if cfg.Identity != nil {
		sys = cfg.Identity.WithHostname(cfg.Hostname)
	} else {
		sys = syntheticIdentity(cfg)
	}

	static := resource.FromIdentity(sys, generatorType).Under(cfg.Hook)
	var m *machine
	if slices.Contains(cfg.ScraperNames, processScraperName) {
		if m, err = newMachine(sys, cfg.Identity, cfg.Environment, static.Record(), cfg.Hook, cfg.Launched, cfg.Seed); err != nil {
			return nil, err
		}
	}

	load := sharedLoad(cfg)
	if m != nil {
		m.shared = load
	}

	return &Generator{
		logger:   cfg.Logger.Named("generator-hostmetrics"),
		scrapes:  singleWorker(cfg.Rate),
		interval: cfg.Rate,
		osType:   sys.OSInfo.Type.SemconvOSType(),
		hostname: sys.Hostname,
		static:   static,
		scrapers: buildScrapers(cfg.ScraperNames, m, newNetworkScraper(cfg, sys, m)),
		consumer: cfg.Consumer,
		seed:     cfg.Seed,
		metrics:  metrics,
		stopCh:   make(chan struct{}),
		machine:  m,
		load:     load,
	}, nil
}

// singleWorker returns the load of the one worker that a simulated host has.
func singleWorker(rate time.Duration) *pacing.Load {
	l := pacing.NewLoad(1, rate)
	l.FixWorkers("a simulated host has one")
	return l
}

// sharedLoad returns the load of the machine when a hardware generator describes
// that one as well, or nil.
func sharedLoad(cfg Config) *workload.Load {
	if cfg.Environment == nil || cfg.Identity == nil {
		return nil
	}
	m, ok := cfg.Environment.MachineOf(cfg.Identity)
	if !ok || !slices.ContainsFunc(cfg.Environment.GeneratorsOn(m), func(b datagen.GeneratorBinding) bool { return b.Type == "hardware" }) {
		return nil
	}
	return workload.Of(m.ID)
}

// syntheticIdentity builds a minimal host identity from the generator's OS and
// Hostname knobs, used when no simulated Environment identity is wired
// (cfg.Identity == nil). The hostname is generated deterministically from Seed
// in the OS-appropriate style when cfg.Hostname is empty, preserving the prior
// standalone-CLI behavior, and the OS is the canonical one the os knob names
// (aliases resolved) with a real release's name and version.
func syntheticIdentity(cfg Config) *datagen.SystemIdentity {
	// Validate accepts any spelling ParseOSType does; an unset os is linux.
	osType, err := datagen.ParseOSType(cfg.OS)
	if err != nil {
		osType = datagen.OSLinux
	}
	// Seeded once at construction, since the identity is fixed for the
	// lifetime of the generator. The hostname draws first, so a seed keeps
	// the hostname it had before the OS release was drawn too.
	seed := cfg.Seed
	if seed < 0 {
		seed = time.Now().UnixNano()
	}
	r := rand.New(rand.NewSource(seed)) // #nosec G404 -- seeded for determinism contract
	hostname := cfg.Hostname
	if hostname == "" {
		style := datagen.StyleLinux
		if osType == datagen.OSWindows {
			style = datagen.StyleWindows
		}
		hostname = datagen.GenerateHostname(
			rand.New(rand.NewSource(cfg.Seed)), // #nosec G404 -- seeded for determinism contract
			style,
			datagen.AllMythologyNames,
		)
	}
	return &datagen.SystemIdentity{
		Hostname: hostname,
		OSInfo:   datagen.GenerateOSInfo(r, osType, datagen.RoleServer),
	}
}

// Name returns the module identifier for ProducerModule.
func (g *Generator) Name() string { return generatorType }

// Load is how much the generator sends, which can change while it runs.
func (g *Generator) Load() *pacing.Load { return g.scrapes }

// SetCountTracker sets the count tracker for finite generation.
func (g *Generator) SetCountTracker(tracker *count.Tracker) {
	g.tracker = tracker
}

// Start launches the single worker: one simulated host emits one sample per
// series per rate interval.
func (g *Generator) Start(_ context.Context) error {
	_, rate := g.scrapes.Get()
	g.logger.Info("Starting host metrics generator",
		zap.Duration("rate", rate),
		zap.String("os.type", g.osType),
		zap.String("hostname", g.hostname),
		zap.Int("scrapers", len(g.scrapers)),
		zap.Int64("seed", g.seed),
	)

	g.scrapes.Start(func(int) {
		g.wg.Add(1)
		go g.worker()
	}, g.metrics.WorkersRecorder(generatorType))

	return nil
}

// Stop signals the worker to drain and waits for it to exit.
func (g *Generator) Stop(ctx context.Context) error {
	g.logger.Info("Stopping host metrics generator")
	g.scrapes.Stop()

	close(g.stopCh)

	g.metrics.BlitzGeneratorActiveWorkersGauge.Record(ctx, 0, generatorType)

	done := make(chan struct{})
	go func() {
		g.wg.Wait()
		close(done)
	}()

	select {
	case <-done:
		g.logger.Info("Host metrics generator stopped")
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// SupportedTelemetry returns the telemetry types this generator produces.
func (g *Generator) SupportedTelemetry() []telemetry.Type {
	return []telemetry.Type{telemetry.Metrics}
}

func (g *Generator) worker() {
	defer g.wg.Done()

	// g.seed was resolved to a non-negative value in New.
	seed := g.seed
	r := rand.New(rand.NewSource(seed)) // #nosec G404 -- seeded for determinism contract

	// The interval belongs to the collector on the host, so it stops with the
	// host but does not follow its load.
	ticker := g.scrapes.Ticker(0, condition.Source{Hook: g.static.Hook(), Share: 1, Steady: true})
	defer ticker.Stop()

	last := g.static.Hook().Time() // of the last scrape
	for {
		select {
		case <-g.stopCh:
			return
		case <-ticker.Changed():
			if !ticker.Adapt(g.stopCh) { // Safety net: this worker never pauses.
				return
			}
			// The wait has started again, so what has passed of it comes on top.
			g.interval = g.static.Hook().Time().Sub(last) + ticker.Rate()
		case <-ticker.C:
			if ticker.Hold() {
				continue
			}
			g.scrape(r)
			last, g.interval = g.static.Hook().Time(), ticker.Rate()
		}
	}
}

func (g *Generator) scrape(r *rand.Rand) {
	// One permit per scrape, committed only when every scraper's write
	// succeeded, so a partly failed scrape is retried whole on the next tick.
	permit, _, ok := g.tracker.Acquire()
	if !ok {
		return
	}
	failed := false

	ctx := count.WithPermit(context.Background(), permit)

	// The host-identity resource is fixed for this generator's lifetime, so it
	// is built once (StaticResources in New) and shared read-only across every
	// scrape. Scrapers only attach it to the MetricRecords they return — they
	// never mutate it — so handing out the zero-allocation shared map is safe.
	res := g.static.Record()
	if g.machine != nil {
		g.machine.advance(g.interval)
	}
	hook := g.static.Hook()
	state := hook.Now()

	for _, scraper := range g.scrapers {
		points := scraper.Scrape(r, g.hostname, res)
		if len(points) == 0 {
			continue
		}
		drawn := g.machine == nil
		if drawn && g.load != nil {
			setUtilization(points, g.load.At(hook.Time(), state))
			drawn = false
		}
		if state.Latency != 1 {
			strain(points, state.Latency, drawn)
		}
		if err := g.consumer.ConsumeMetrics(ctx, points); err != nil {
			g.logger.Error("Consume metrics error",
				zap.String("scraper", scraper.Name()),
				zap.Error(err),
			)
			g.metrics.BlitzGeneratorWriteErrorsCounter.Add(ctx, 1, generatorType,
				metric.WithAttributeSet(attribute.NewSet(attribute.String("scraper", scraper.Name()))),
			)
			failed = true
			continue
		}
		g.metrics.BlitzGeneratorEntriesCounter.Add(ctx, int64(len(points)), generatorType)
	}
	if failed {
		permit.Release()
		return
	}
	permit.Commit()
}

func setUtilization(points []embed.MetricPoint, v float64) {
	for _, p := range points {
		if p.Name == "system.cpu.utilization" {
			*p.DoubleValue = v
		}
	}
}

// strain raises the load of a host on which everything takes longer: work piles
// up, so the load averages rise as much. The CPU utilization does too, until the
// CPUs are full. When it is not drawn but that of the processes, the machine has
// raised it there, and so has a load that is shared.
func strain(points []embed.MetricPoint, latency float64, drawn bool) {
	for _, p := range points {
		switch p.Name {
		case "system.cpu.load_average.1m", "system.cpu.load_average.5m", "system.cpu.load_average.15m":
			*p.DoubleValue *= latency
		case "system.cpu.utilization":
			if drawn {
				*p.DoubleValue = min(1, *p.DoubleValue*latency)
			}
		}
	}
}

// buildScrapers creates the scrapers based on the provided names.
// If names is empty, all scrapers are enabled but process, which needs a
// machine m. With one, the cpu, memory and processes scrapers report on it.
func buildScrapers(names []string, m *machine, network *networkScraper) []Scraper {
	all := allScrapers(m, network)

	if len(names) == 0 {
		return all
	}

	nameSet := make(map[string]struct{}, len(names))
	for _, n := range names {
		nameSet[n] = struct{}{}
	}

	var result []Scraper
	for _, s := range all {
		if _, ok := nameSet[s.Name()]; ok {
			result = append(result, s)
		}
	}
	return result
}

func allScrapers(m *machine, network *networkScraper) []Scraper {
	all := []Scraper{
		&cpuScraper{machine: m},
		&memoryScraper{machine: m},
		&diskScraper{},
		network,
		&filesystemScraper{},
		&loadScraper{},
		&pagingScraper{},
		&processesScraper{machine: m},
	}
	if m != nil {
		all = append(all, &processScraper{machine: m})
	}
	return all
}
