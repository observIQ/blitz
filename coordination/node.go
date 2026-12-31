package coordination

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"math/rand/v2"
	"net"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/nats-io/nats.go"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

const (
	// inboundQueueSize bounds the received messages waiting to be handled.
	// Handling never blocks on a subscriber, so only an extreme burst fills
	// it. NATS then drops messages: states are repaired, events are counted.
	inboundQueueSize = 8192

	// defaultClaimTimeout is how long Start waits for an answer before it asks
	// again whether the instance name is free.
	defaultClaimTimeout = 2 * time.Second
	// defaultFetchTimeout is how long Fetch waits for each chunk.
	defaultFetchTimeout = 5 * time.Second
	// dialTimeout bounds one attempt to open a connection.
	dialTimeout = 2 * time.Second
	// connectRetryWait is the pause between rounds of connection attempts.
	connectRetryWait = 250 * time.Millisecond
	// flushTimeout bounds the round trip to the server on Start, Stop and Offer.
	flushTimeout = 5 * time.Second

	// warnWindow limits each repeating warning to one line per window.
	warnWindow = time.Minute
)

// Options are a Node's optional dependencies.
type Options struct {
	// Logger receives diagnostics. Nil logs nothing.
	Logger *zap.Logger
	// MeterProvider receives the Node's own metrics. Nil uses the process
	// global.
	MeterProvider metric.MeterProvider
	// TracerProvider receives the Node's own spans. Nil uses the process
	// global.
	TracerProvider trace.TracerProvider
	// Clock drives heartbeats and timeouts. Nil uses the real clock.
	Clock clockwork.Clock
}

// Node is one instance's connection to its simulation. Its methods are safe
// for concurrent use.
type Node struct {
	cfg          Config
	logger       *zap.Logger
	warn         *zap.Logger // sampled, for warnings a peer can trigger at will
	clock        clockwork.Clock
	metrics      *Metrics
	tracer       trace.Tracer
	identity     trace.SpanStartOption   // the attributes of every span
	producer     []trace.SpanStartOption // for the span of a sent message
	incarnation  uint64
	claimTimeout time.Duration
	fetchTimeout time.Duration // for each chunk

	// ctx ends when Stop is called, Start fails, or the instance name turns out
	// to belong to another process.
	ctx    context.Context
	cancel context.CancelFunc

	inbound     chan *nats.Msg
	reconnected chan struct{}
	natsClosed  chan struct{} // closed after the connection's last callback
	loopDone    chan struct{}
	handlers    sync.WaitGroup

	// lifecycle serializes Start and Stop, and guards started.
	lifecycle sync.Mutex
	started   bool

	// joined is the span of joining, set by Start before the run loop begins.
	joined trace.SpanContext

	// publishing keeps revisions and sequences in the order they are sent. It
	// guards sequences, and is taken before mu.
	publishing sync.Mutex
	sequences  map[string]uint64 // by topic

	// mu guards everything below.
	mu         sync.RWMutex
	nc         *nats.Conn // set once, by Start
	running    bool
	superseded bool
	revision   uint64
	states     map[string]heldState
	peers      map[string]*peer
	topics     map[string]*topicSubscriptions
	watchers   map[chan struct{}]struct{}
	offers     map[string]*offer
}

type heldState struct {
	revision uint64
	payload  Payload
	span     trace.SpanContext
}

// peer is what this instance knows about another.
type peer struct {
	incarnation uint64
	lastSeen    time.Time
	// announced is the newest revision heard of. synced is the revision up to
	// which nothing is missing.
	announced uint64
	synced    uint64
	// syncing is set while a sync request is unanswered.
	syncing bool
	states  map[string]heldState
}

// New returns a Node that is not connected yet.
func New(cfg Config, opts Options) (*Node, error) {
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("coordination config: %w", err)
	}
	cfg.Servers = slices.Clone(cfg.Servers)
	if cfg.TLS != nil {
		cfg.TLS = cfg.TLS.Clone()
	}
	metrics, err := NewMetrics(opts.MeterProvider)
	if err != nil {
		return nil, fmt.Errorf("build coordination metrics: %w", err)
	}
	logger := opts.Logger
	if logger == nil {
		logger = zap.NewNop()
	}
	clock := opts.Clock
	if clock == nil {
		clock = clockwork.NewRealClock()
	}
	identity := trace.WithAttributes(attrSimulation.String(cfg.Simulation), attrInstance.String(cfg.Instance))
	ctx, cancel := context.WithCancel(context.Background())
	return &Node{
		cfg:    cfg,
		logger: logger,
		warn: logger.WithOptions(zap.WrapCore(func(core zapcore.Core) zapcore.Core {
			return zapcore.NewSamplerWithOptions(core, warnWindow, 1, 0)
		})),
		clock:        clock,
		metrics:      metrics,
		tracer:       newTracer(opts.TracerProvider),
		identity:     identity,
		producer:     []trace.SpanStartOption{identity, trace.WithSpanKind(trace.SpanKindProducer)},
		incarnation:  newIncarnation(clock.Now()),
		claimTimeout: defaultClaimTimeout,
		fetchTimeout: defaultFetchTimeout,
		ctx:          ctx,
		cancel:       cancel,
		inbound:      make(chan *nats.Msg, inboundQueueSize),
		reconnected:  make(chan struct{}, 1),
		natsClosed:   make(chan struct{}),
		loopDone:     make(chan struct{}),
		sequences:    map[string]uint64{},
		states:       map[string]heldState{},
		peers:        map[string]*peer{},
		topics:       map[string]*topicSubscriptions{},
		watchers:     map[chan struct{}]struct{}{},
		offers:       map[string]*offer{},
	}, nil
}

// Start connects and joins the simulation. It waits up to StartTimeout for a
// NATS server, and returns ErrDuplicateInstance if a live process has the
// instance name. When a crashed one still seems to have it, Start waits until
// that has been silent for MemberTimeout. It does not wait to learn of the other
// instances.
//
// ctx bounds Start only. The Node runs until Stop, and can be started once.
func (n *Node) Start(ctx context.Context) (err error) {
	n.lifecycle.Lock()
	defer n.lifecycle.Unlock()
	if n.started || n.ctx.Err() != nil {
		return errors.New("coordination node was already started or stopped")
	}
	n.started = true
	release := context.AfterFunc(ctx, n.cancel)
	defer release()
	spanCtx, span := n.StartSpan(ctx, "blitz.coordination.join")
	defer func() { EndSpan(span, err) }()
	n.joined = span.SpanContext()

	nc, err := n.connect()
	if err == nil {
		setServer(span, nc)
		err = n.join(spanCtx, nc)
		if err == nil && !release() {
			// ctx ended after the last step that would have noticed.
			err = ctx.Err()
		}
		if err != nil {
			n.mu.Lock()
			n.superseded = errors.Is(err, ErrDuplicateInstance)
			n.running = false
			n.mu.Unlock()
			// First, so that closing is not logged as a lost connection.
			n.cancel()
			nc.Close()
			<-n.natsClosed
		}
	}
	if err != nil {
		n.cancel()
		// A Subscribe that saw the node alive holds the lock until its handler runs.
		// None can start one after this, so the wait is for all of them.
		n.mu.Lock()
		n.mu.Unlock()
		n.handlers.Wait()
		if ctx.Err() != nil && !errors.Is(err, ctx.Err()) {
			// The connection only sees the Node's own context end.
			err = errors.Join(ctx.Err(), err)
		}
		return err
	}
	n.logger.Info("joined the coordination bus",
		zap.String("server", nc.ConnectedUrlRedacted()),
		zap.String("simulation", n.cfg.Simulation),
		zap.String("instance", n.cfg.Instance))
	n.recordMembers()
	// Created here so that a fake clock sees it once Start returns.
	go n.run(n.clock.NewTicker(n.cfg.HeartbeatInterval))
	return nil
}

// dialer ends a connection attempt when ctx does.
type dialer struct{ ctx context.Context }

func (d dialer) Dial(network, address string) (net.Conn, error) {
	return (&net.Dialer{Timeout: dialTimeout}).DialContext(d.ctx, network, address)
}

// connect tries the servers until one accepts, StartTimeout passes, or the
// Node's context ends.
func (n *Node) connect() (*nats.Conn, error) {
	opts := []nats.Option{
		nats.Name("blitz " + n.cfg.Instance),
		nats.Timeout(dialTimeout),
		nats.SetCustomDialer(dialer{n.ctx}),
		// Keep trying for as long as the Node runs, whatever the server says.
		nats.MaxReconnects(-1),
		nats.IgnoreAuthErrorAbort(),
		// Without its own messages, a claim that nobody else hears comes back
		// as one without responders.
		nats.NoEcho(),
		// Never hold messages back while disconnected: states are synced
		// after the reconnect, and an event sent late would be misleading.
		nats.ReconnectBufSize(-1),
		nats.DisconnectErrHandler(func(_ *nats.Conn, err error) {
			if n.ctx.Err() == nil {
				n.logger.Warn("lost the connection to the NATS server, reconnecting", zap.Error(err))
			}
		}),
		nats.ReconnectHandler(func(nc *nats.Conn) {
			n.logger.Info("reconnected to a NATS server", zap.String("server", nc.ConnectedUrlRedacted()))
			select {
			case n.reconnected <- struct{}{}:
			default:
			}
		}),
		nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) {
			if n.ctx.Err() == nil {
				// In the message, since the sampler tells warnings apart by it.
				n.warn.Warn("NATS error: " + err.Error())
			}
		}),
		nats.ClosedHandler(func(*nats.Conn) { close(n.natsClosed) }),
	}
	if n.cfg.Username != "" {
		opts = append(opts, nats.UserInfo(n.cfg.Username, n.cfg.Password))
	}
	if n.cfg.Token != "" {
		opts = append(opts, nats.Token(n.cfg.Token))
	}
	if n.cfg.CredentialsFile != "" {
		opts = append(opts, nats.UserCredentials(n.cfg.CredentialsFile))
	}
	if n.cfg.TLS != nil {
		opts = append(opts, nats.Secure(n.cfg.TLS))
	}

	deadline := n.clock.Now().Add(n.cfg.StartTimeout)
	for attempt := 0; ; attempt++ {
		nc, err := nats.Connect(strings.Join(n.cfg.Servers, ","), opts...)
		if err == nil {
			return nc, nil
		}
		// Waiting fixes an absent server, not a refused credential.
		err = fmt.Errorf("connect to NATS: %w", err)
		switch {
		case n.ctx.Err() != nil:
			return nil, err
		case isAuthError(err):
			return nil, WithErrorType(err, "unauthorized")
		case !n.clock.Now().Before(deadline):
			return nil, WithErrorType(err, "unreachable")
		}
		if attempt == 0 {
			n.logger.Warn("waiting for a NATS server", zap.Duration("timeout", n.cfg.StartTimeout), zap.Error(err))
		}
		select {
		case <-n.ctx.Done():
		case <-n.clock.After(connectRetryWait):
		}
	}
}

func isAuthError(err error) bool {
	return errors.Is(err, nats.ErrAuthorization) || errors.Is(err, nats.ErrAuthExpired) || errors.Is(err, nats.ErrAuthRevoked)
}

// join claims the instance name, subscribes, and announces the instance. ctx
// only carries the span.
func (n *Node) join(ctx context.Context, nc *nats.Conn) error {
	// First, so that of two processes that start together, at least one hears
	// the other's claim.
	for _, subject := range []string{n.memberSubject(), n.directSubject(n.cfg.Instance)} {
		if _, err := nc.ChanSubscribe(subject, n.inbound); err != nil {
			return fmt.Errorf("subscribe to %s: %w", subject, err)
		}
	}
	if err := n.claim(nc, trace.SpanContextFromContext(ctx)); err != nil {
		return err
	}
	if err := n.subscribeAll(nc); err != nil {
		return err
	}
	if err := n.announce(ctx, nc, kindJoin); err != nil {
		return fmt.Errorf("announce the instance: %w", err)
	}
	flushCtx, flushCancel := context.WithTimeout(n.ctx, flushTimeout)
	defer flushCancel()
	if err := nc.FlushWithContext(flushCtx); err != nil {
		return fmt.Errorf("announce the instance: %w", err)
	}
	// The server reports a refused subject only as a connection error.
	if err := nc.LastError(); errors.Is(err, nats.ErrPermissionViolation) {
		return err
	}
	return nil
}

// claim returns nil once the instance name is this Node's, and
// ErrDuplicateInstance when another process has it or claims it with an earlier
// incarnation. The answer usually comes at once. Only a connection that does not
// answer, most likely that of a crashed run, takes until it has been silent for
// MemberTimeout. The time in which no claim can be sent does not count.
func (n *Node) claim(nc *nats.Conn, span trace.SpanContext) error {
	answers := make(chan *nats.Msg, 1)
	inbox := nc.NewInbox()
	sub, err := nc.ChanSubscribe(inbox, answers)
	if err != nil {
		return fmt.Errorf("claim the instance name: %w", err)
	}
	defer func() { _ = sub.Unsubscribe() }() // fails only when the connection is closed

	begun := n.clock.Now()
	silentSince := begun
	for attempt := 0; ; attempt++ {
		sendErr := n.sendClaim(nc, inbox, span)
		if sendErr != nil && (nc.IsClosed() || n.clock.Since(begun) >= n.cfg.StartTimeout) {
			return fmt.Errorf("claim the instance name: %w", sendErr)
		}
		retry := n.clock.After(n.claimTimeout)
		for waiting := true; waiting; {
			select {
			case <-n.ctx.Done():
				return n.ctx.Err()
			case m := <-answers:
				if len(m.Data) == 0 && m.Header.Get("Status") == "503" {
					return nil // nobody listens under this name
				}
				if e, err := n.read(m); err == nil && e.kind == kindClaimed {
					return n.duplicateError()
				}
			case m := <-n.inbound:
				if n.losesClaim(nc, m) {
					return n.duplicateError()
				}
			case <-retry:
				waiting = false
			}
		}
		if sendErr != nil {
			silentSince = n.clock.Now() // the client is connecting again
			continue
		}
		if n.clock.Since(silentSince) >= n.cfg.MemberTimeout {
			n.logger.Warn("nobody answered under this instance name, taking over", zap.String("instance", n.cfg.Instance))
			return nil
		}
		if attempt == 0 {
			n.logger.Warn("something listens under this instance name but does not answer, such as the connection of a crashed run or a tool that reads every message: waiting for it to time out",
				zap.String("instance", n.cfg.Instance), zap.Duration("timeout", n.cfg.MemberTimeout))
		}
	}
}

// sendClaim asks every other process of this instance name to answer on reply.
func (n *Node) sendClaim(nc *nats.Conn, reply string, span trace.SpanContext) error {
	e := n.envelope(kindClaim)
	e.span = span
	m, err := e.encode(n.directSubject(n.cfg.Instance))
	if err != nil {
		// Safety net: every name was validated, so encoding cannot fail.
		return err
	}
	m.Reply = reply
	if err := nc.PublishMsg(m); err != nil {
		return err
	}
	n.metrics.BlitzCoordinationMessagesCounter.Add(n.ctx, 1, "sent", string(kindClaim))
	return nil
}

// losesClaim reports whether a message received during the claim shows that the
// name belongs to another live process. Messages from other instances do not
// matter yet: they repeat what does in answer to the join.
func (n *Node) losesClaim(nc *nats.Conn, m *nats.Msg) bool {
	e, err := n.read(m)
	var other *versionError
	switch {
	case errors.As(err, &other):
		return other.instance == n.cfg.Instance
	case err != nil || e.instance != n.cfg.Instance || e.incarnation == n.incarnation || e.kind == kindLeave:
		return false
	case e.kind != kindClaim || m.Reply == n.directSubject(n.cfg.Instance):
		return true // from one that has joined
	case e.incarnation < n.incarnation:
		return true // it started together with this one
	}
	n.refuse(nc, e, m.Reply)
	return false
}

// refuse tells another process that the name it claims in e is taken.
func (n *Node) refuse(nc *nats.Conn, e envelope, reply string) {
	span := n.startRefusal(e)
	err := n.send(nc, n.envelope(kindClaimed), reply)
	if err != nil {
		// Safety net: the connection was lost. The other one asks again.
		n.logger.Debug("coordination message not sent", zap.String("kind", string(kindClaimed)), zap.Error(err))
	}
	EndSpan(span, err)
}

// subscribeAll subscribes to everything else the Node reads, including the
// topics registered before Start, and marks the Node as running. One channel takes
// every subject, which keeps each sender's messages in the order it sent them.
func (n *Node) subscribeAll(nc *nats.Conn) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	if _, err := nc.ChanSubscribe(n.stateSubject(), n.inbound); err != nil {
		return fmt.Errorf("subscribe to %s: %w", n.stateSubject(), err)
	}
	for topic, ts := range n.topics {
		sub, err := nc.ChanSubscribe(n.eventSubject(topic), n.inbound)
		if err != nil {
			return fmt.Errorf("subscribe to topic %s: %w", topic, err)
		}
		ts.nats = sub
	}
	n.nc = nc
	n.running = true
	return nil
}

// Stop leaves the simulation, disconnects, and waits for running handlers. ctx
// bounds the wait. A handler must not call Stop, which would wait for itself.
// Calling Stop again, or before Start, is harmless.
func (n *Node) Stop(ctx context.Context) error {
	// First, so that a Start in progress gives up and releases the lock.
	n.cancel()
	n.lifecycle.Lock()
	defer n.lifecycle.Unlock()

	n.mu.Lock()
	running, superseded, nc := n.running, n.superseded, n.nc
	n.running = false
	n.mu.Unlock()
	if running {
		if err := wait(ctx, n.loopDone); err != nil {
			// The loop waits for no handler, but it can wait for the server: for
			// flushTimeout in stepAside or behind an Offer, which holds publishing,
			// and for a minute, the limit of NATS, to write to a server that has
			// stopped reading.
			nc.Close()
			return fmt.Errorf("stop coordination: %w", err)
		}
		if !superseded && nc.IsConnected() {
			flushCtx, cancel := context.WithTimeout(ctx, flushTimeout)
			spanCtx, span := n.startLeave(flushCtx)
			n.withdrawOffers(flushCtx)
			err := n.announce(spanCtx, nc, kindLeave)
			if err == nil {
				err = nc.FlushWithContext(flushCtx)
			}
			EndSpan(span, err)
			cancel()
			if err != nil {
				n.logger.Warn("could not announce leaving, the others will time this instance out", zap.Error(err))
			}
		}
		nc.Close()
		if err := wait(ctx, n.natsClosed); err != nil {
			// Safety net: only the last callback of the closed connection is left.
			return fmt.Errorf("stop coordination: %w", err)
		}
	}

	handlersDone := make(chan struct{})
	go func() {
		n.handlers.Wait()
		close(handlersDone)
	}()
	if err := wait(ctx, handlersDone); err != nil {
		return fmt.Errorf("stop coordination: an event handler is still running: %w", err)
	}
	return nil
}

// Done returns a channel that is closed when the Node begins to stop, fails to
// start, or finds that another process keeps its instance name. Err tells the
// last case apart. Whoever generates for this instance should then stop, since
// the other process does the same work.
func (n *Node) Done() <-chan struct{} { return n.ctx.Done() }

// Err returns why the Node ended by itself: an ErrDuplicateInstance when it did
// not get, or lost, its instance name to another process. Otherwise it returns
// nil.
func (n *Node) Err() error {
	n.mu.RLock()
	defer n.mu.RUnlock()
	if n.superseded {
		return n.duplicateError()
	}
	return nil
}

func (n *Node) duplicateError() error {
	return fmt.Errorf("%w: %q in simulation %q", ErrDuplicateInstance, n.cfg.Instance, n.cfg.Simulation)
}

// newIncarnation numbers a run by its start time. The random lowest 20 bits,
// about a millisecond, tell runs that start at the same moment apart.
func newIncarnation(now time.Time) uint64 {
	const random = 1 << 20
	return uint64(max(now.UnixNano(), random))&^(random-1) | uint64(rand.N(int64(random)-1)+1) // #nosec G115,G404 -- positive, and no secret
}

// wait waits for done, preferring it when both are ready.
func wait(ctx context.Context, done <-chan struct{}) error {
	select {
	case <-done:
		return nil
	default:
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Snapshot returns the live instances sorted by name, this one included, with
// the states each has shared. The result is the caller's to keep.
func (n *Node) Snapshot() []Member {
	n.mu.RLock()
	defer n.mu.RUnlock()
	members := make([]Member, 0, len(n.peers)+1)
	members = append(members, Member{
		Instance: n.cfg.Instance, Incarnation: n.incarnation, Self: true, Synced: true, States: sortedStates(n.states),
	})
	for name, p := range n.peers {
		members = append(members, Member{
			Instance: name, Incarnation: p.incarnation, Synced: p.synced >= p.announced, States: sortedStates(p.states),
		})
	}
	slices.SortFunc(members, func(a, b Member) int { return strings.Compare(a.Instance, b.Instance) })
	return members
}

func sortedStates(held map[string]heldState) []State {
	states := make([]State, 0, len(held))
	for _, name := range slices.Sorted(maps.Keys(held)) {
		s := held[name]
		states = append(states, State{Name: name, Payload: s.payload.clone(), SpanContext: s.span})
	}
	return states
}

// Watch returns a channel that receives after Snapshot's result has changed.
// Changes that arrive before the receiver looks are merged into one signal, so
// read Snapshot after each one instead of counting them. cancel ends the watch.
// The channel is never closed.
func (n *Node) Watch() (changed <-chan struct{}, cancel func()) {
	ch := make(chan struct{}, 1)
	n.mu.Lock()
	n.watchers[ch] = struct{}{}
	n.mu.Unlock()
	return ch, func() {
		n.mu.Lock()
		delete(n.watchers, ch)
		n.mu.Unlock()
	}
}

// notify signals every watcher. The caller holds mu.
func (n *Node) notify() {
	for ch := range n.watchers {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

// SetState shares a value under name, replacing this instance's earlier one.
// While disconnected it still succeeds, and the others get the value after the
// reconnect.
//
// It has a span, a child of the one in ctx, which travels with the state. See
// Untraced.
func (n *Node) SetState(ctx context.Context, name string, p Payload) (err error) {
	if err := validateName("state name", name); err != nil {
		return err
	}
	if err := validateName("payload type", p.Type); err != nil {
		return err
	}
	ctx, span := n.startPublish(ctx, kindState, "state")
	span.SetAttributes(attrStateName.String(name))
	defer func() { EndSpan(span, err) }()
	n.publishing.Lock()
	defer n.publishing.Unlock()
	nc, err := n.conn()
	if err != nil {
		return err
	}
	setServer(span, nc)
	// Only a holder of publishing changes revision.
	e := n.envelope(kindState)
	e.revision++
	e.name, e.payload, e.span = name, p.clone(), trace.SpanContextFromContext(ctx)
	// An instance that joins later gets the state in a SyncState, which is a little larger.
	later := e
	later.kind = kindSyncState
	m, err := later.encode("")
	if err != nil {
		// Safety net: every name was validated, so encoding cannot fail.
		return err
	}
	if int64(m.Size()) > nc.MaxPayload() {
		return fmt.Errorf("state %s: %w", name, ErrPayloadTooLarge)
	}
	if err := n.send(nc, e, n.stateSubject()); err != nil {
		n.logger.Debug("state not sent, the others will ask for it", zap.String("name", name), zap.Error(err))
		span.AddEvent("blitz.coordination.state.deferred")
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	n.revision = e.revision
	n.states[name] = heldState{revision: e.revision, payload: e.payload, span: e.span}
	n.notify()
	return nil
}

// Publish sends an event to the instances subscribed to topic. This instance
// does not get it. tick is the caller's logical time, which CompareEvents
// orders by; use 0 if there is none.
//
// It has a span, a child of the one in ctx, which travels with the event. So
// everything that follows from an event is one trace, if handlers publish with
// the context they get. Begin that trace with StartOperation. The topic is part
// of the span's name, so it must not hold an ID. See Untraced for frequent
// events.
//
// Delivery is at most once: a nil error means the event was handed to the
// connection, not that anyone received it. State suits data that must arrive.
func (n *Node) Publish(ctx context.Context, topic string, tick uint64, p Payload) (err error) {
	if err := validateName("topic", topic); err != nil {
		return err
	}
	if err := validateName("payload type", p.Type); err != nil {
		return err
	}
	ctx, span := n.startPublish(ctx, kindEvent, "event."+topic)
	defer func() { EndSpan(span, err) }()
	n.publishing.Lock()
	defer n.publishing.Unlock()
	nc, err := n.conn()
	if err != nil {
		return err
	}
	setServer(span, nc)
	e := n.envelope(kindEvent)
	e.name, e.payload, e.tick, e.span = topic, p, tick, trace.SpanContextFromContext(ctx)
	e.sequence = n.sequences[topic] + 1
	describeEvent(span, e)
	err = n.send(nc, e, n.eventSubject(topic))
	switch {
	case errors.Is(err, nats.ErrMaxPayload):
		return fmt.Errorf("event on %s: %w", topic, ErrPayloadTooLarge)
	case errors.Is(err, nats.ErrReconnectBufExceeded):
		return fmt.Errorf("event on %s: %w", topic, ErrNotConnected)
	}
	// Any other failure may have come after the event was sent, so its
	// sequence is used up either way.
	n.sequences[topic] = e.sequence
	if err != nil {
		// Safety net: the connection broke while it was sending.
		return fmt.Errorf("event on %s: %w", topic, err)
	}
	return nil
}

// conn returns the connection to publish on.
func (n *Node) conn() (*nats.Conn, error) {
	n.mu.RLock()
	defer n.mu.RUnlock()
	switch {
	case !n.running:
		return nil, ErrNotRunning
	case n.superseded:
		return nil, ErrDuplicateInstance
	case n.ctx.Err() != nil: // Stop has begun.
		return nil, ErrNotRunning
	}
	return n.nc, nil
}

func (n *Node) memberSubject() string { return subjectRoot + n.cfg.Simulation + ".member" }
func (n *Node) stateSubject() string  { return subjectRoot + n.cfg.Simulation + ".state" }
func (n *Node) directSubject(instance string) string {
	return subjectRoot + n.cfg.Simulation + ".direct." + instance
}
func (n *Node) offerSubject(name string) string {
	return subjectRoot + n.cfg.Simulation + ".offer." + name
}

// holderSubject reaches one instance that offers a document. The instance comes first,
// since only the name can have dots.
func (n *Node) holderSubject(instance, name string) string {
	return subjectRoot + n.cfg.Simulation + ".holder." + instance + "." + name
}
func (n *Node) eventSubject(topic string) string {
	return subjectRoot + n.cfg.Simulation + ".event." + topic
}

// envelope returns a message from this instance at its current revision.
func (n *Node) envelope(k kind) envelope {
	n.mu.RLock()
	defer n.mu.RUnlock()
	return envelope{kind: k, instance: n.cfg.Instance, incarnation: n.incarnation, revision: n.revision}
}

func (n *Node) send(nc *nats.Conn, e envelope, subject string) error {
	m, err := e.encode(subject)
	if err != nil {
		// Safety net: every name was validated, so encoding cannot fail.
		return err
	}
	if err := nc.PublishMsg(m); err != nil {
		return err
	}
	n.metrics.BlitzCoordinationMessagesCounter.Add(n.ctx, 1, "sent", string(e.kind))
	return nil
}

// announce tells every instance that this one joins or leaves.
func (n *Node) announce(ctx context.Context, nc *nats.Conn, k kind) (err error) {
	ctx, span := n.startPublish(ctx, k, "member")
	defer func() { EndSpan(span, err) }()
	setServer(span, nc)
	e := n.envelope(k)
	e.span = trace.SpanContextFromContext(ctx)
	return n.send(nc, e, n.memberSubject())
}

// tell sends a protocol message from the run loop, without a trace context. A
// failure is not an error: heartbeats repeat, and so does whatever they lead to.
func (n *Node) tell(k kind, subject string) {
	nc, err := n.conn()
	if err != nil {
		return
	}
	if err := n.send(nc, n.envelope(k), subject); err != nil {
		n.logger.Debug("coordination message not sent", zap.String("kind", string(k)), zap.Error(err))
	}
}

// run handles received messages and the passage of time until Stop.
func (n *Node) run(ticker clockwork.Ticker) {
	defer close(n.loopDone)
	defer ticker.Stop()
	for {
		select {
		case <-n.ctx.Done():
			return
		case m := <-n.inbound:
			n.receive(m)
		case <-n.reconnected:
			// A join has every peer answer, so nobody waits for a heartbeat.
			n.tell(kindJoin, n.memberSubject())
		case <-ticker.Chan():
			// After a stall, heartbeats that already arrived count.
			for range len(n.inbound) {
				n.receive(<-n.inbound)
			}
			n.tell(kindHeartbeat, n.memberSubject())
			n.expire()
		}
	}
}

// read decodes a message, and reports one it cannot use.
func (n *Node) read(m *nats.Msg) (envelope, error) {
	e, err := decode(m)
	var other *versionError
	switch {
	case errors.As(err, &other):
		n.metrics.BlitzCoordinationMessagesRejectedCounter.Add(n.ctx, 1, "protocol_version")
		n.warn.Warn("ignoring an instance that speaks another protocol version, run the same Blitz version everywhere",
			zap.String("instance", other.instance), zap.Uint32("version", other.version), zap.Uint32("want", protocolVersion))
	case err != nil:
		n.metrics.BlitzCoordinationMessagesRejectedCounter.Add(n.ctx, 1, "malformed")
		n.warn.Warn("ignoring an unreadable coordination message", zap.String("subject", m.Subject), zap.Error(err))
	}
	return e, err
}

func (n *Node) receive(m *nats.Msg) {
	e, err := n.read(m)
	if err != nil {
		return
	}
	if e.instance == n.cfg.Instance {
		n.receiveOwnName(m, e)
		return
	}
	n.metrics.BlitzCoordinationMessagesCounter.Add(n.ctx, 1, "received", string(e.kind))
	began := time.Now()
	changed := false
	switch e.kind {
	case kindJoin:
		changed = n.memberSeen(e)
	case kindHeartbeat:
		n.memberSeen(e)
	case kindLeave:
		changed = n.memberLeft(e)
	case kindState, kindSyncState:
		changed = n.applyState(e)
	case kindSyncRequest:
		n.sendStates(e.instance)
	case kindSyncEnd:
		n.finishSync(e)
	case kindEvent:
		if n.touch(e) {
			n.dispatch(e)
		}
	}
	// A repeated message that changed nothing is not worth a span.
	if changed {
		_, span := n.startProcess(context.Background(), e, trace.WithTimestamp(began))
		span.End()
	}
}

// receiveOwnName handles a message sent under this instance's name by another
// process. Normally that is one trying to start, and its claim is refused. Two
// that both run met only now, after a network split. The one with the lower
// incarnation, which started first, stays.
func (n *Node) receiveOwnName(m *nats.Msg, e envelope) {
	direct := n.directSubject(n.cfg.Instance)
	switch {
	case e.incarnation == n.incarnation || e.kind == kindLeave:
	case e.kind == kindClaim:
		if nc, err := n.conn(); err == nil {
			n.refuse(nc, e, m.Reply)
		}
	case e.incarnation > n.incarnation:
		if e.kind != kindClaimed {
			n.tell(kindClaimed, direct)
		}
	case e.kind == kindClaimed:
		n.stepAside()
	default:
		// Perhaps left over from a dead run. Only a live one answers.
		nc, err := n.conn()
		if err == nil {
			err = n.sendClaim(nc, direct, trace.SpanContext{})
		}
		if err != nil {
			// Safety net: the connection was lost. The next message leads here again.
			n.logger.Debug("coordination message not sent", zap.String("kind", string(kindClaim)), zap.Error(err))
		}
	}
}

// stepAside ends the Node because another process keeps its name.
func (n *Node) stepAside() {
	n.mu.Lock()
	again := n.superseded
	n.mu.Unlock()
	if again {
		return // a second Claimed had arrived already
	}
	n.logger.Error("an earlier process uses the same instance name, this one no longer takes part in the simulation",
		zap.String("instance", n.cfg.Instance))
	n.mu.RLock()
	nc := n.nc
	n.mu.RUnlock()
	spanCtx, span := n.startLeave(context.Background())
	defer func() { EndSpan(span, n.duplicateError()) }()
	// The others then listen to the earlier one again.
	if err := n.announce(spanCtx, nc, kindLeave); err != nil {
		// Safety net: the connection was lost, and the others time this run out.
		n.logger.Debug("coordination message not sent", zap.String("kind", string(kindLeave)), zap.Error(err))
	}
	n.mu.Lock()
	n.superseded = true
	n.mu.Unlock()
	n.cancel()
	ctx, cancel := context.WithTimeout(context.Background(), flushTimeout)
	defer cancel()
	if err := nc.FlushWithContext(ctx); err != nil {
		// Safety net: the connection was lost, and the others time this run out.
		n.logger.Debug("could not announce leaving", zap.Error(err))
	}
	nc.Close()
}

// memberSeen records a live instance and asks for the states it has that this
// one does not. It reports whether the instance is new.
func (n *Node) memberSeen(e envelope) bool {
	n.mu.Lock()
	p := n.peers[e.instance]
	if p != nil && e.incarnation < p.incarnation {
		n.mu.Unlock()
		return false
	}
	joined := p == nil || e.incarnation > p.incarnation
	if joined {
		p = &peer{incarnation: e.incarnation, states: map[string]heldState{}}
		n.peers[e.instance] = p
	}
	p.lastSeen = n.clock.Now()
	advanced := e.revision > p.announced
	p.announced = max(p.announced, e.revision)
	behind := p.synced < p.announced
	p.syncing = behind
	if joined || advanced {
		n.notify()
	}
	n.mu.Unlock()

	if joined {
		n.logger.Info("instance joined", zap.String("instance", e.instance))
		n.recordMembers()
	}
	if e.kind == kindJoin {
		n.tell(kindHeartbeat, n.directSubject(e.instance))
	}
	if behind {
		n.tell(kindSyncRequest, n.directSubject(e.instance))
	}
	return joined
}

// memberLeft reports whether the instance was a member.
func (n *Node) memberLeft(e envelope) bool {
	n.mu.Lock()
	p := n.peers[e.instance]
	known := p != nil && p.incarnation == e.incarnation
	if known {
		delete(n.peers, e.instance)
		n.notify()
	}
	n.mu.Unlock()
	if known {
		n.logger.Info("instance left", zap.String("instance", e.instance))
		n.recordMembers()
	}
	return known
}

// expire drops the instances that have been silent for MemberTimeout.
func (n *Node) expire() {
	now := n.clock.Now()
	var expired []string
	n.mu.Lock()
	for name, p := range n.peers {
		if now.Sub(p.lastSeen) >= n.cfg.MemberTimeout {
			delete(n.peers, name)
			expired = append(expired, name)
		}
	}
	if len(expired) > 0 {
		n.notify()
	}
	n.mu.Unlock()
	if len(expired) > 0 {
		slices.Sort(expired)
		n.logger.Warn("instances timed out", zap.Strings("instances", expired))
		n.recordMembers()
	}
}

// touch counts any message as a sign of life. It reports false for a message
// from a run that a newer one has replaced.
func (n *Node) touch(e envelope) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	p := n.peers[e.instance]
	if p == nil {
		return true
	}
	if p.incarnation == e.incarnation {
		p.lastSeen = n.clock.Now()
	}
	return e.incarnation >= p.incarnation
}

// applyState reports whether the state is news.
func (n *Node) applyState(e envelope) bool {
	n.mu.Lock()
	p := n.peers[e.instance]
	if p == nil || p.incarnation != e.incarnation {
		// Its next heartbeat introduces it and leads to a sync.
		n.mu.Unlock()
		return false
	}
	p.lastSeen = n.clock.Now()
	p.announced = max(p.announced, e.revision)
	changed := e.revision > p.states[e.name].revision
	if changed {
		p.states[e.name] = heldState{revision: e.revision, payload: e.payload, span: e.span}
		n.notify()
	}
	request := false
	if e.kind == kindState && e.revision > p.synced {
		if e.revision == p.synced+1 {
			p.synced = e.revision
		} else if !p.syncing {
			p.syncing, request = true, true
		}
	}
	n.mu.Unlock()
	if request {
		n.tell(kindSyncRequest, n.directSubject(e.instance))
	}
	return changed
}

// finishSync marks a member as complete up to the revision its sync covered. When
// NATS dropped a state of it, the next heartbeat leads to another sync.
func (n *Node) finishSync(e envelope) {
	n.mu.Lock()
	defer n.mu.Unlock()
	p := n.peers[e.instance]
	if p == nil || p.incarnation != e.incarnation {
		return
	}
	p.lastSeen = n.clock.Now()
	p.syncing = false
	p.announced = max(p.announced, e.revision)
	if e.revision > p.synced && revisionSum(p.states) == e.revisionSum {
		p.synced = e.revision
		n.notify()
	}
}

// revisionSum tells whether two instances hold the same states of one of them. The
// one that lags behind has a lower revision of a state, or none.
func revisionSum(states map[string]heldState) uint64 {
	var sum uint64
	for _, s := range states {
		sum += s.revision
	}
	return sum
}

// sendStates answers a sync request. Holding publishing for all of it keeps a
// concurrent SetState from falling between the states and the end marker.
func (n *Node) sendStates(to string) {
	n.publishing.Lock()
	defer n.publishing.Unlock()
	nc, err := n.conn()
	if err != nil {
		return
	}
	n.mu.RLock()
	states := maps.Clone(n.states)
	n.mu.RUnlock()

	subject := n.directSubject(to)
	complete := true
	for _, name := range slices.Sorted(maps.Keys(states)) {
		s := states[name]
		e := n.envelope(kindSyncState)
		e.name, e.revision, e.payload, e.span = name, s.revision, s.payload, s.span
		if err := n.send(nc, e, subject); err != nil {
			// The server may have a lower limit than when the state was set. The other
			// states can still arrive.
			n.warn.Warn("could not send a state", zap.String("name", name), zap.Error(err))
			complete = false
		}
	}
	if !complete {
		// Without the end marker the other side asks again.
		return
	}
	end := n.envelope(kindSyncEnd)
	end.revisionSum = revisionSum(states)
	if err := n.send(nc, end, subject); err != nil {
		// Safety net: the connection broke while it was sending.
		n.logger.Debug("coordination message not sent", zap.String("kind", string(end.kind)), zap.Error(err))
	}
}

func (n *Node) recordMembers() {
	n.mu.RLock()
	count := len(n.peers) + 1
	n.mu.RUnlock()
	n.metrics.BlitzCoordinationMembersGauge.Record(n.ctx, int64(count))
}

func clampInt64(v uint64) int64 {
	return int64(min(v, math.MaxInt64)) // #nosec G115 -- clamped
}
