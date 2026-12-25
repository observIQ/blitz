package traces

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	mathrand "math/rand"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/generator"
	"github.com/observiq/blitz/generator/count"
	"github.com/observiq/blitz/generator/resource"
	"github.com/observiq/blitz/internal/condition"
	"github.com/observiq/blitz/internal/datagen"
	"github.com/observiq/blitz/internal/generator/pacing"
	"github.com/observiq/blitz/internal/traffic"
	"github.com/observiq/blitz/telemetry"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.uber.org/zap"
)

const (
	generatorType = "traces"

	// stopDrainTimeout caps how long Stop waits for already-scheduled
	// span-emission timers to fire and drain to the consumer when the
	// caller's ctx has no earlier deadline. Sized well above the usual
	// longest trace, plus headroom for a backed-up consumer: all spans end
	// within 510ms, and within about 4s in an incident, which stretches them
	// up to 8 times. Incidents that overlap multiply, and can take longer.
	stopDrainTimeout = 20 * time.Second

	// maxOpenTraces limits the traces that have started and are not sent yet. They live
	// for half a second at most, or for several seconds in an incident that stretches
	// them. So only a consumer that is too slow reaches it, or an incident at thousands
	// of traces a second. The workers then wait, as those of the other generators do.
	maxOpenTraces = 20000
)

// Traffic is what a program has to do with others in the environment. Each part is
// nil when it has nothing of the kind.
type Traffic struct {
	Requests        *traffic.Requests // the ones it answers
	Database, Cache *traffic.Sessions // its connections to these
}

// Config configures the traces generator.
type Config struct {
	// Logger is the zap logger used for diagnostic output. Required.
	Logger *zap.Logger
	// Workers is the number of worker goroutines (each emits one trace
	// per Rate). Required, >= 1.
	Workers int
	// Rate is the per-worker trace-start interval. Required, > 0.
	Rate time.Duration
	// Hostname is the simulated hostname these traces describe (populates
	// Span.Metadata.Resource["host.name"]). When set it wins: it replaces
	// only the hostname of Identity (OS, arch and the rest stay), or names
	// the synthesized host when Identity is nil. When empty, Identity's
	// hostname is used; with no Identity a deterministic Linux-style
	// hostname is generated from Seed via datagen.GenerateHostname, matching
	// the hostmetrics convention so both signals attribute to the same
	// simulated machine under the same Seed.
	Hostname string
	// Identity, when non-nil, is the resolved simulated host these traces
	// describe. Its full host.* / os.* / deployment.* projection
	// becomes the static resource on every span. When nil, a minimal
	// Linux-style identity is synthesized from Hostname, preserving the prior
	// standalone-CLI behavior.
	Identity *datagen.SystemIdentity
	// Hook tells the state of that host, or of the program on it that the traces
	// come from. Database and Cache tell the state of the servers the program
	// calls. Nil means that nothing happens to them.
	Hook            *condition.Hook
	Database, Cache condition.Peers
	// Traffic are the connections of the program. With the zero value it calls
	// made-up servers, and nothing says who calls it.
	Traffic Traffic
	// Consumer receives each emitted span individually as it "completes"
	// (its EndTime is reached on wall-clock). Required.
	Consumer embed.TraceConsumer
	// Seed controls per-worker RNG seeding for span content.
	// Negative → randomize: resolved once in New to time.Now().UnixNano(),
	// logged as "seed" at Start, then worker N gets that seed+N.
	// 0 or positive → deterministic (worker N gets seed Seed+N), so
	// trace structure — span Name, Kind, StatusCode, Attributes,
	// child count — is reproducible across runs.
	//
	// Programmatic Go callers see the literal value here. The config
	// layer defaults an omitted `seed:` to -1, so YAML, env, and flag
	// users get random data unless they set a seed; an explicit 0 is
	// deterministic.
	//
	// TraceID and SpanID are NOT governed by Seed: they come from
	// crypto/rand and are always globally unique. This preserves
	// uniqueness across blitz instances that share a Seed but
	// participate in the same downstream pipeline.
	Seed int64
	// Telemetry supplies the OTel providers blitz routes its own
	// self-telemetry through. The zero value falls back to the process
	// global providers.
	Telemetry embed.TelemetrySettings
}

// Generator implements embed.ProducerModule for synthetic distributed
// traces.
//
// Each generated trace consists of 2–5 spans: a root HTTP server span
// plus a randomly-chosen subset of child spans (database query, cache
// lookup, internal processing, downstream HTTP client call, input
// validation). The child count and child kinds are seeded by Config.Seed.
//
// Each span is emitted **individually** at its EndTime via time.AfterFunc,
// so the emission timeline mimics a real distributed system where spans
// complete at different wall-clock moments — not a synthetic batch that
// arrives all at once. This is a load-bearing design choice for
// downstream distributed-blitz simulation where a single trace may span
// multiple blitz instances.
type Generator struct {
	embed.ProducerMarker

	logger   *zap.Logger
	load     *pacing.Load
	hostname string
	static   *resource.StaticResources
	database condition.Peers
	traffic  Traffic
	cache    condition.Peers
	hooked   bool // something can happen to the host or the servers it uses
	consumer embed.TraceConsumer
	seed     int64
	metrics  *generator.Metrics

	wg      sync.WaitGroup
	stopCh  chan struct{}
	tracker *count.Tracker
	// slots has a place for each trace with spans that are not sent yet.
	slots chan struct{}
}

// Compile-time assertion that *Generator implements embed.ProducerModule.
var _ embed.ProducerModule = (*Generator)(nil)

// New creates a new traces generator. The supplied embed.TraceConsumer
// receives spans individually as each span's EndTime is reached on
// wall-clock — see Generator's doc for the rationale.
func New(cfg Config) (*Generator, error) {
	if cfg.Logger == nil {
		return nil, fmt.Errorf("logger cannot be nil")
	}
	if cfg.Consumer == nil {
		return nil, fmt.Errorf("TraceConsumer cannot be nil")
	}
	if cfg.Workers < 1 {
		return nil, fmt.Errorf("workers must be 1 or greater, got %d", cfg.Workers)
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
	// a set Hostname replacing only its hostname; otherwise a minimal
	// Linux-style identity synthesized from the Hostname knob. The resource
	// projection is built once here and reused for every span.
	var sys *datagen.SystemIdentity
	if cfg.Identity != nil {
		sys = cfg.Identity.WithHostname(cfg.Hostname)
	} else {
		sys = syntheticIdentity(cfg)
	}

	return &Generator{
		logger:   cfg.Logger.Named("generator-traces"),
		load:     pacing.NewLoad(cfg.Workers, cfg.Rate),
		hostname: sys.Hostname,
		static:   resource.FromIdentity(sys, generatorType).Under(cfg.Hook),
		consumer: cfg.Consumer,
		seed:     cfg.Seed,
		database: cfg.Database,
		traffic:  cfg.Traffic,
		cache:    cfg.Cache,
		hooked:   cfg.Hook != nil,
		metrics:  metrics,
		stopCh:   make(chan struct{}),
		slots:    make(chan struct{}, maxOpenTraces),
	}, nil
}

// syntheticIdentity builds a minimal Linux-style host identity from the Hostname
// knob, used when no simulated Environment identity is wired (cfg.Identity ==
// nil). When cfg.Hostname is empty a hostname is generated deterministically
// from Seed, matching the hostmetrics convention so both signals attribute to
// the same simulated machine under the same Seed.
func syntheticIdentity(cfg Config) *datagen.SystemIdentity {
	hostname := cfg.Hostname
	if hostname == "" {
		// Hostname-only RNG; seeded once at construction since the
		// simulated host is fixed for the lifetime of the generator.
		hostname = datagen.GenerateHostname(
			mathrand.New(mathrand.NewSource(cfg.Seed)), // #nosec G404 -- seeded for determinism contract
			datagen.StyleLinux,
			datagen.AllMythologyNames,
		)
	}
	return &datagen.SystemIdentity{Hostname: hostname}
}

// Name returns the module identifier for ProducerModule.
func (g *Generator) Name() string { return generatorType }

// Load is how much the generator sends, which can change while it runs.
func (g *Generator) Load() *pacing.Load { return g.load }

// SetCountTracker sets the count tracker for finite generation.
//
// **Counting semantics:** one permit equals one *trace*, not one
// span. A trace emits 2–5 spans and counts as delivered once all of
// them are; if any span fails, the permit is released and a later
// trace takes its place. Hosts that want a span-count budget should
// multiply their intended cap by the max span count.
func (g *Generator) SetCountTracker(tracker *count.Tracker) {
	g.tracker = tracker
}

// Start launches the worker goroutines.
func (g *Generator) Start(_ context.Context) error {
	workers, rate := g.load.Get()
	g.logger.Info("Starting traces generator",
		zap.Int("workers", workers),
		zap.Duration("rate", rate),
		zap.String("hostname", g.hostname),
		zap.Int64("seed", g.seed),
	)

	g.load.Start(func(id int) {
		g.wg.Add(1)
		go g.worker(id)
	}, g.metrics.WorkersRecorder(generatorType))

	return nil
}

// Stop signals workers to exit and attempts to drain any pending
// span-emission timers — every span scheduled before Stop is delivered
// to the consumer at its EndTime as if Stop had not been called. This
// keeps trace shapes coherent for the consumer (no half-emitted traces)
// and matches the distributed-blitz contract that spans are not silently
// dropped at shutdown.
//
// Stop returns when either (a) all pending timers have fired and their
// emissions completed, or (b) the bounding context (ctx.Done() or
// stopDrainTimeout, whichever fires first) elapses. On (b), Stop returns
// the bounding context's error — but any time.AfterFunc callbacks still
// pending at that moment will continue to fire on their original
// schedule. Their emissions complete asynchronously after Stop has
// returned; the Generator object stays reachable from the runtime until
// the last pending callback runs, at which point it becomes
// garbage-collectible. This is not a leak — every callback eventually
// resolves and the wg drains — but callers should be aware that "Stop
// returned a timeout error" does not mean "no further emissions will
// reach the consumer".
//
// If the strict "no emissions after Stop returns" semantic is required,
// the caller can wrap the supplied consumer in a guard that drops
// post-Stop ConsumeTraces calls.
func (g *Generator) Stop(ctx context.Context) error {
	g.logger.Info("Stopping traces generator")
	g.load.Stop()

	close(g.stopCh)

	g.metrics.BlitzGeneratorActiveWorkersGauge.Record(ctx, 0, generatorType)

	drainCtx, cancel := context.WithTimeout(ctx, stopDrainTimeout)
	defer cancel()

	done := make(chan struct{})
	go func() {
		g.wg.Wait()
		close(done)
	}()

	select {
	case <-done:
		g.logger.Info("Traces generator stopped")
		return nil
	case <-drainCtx.Done():
		g.logger.Warn("Traces generator stop drain bounded",
			zap.Duration("bound", stopDrainTimeout),
			zap.Error(drainCtx.Err()),
		)
		return drainCtx.Err()
	}
}

// SupportedTelemetry returns the telemetry types this generator produces.
func (g *Generator) SupportedTelemetry() []telemetry.Type {
	return []telemetry.Type{telemetry.Traces}
}

func (g *Generator) worker(id int) {
	defer g.wg.Done()

	// g.seed was resolved to a non-negative value in New.
	seed := g.seed + int64(id)
	r := mathrand.New(mathrand.NewSource(seed)) // #nosec G404 -- seeded for determinism contract

	ticker := g.load.Ticker(id, condition.Source{Hook: g.static.Hook(), Share: 1})
	defer ticker.Stop()

	for {
		select {
		case <-g.stopCh:
			return
		case <-ticker.Changed():
			if !ticker.Adapt(g.stopCh) {
				return
			}
		case <-ticker.C:
			if ticker.Hold() {
				continue
			}
			if !g.open() {
				return
			}
			g.startTrace(r)
		}
	}
}

// childKind enumerates the kinds of child spans a trace may contain.
// startTrace picks 1–4 of these per trace to produce a 2–5 span shape.
type childKind int

const (
	childDBQuery childKind = iota
	childCacheLookup
	childInternalProcessing
	childDownstreamHTTP
	childInputValidation
)

var allChildKinds = []childKind{
	childDBQuery,
	childCacheLookup,
	childInternalProcessing,
	childDownstreamHTTP,
	childInputValidation,
}

// open waits for a place for one more trace. It is false once the generator stops.
func (g *Generator) open() bool {
	select {
	case g.slots <- struct{}{}:
		return true
	case <-g.stopCh:
		return false
	}
}

// startTrace generates the spans for one trace and schedules each span
// to be emitted individually at its EndTime via time.AfterFunc. The
// trace's spans land in the consumer at different wall-clock moments,
// matching how spans arrive from a real distributed system. The caller
// has a place from open, which is free again after the last span.
func (g *Generator) startTrace(r *mathrand.Rand) {
	// Count tracker semantics: 1 trace = 1 permit (see SetCountTracker).
	permit, _, ok := g.tracker.Acquire()
	if !ok {
		<-g.slots
		return
	}
	// Each span holds the permit until it is sent, and the generator's own
	// commit after scheduling them all keeps an early span from settling the
	// trace before the rest exist.
	ctx := count.WithPermit(context.Background(), permit)
	defer permit.Commit()

	// The static host-identity resource is shared read-only; each span takes a
	// defensive clone (cloneResource) so per-span mutations can't bleed across
	// spans or into the shared set.
	res := g.static.Record()

	traceID := generateTraceID()
	// One moment for the times and the states of all spans, so that they agree.
	now := g.static.Hook().Time()

	// Root span: HTTP server
	rootSpanID := generateSpanID()
	method := httpMethods[r.Intn(len(httpMethods))]              // #nosec G404
	path := httpPaths[r.Intn(len(httpPaths))]                    // #nosec G404
	statusCode := httpStatusCodes[r.Intn(len(httpStatusCodes))]  // #nosec G404
	duration := time.Duration(r.Intn(500)+10) * time.Millisecond // #nosec G404
	state := g.static.Hook().At(now)
	duration = state.Stretch(duration)
	if state.Fails(r) {
		statusCode = http.StatusInternalServerError
	}

	rootSpan := embed.Span{
		TraceID:    traceID,
		SpanID:     rootSpanID,
		Name:       fmt.Sprintf("%s %s", method, path),
		Kind:       embed.SpanKindServer,
		StartTime:  now,
		EndTime:    now.Add(duration),
		StatusCode: statusCodeFromHTTP(statusCode),
		Metadata: embed.SpanMetadata{
			Resource: cloneResource(res),
			Attributes: map[string]any{
				"http.method":      method,
				"http.target":      path,
				"http.status_code": statusCode,
				"http.scheme":      "https",
				"net.host.name":    g.hostname,
				"net.host.port":    443,
			},
		},
	}
	if requests := g.traffic.Requests; requests != nil {
		attributes := rootSpan.Metadata.Attributes
		protocol, port := requests.Listens()
		attributes["http.scheme"], attributes["net.host.port"] = protocol, int(port)
		if request, _, ok := requests.Next(); ok {
			attributes["http.scheme"], attributes["net.host.port"] = request.Protocol, int(request.Server.Port)
			attributes["net.sock.peer.addr"], attributes["net.sock.peer.port"] = request.Client.IP.String(), int(request.Client.Port)
		}
	}
	// Pick 1-4 child kinds (random subset, no duplicates) → total 2-5 spans.
	childCount := r.Intn(4) + 1 // #nosec G404
	shuffled := make([]childKind, len(allChildKinds))
	copy(shuffled, allChildKinds)
	r.Shuffle(len(shuffled), func(i, j int) { shuffled[i], shuffled[j] = shuffled[j], shuffled[i] })

	cursorStart := now
	children := make([]embed.Span, 0, childCount)
	for i := range childCount {
		child := g.buildChildSpan(r, shuffled[i], traceID, rootSpanID, cursorStart, res, state)
		if child.StatusCode != 0 && shuffled[i] != childCacheLookup {
			// The request fails with the call that it needs. It can do without the
			// cache.
			rootSpan.Metadata.Attributes["http.status_code"] = http.StatusInternalServerError
			rootSpan.StatusCode = statusCodeFromHTTP(http.StatusInternalServerError)
		}
		if g.hooked && child.EndTime.After(rootSpan.EndTime) {
			rootSpan.EndTime = child.EndTime // and waits for a slow one
		}
		children = append(children, child)
		// Stagger child start times within the root's window so spans
		// don't all start at `now` — keeps the shape realistic.
		cursorStart = cursorStart.Add(time.Duration(r.Intn(40)) * time.Millisecond) // #nosec G404
	}

	var left atomic.Int64
	left.Store(int64(1 + len(children)))
	done := func() {
		if left.Add(-1) == 0 {
			<-g.slots
		}
	}
	g.scheduleEmission(ctx, rootSpan, state.StartedAt, done)
	for _, child := range children {
		g.scheduleEmission(ctx, child, state.StartedAt, done)
	}
}

// call makes sp a call to a server. The call fails when the server is down at its
// start or at its end.
func call(r *mathrand.Rand, sp *embed.Span, server condition.Peers) {
	state := server.StateAt(sp.StartTime)
	took := state.Stretch(sp.EndTime.Sub(sp.StartTime))
	sp.EndTime = sp.StartTime.Add(took)
	switch {
	case state.Absent, server.StateAt(sp.EndTime).Absent:
		sp.StatusCode, sp.StatusMessage = spanError, "connection failed"
	case state.Fails(r):
		sp.StatusCode, sp.StatusMessage = spanError, "server error"
	}
}

// databases are the values of db.system for the protocols of databases and caches, in
// version 1.20 of the semantic conventions.
var databases = map[string]string{
	"postgresql": "postgresql", "mysql": "mysql", "tds": "mssql", "tns": "oracle", "drda": "db2", "resp": "redis",
}

// name writes into sp, a call, which server it goes to on which of the program's
// connections.
func name(r *mathrand.Rand, sp *embed.Span, connections *traffic.Sessions) {
	if connections == nil {
		return
	}
	c, remote := connections.Open(r.Uint64()) // #nosec G404
	attributes := sp.Metadata.Attributes
	attributes["db.system"] = databases[c.Protocol]
	attributes["net.peer.name"], attributes["net.peer.port"] = c.Server.Host, int(c.Server.Port)
	if !remote {
		return
	}
	attributes["net.sock.peer.addr"] = c.Server.IP.String()
	if c.Client.Port != 0 {
		attributes["net.sock.host.addr"], attributes["net.sock.host.port"] = c.Client.IP.String(), int(c.Client.Port)
	}
}

func (g *Generator) buildChildSpan(r *mathrand.Rand, kind childKind, traceID, parentID string, earliestStart time.Time, res map[string]any, state *condition.State) embed.Span {
	spanID := generateSpanID()
	startOffset := time.Duration(r.Intn(50)) * time.Millisecond // #nosec G404
	start := earliestStart.Add(startOffset)

	sp := embed.Span{
		TraceID:      traceID,
		SpanID:       spanID,
		ParentSpanID: parentID,
		StartTime:    start,
		StatusCode:   0,
		Metadata: embed.SpanMetadata{
			Resource:   cloneResource(res),
			Attributes: map[string]any{},
		},
	}

	switch kind {
	case childDBQuery:
		op := dbOperations[r.Intn(len(dbOperations))]          // #nosec G404
		dur := time.Duration(r.Intn(100)+1) * time.Millisecond // #nosec G404
		sp.Name = op
		sp.Kind = embed.SpanKindClient
		sp.EndTime = start.Add(dur)
		sp.Metadata.Attributes["db.system"] = "postgresql"
		sp.Metadata.Attributes["db.statement"] = op
		sp.Metadata.Attributes["db.name"] = "production"
		sp.Metadata.Attributes["net.peer.name"] = "db.internal"
		sp.Metadata.Attributes["net.peer.port"] = 5432
		name(r, &sp, g.traffic.Database)
		call(r, &sp, g.database)
	case childCacheLookup:
		op := cacheOperations[r.Intn(len(cacheOperations))]   // #nosec G404
		dur := time.Duration(r.Intn(20)+1) * time.Millisecond // #nosec G404
		sp.Name = op
		sp.Kind = embed.SpanKindClient
		sp.EndTime = start.Add(dur)
		sp.Metadata.Attributes["db.system"] = "redis"
		sp.Metadata.Attributes["db.operation"] = op
		sp.Metadata.Attributes["net.peer.name"] = "cache.internal"
		sp.Metadata.Attributes["net.peer.port"] = 6379
		name(r, &sp, g.traffic.Cache)
		call(r, &sp, g.cache)
	case childInternalProcessing:
		stage := processingStages[r.Intn(len(processingStages))] // #nosec G404
		dur := time.Duration(r.Intn(200)+5) * time.Millisecond   // #nosec G404
		sp.Name = "process_request"
		sp.Kind = embed.SpanKindInternal
		sp.EndTime = start.Add(state.Stretch(dur))
		sp.Metadata.Attributes["processing.stage"] = stage
	case childDownstreamHTTP:
		method := httpMethods[r.Intn(len(httpMethods))]        // #nosec G404
		host := downstreamHosts[r.Intn(len(downstreamHosts))]  // #nosec G404
		path := httpPaths[r.Intn(len(httpPaths))]              // #nosec G404
		dur := time.Duration(r.Intn(300)+5) * time.Millisecond // #nosec G404
		sp.Name = fmt.Sprintf("%s %s", method, path)
		sp.Kind = embed.SpanKindClient
		sp.EndTime = start.Add(dur)
		sp.Metadata.Attributes["http.method"] = method
		sp.Metadata.Attributes["http.url"] = fmt.Sprintf("https://%s%s", host, path)
		sp.Metadata.Attributes["net.peer.name"] = host
	case childInputValidation:
		dur := time.Duration(r.Intn(10)+1) * time.Millisecond // #nosec G404
		sp.Name = "validate_input"
		sp.Kind = embed.SpanKindInternal
		sp.EndTime = start.Add(state.Stretch(dur))
		sp.Metadata.Attributes["validation.scheme"] = "json-schema"
	}

	return sp
}

// scheduleEmission arranges for `sp` to be delivered to the consumer at
// `sp.EndTime` on the clock of the hook. If EndTime is already in the past (rare,
// e.g. a span with zero duration), the emission happens immediately on
// a fresh goroutine to keep the caller non-blocking.
//
// Each pending emission is tracked in g.wg so Stop drains all in-flight
// timers within the bound. Stop does NOT cancel pending emissions: the
// emission fires whether or not stopCh is closed, because dropping spans
// silently at shutdown produces incoherent traces downstream.
//
// started is when the program behind the span started. A span that ends while
// the program is down, or after it has started again, was lost with it. done is called
// once the span is sent or lost.
func (g *Generator) scheduleEmission(ctx context.Context, sp embed.Span, started time.Time, done func()) {
	g.wg.Add(1)
	sent := count.Hold(ctx)
	delay := sp.EndTime.Sub(g.static.Hook().Time())
	if delay <= 0 {
		go func() {
			defer g.wg.Done()
			defer done()
			sent(g.emitSpan(ctx, sp, started))
		}()
		return
	}
	time.AfterFunc(delay, func() {
		defer g.wg.Done()
		defer done()
		sent(g.emitSpan(ctx, sp, started))
	})
}

func (g *Generator) emitSpan(ctx context.Context, sp embed.Span, started time.Time) error {
	if state := g.static.Hook().Now(); state.Absent || !state.StartedAt.Equal(started) {
		return errProgramGone
	}
	if err := g.consumer.ConsumeTraces(ctx, []embed.Span{sp}); err != nil {
		g.logger.Debug("Consume trace error", zap.Error(err))
		g.metrics.BlitzGeneratorWriteErrorsCounter.Add(ctx, 1, generatorType,
			metric.WithAttributeSet(attribute.NewSet(attribute.String("span_kind", string(sp.Kind)))),
		)
		return err
	}
	g.metrics.BlitzGeneratorEntriesCounter.Add(ctx, 1, generatorType)
	return nil
}

// cloneResource returns a defensive copy so per-span mutations (e.g. a
// future host-base merge in the runner) can't bleed across spans.
func cloneResource(src map[string]any) map[string]any {
	out := make(map[string]any, len(src))
	for k, v := range src {
		out[k] = v
	}
	return out
}

var (
	httpMethods      = []string{"GET", "POST", "PUT", "DELETE", "PATCH"}
	httpPaths        = []string{"/api/users", "/api/orders", "/api/products", "/api/health", "/api/auth/login", "/api/search"}
	httpStatusCodes  = []int{200, 200, 200, 201, 204, 301, 400, 401, 403, 404, 500}
	dbOperations     = []string{"SELECT users", "INSERT orders", "UPDATE products", "DELETE sessions", "SELECT COUNT(*) FROM events"}
	cacheOperations  = []string{"GET session", "SET session", "DEL session", "GET feature_flag"}
	processingStages = []string{"validation", "authorization", "serialization", "transform"}
	downstreamHosts  = []string{"auth.example.com", "inventory.example.com", "billing.example.com"}
)

// spanError is the status code Error of a span.
const spanError = 2

// errProgramGone is why a span is lost, and with it the trace's place in a count.
var errProgramGone = errors.New("the program went down before the span ended")

func statusCodeFromHTTP(code int) int {
	if code >= 500 {
		return spanError
	}
	return 0 // Unset
}

func generateTraceID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func generateSpanID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
