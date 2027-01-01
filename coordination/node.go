package coordination

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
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

	// defaultClaimTimeout is how long Start waits for a running instance of
	// the same name to answer.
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
	incarnation  uint64
	claimTimeout time.Duration
	fetchTimeout time.Duration // for each chunk

	// ctx ends when Stop is called or Start fails.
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
	ctx, cancel := context.WithCancel(context.Background())
	return &Node{
		cfg:    cfg,
		logger: logger,
		warn: logger.WithOptions(zap.WrapCore(func(core zapcore.Core) zapcore.Core {
			return zapcore.NewSamplerWithOptions(core, warnWindow, 1, 0)
		})),
		clock:        clock,
		metrics:      metrics,
		incarnation:  uint64(max(clock.Now().UnixNano(), 1)), // #nosec G115 -- positive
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
// NATS server, and returns ErrDuplicateInstance if the instance name is taken.
// It does not wait to learn of the other instances.
//
// ctx bounds Start only. The Node runs until Stop, and can be started once.
func (n *Node) Start(ctx context.Context) error {
	n.lifecycle.Lock()
	defer n.lifecycle.Unlock()
	if n.started || n.ctx.Err() != nil {
		return errors.New("coordination node was already started or stopped")
	}
	n.started = true
	release := context.AfterFunc(ctx, n.cancel)
	defer release()

	nc, err := n.connect()
	if err == nil {
		err = n.join(nc)
		if err == nil && !release() {
			// ctx ended after the last step that would have noticed.
			err = ctx.Err()
		}
		if err != nil {
			n.mu.Lock()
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
		if n.ctx.Err() != nil || isAuthError(err) || !n.clock.Now().Before(deadline) {
			return nil, fmt.Errorf("connect to NATS: %w", err)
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

// join claims the instance name, subscribes, and announces the instance.
func (n *Node) join(nc *nats.Conn) error {
	ctx, cancel := context.WithTimeout(n.ctx, n.claimTimeout)
	defer cancel()
	claim, err := n.envelope(kindClaim).encode(n.directSubject(n.cfg.Instance))
	if err == nil {
		_, err = nc.RequestMsgWithContext(ctx, claim)
	}
	switch {
	case err == nil:
		return fmt.Errorf("%w: %q in simulation %q", ErrDuplicateInstance, n.cfg.Instance, n.cfg.Simulation)
	case errors.Is(err, nats.ErrNoResponders):
		// The usual case: nobody listens under this name.
	case errors.Is(err, context.DeadlineExceeded):
		// Most likely a crashed run whose connection the server still holds.
		n.logger.Warn("an earlier connection for this instance name did not answer, taking over",
			zap.String("instance", n.cfg.Instance))
	default:
		// Safety net, as are the errors below: the connection was up a moment ago.
		return fmt.Errorf("claim the instance name: %w", err)
	}

	if err := n.subscribeAll(nc); err != nil {
		return err
	}
	if err := n.send(nc, n.envelope(kindJoin), n.memberSubject()); err != nil {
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

// subscribeAll subscribes to everything the Node reads, including the topics
// registered before Start, and marks the Node as running. One channel takes
// every subject, which keeps each sender's messages in the order it sent them.
func (n *Node) subscribeAll(nc *nats.Conn) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, subject := range []string{n.memberSubject(), n.stateSubject(), n.directSubject(n.cfg.Instance)} {
		if _, err := nc.ChanSubscribe(subject, n.inbound); err != nil {
			return fmt.Errorf("subscribe to %s: %w", subject, err)
		}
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
			// flushTimeout behind an Offer, which holds publishing, and for a minute,
			// the limit of NATS, to write to a server that has stopped reading.
			nc.Close()
			return fmt.Errorf("stop coordination: %w", err)
		}
		if !superseded && nc.IsConnected() {
			flushCtx, cancel := context.WithTimeout(ctx, flushTimeout)
			n.withdrawOffers(flushCtx)
			err := n.send(nc, n.envelope(kindLeave), n.memberSubject())
			if err == nil {
				err = nc.FlushWithContext(flushCtx)
			}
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

// Done returns a channel that is closed when the Node begins to stop, or fails
// to start.
func (n *Node) Done() <-chan struct{} { return n.ctx.Done() }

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
// reconnect. The span in ctx, if any, travels with it.
func (n *Node) SetState(ctx context.Context, name string, p Payload) error {
	if err := validateName("state name", name); err != nil {
		return err
	}
	if err := validateName("payload type", p.Type); err != nil {
		return err
	}
	n.publishing.Lock()
	defer n.publishing.Unlock()
	nc, err := n.conn()
	if err != nil {
		return err
	}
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
// orders by; use 0 if there is none. The span in ctx, if any, travels with it.
//
// Delivery is at most once: a nil error means the event was handed to the
// connection, not that anyone received it. State suits data that must arrive.
func (n *Node) Publish(ctx context.Context, topic string, tick uint64, p Payload) error {
	if err := validateName("topic", topic); err != nil {
		return err
	}
	if err := validateName("payload type", p.Type); err != nil {
		return err
	}
	n.publishing.Lock()
	defer n.publishing.Unlock()
	nc, err := n.conn()
	if err != nil {
		return err
	}
	e := n.envelope(kindEvent)
	e.name, e.payload, e.tick, e.span = topic, p, tick, trace.SpanContextFromContext(ctx)
	e.sequence = n.sequences[topic] + 1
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

// tell sends a protocol message from the run loop. A failure is not an error:
// heartbeats repeat, and so does whatever they lead to.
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
	switch e.kind {
	case kindJoin, kindHeartbeat:
		n.memberSeen(e)
	case kindLeave:
		n.memberLeft(e)
	case kindState, kindSyncState:
		n.applyState(e)
	case kindSyncRequest:
		n.sendStates(e.instance)
	case kindSyncEnd:
		n.finishSync(e)
	case kindEvent:
		if n.touch(e) {
			n.dispatch(e)
		}
	}
}

// receiveOwnName handles a message sent under this instance's name: usually
// its own echo, otherwise another process using the same name.
func (n *Node) receiveOwnName(m *nats.Msg, e envelope) {
	switch {
	case e.incarnation == n.incarnation:
		return
	case e.kind == kindClaim:
		n.tell(kindClaimed, m.Reply)
		return
	case e.incarnation < n.incarnation:
		// Left over from an earlier run. If it is alive, it gives way.
		return
	}
	// The claim normally prevents this. It takes two starts at the same moment,
	// or a claim this instance could not answer in time. The newest one wins on
	// every instance, so step aside.
	n.mu.Lock()
	first := !n.superseded
	n.superseded = true
	for _, o := range n.offers {
		// Fails only when the connection is already closed.
		for _, sub := range o.subs {
			_ = sub.Unsubscribe()
		}
	}
	n.mu.Unlock()
	if first {
		n.logger.Error("a newer process uses the same instance name, this one no longer takes part in the simulation",
			zap.String("instance", n.cfg.Instance))
	}
}

// memberSeen records a live instance and asks for the states it has that this
// one does not.
func (n *Node) memberSeen(e envelope) {
	n.mu.Lock()
	p := n.peers[e.instance]
	if p != nil && e.incarnation < p.incarnation {
		n.mu.Unlock()
		return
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
}

func (n *Node) memberLeft(e envelope) {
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

func (n *Node) applyState(e envelope) {
	n.mu.Lock()
	p := n.peers[e.instance]
	if p == nil || p.incarnation != e.incarnation {
		// Its next heartbeat introduces it and leads to a sync.
		n.mu.Unlock()
		return
	}
	p.lastSeen = n.clock.Now()
	p.announced = max(p.announced, e.revision)
	if e.revision > p.states[e.name].revision {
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
