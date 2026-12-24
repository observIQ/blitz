// Package envshare gives every instance of a coordinated simulation the same
// simulated environment.
//
// Instances cannot each generate it, not even from the same seeds: parts of it,
// such as certificate dates, depend on when it is generated. So one configured
// instance, the provider, generates it, and all of them (the provider too) use
// the environment decoded from the same bytes.
//
// Every instance that has the snapshot also offers it, so it outlives its
// provider, and a restarted provider takes the running one back.
package envshare

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/observiq/blitz/coordination"
	"github.com/observiq/blitz/internal/datagen"
	"github.com/observiq/blitz/internal/envwire"
	environmentv1 "github.com/observiq/blitz/proto/blitz/environment/v1"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
	"go.uber.org/zap"
)

const (
	// name is both the document that holds the snapshot and the state that
	// tells the others which snapshot an instance uses.
	name        = "environment"
	payloadType = "blitz.environment.v1.Environment"

	digestType    = "blitz.environment.digest"
	digestVersion = 1

	// retryWait is the pause between attempts to get the snapshot.
	retryWait = 250 * time.Millisecond

	attrFound    = attribute.Key("blitz.environment.found")
	attrSize     = attribute.Key("blitz.environment.size")
	attrAttempts = attribute.Key("blitz.environment.fetch.attempts")
)

// Options configures Share. Clock and Logger are optional.
type Options struct {
	// Instance is this instance's name, and Provider that of the instance that
	// builds the environment.
	Instance string
	Provider string
	// Timeout is how long to wait for the provider.
	Timeout time.Duration
	// Build generates the environment. Only the provider calls it, and only
	// when no instance has one.
	Build  func() (*datagen.Environment, error)
	Clock  clockwork.Clock
	Logger *zap.Logger
}

// errUnusable marks an environment that no retry will make readable.
var errUnusable = coordination.WithErrorType(errors.New("cannot use the simulation's environment"), "unusable_environment")

// Share returns the environment of the simulation that load's node belongs to, and
// offers it to the others until the node stops. Each step has a span of the node, below
// the one in ctx.
func Share(ctx context.Context, load *Load, opts Options) (*datagen.Environment, error) {
	node := load.Node()
	if opts.Clock == nil {
		opts.Clock = clockwork.NewRealClock()
	}
	if opts.Logger == nil {
		opts.Logger = zap.NewNop()
	}
	if opts.Instance == opts.Provider {
		// Of two loads at once, the second takes what the first has built.
		load.loads.building.Lock()
		defer load.loads.building.Unlock()
	}
	doc, env, err := obtain(ctx, node, opts)
	if err != nil {
		return nil, err
	}

	// Pass the bytes on as they came, with the trace context they came with. A
	// newer Blitz may have put fields in them that this one does not know.
	//
	// Safety net for the errors below: the Node can stop, or another process
	// can take its name, after obtain returned.
	offerCtx, span := node.StartSpan(ctx, "blitz.environment.offer")
	err = node.Offer(trace.ContextWithSpanContext(offerCtx, doc.SpanContext), name, doc.Payload)
	coordination.EndSpan(span, err)
	if err != nil {
		return nil, fmt.Errorf("share the simulated environment: %w", err)
	}
	digest := sha256.Sum256(doc.Payload.Data)
	if err := node.SetState(ctx, name, coordination.Payload{Type: digestType, Version: digestVersion, Data: digest[:]}); err != nil {
		return nil, fmt.Errorf("share the simulated environment: %w", err)
	}
	load.Go(func() { reportOthers(load, digest[:], opts.Logger) })
	return env, nil
}

// obtain fetches the snapshot, or builds it when this is the provider and no
// instance has one.
func obtain(ctx context.Context, node *coordination.Node, opts Options) (coordination.State, *datagen.Environment, error) {
	doc, found, err := fetch(ctx, node, opts)
	if err == nil && !found {
		doc, err = buildSnapshot(ctx, node, opts)
		if err == nil {
			opts.Logger.Info("built the simulated environment for every instance")
		}
	}
	if err != nil {
		return coordination.State{}, nil, err
	}
	env, err := traceDecode(ctx, node, doc)
	return doc, env, err
}

// fetch waits for an instance that has the snapshot. found is false when none
// has it and this is the provider, which then has to build it.
func fetch(ctx context.Context, node *coordination.Node, opts Options) (doc coordination.State, found bool, err error) {
	attempts := 1
	ctx, span := node.StartSpan(ctx, "blitz.environment.fetch", trace.WithSpanKind(trace.SpanKindClient))
	defer func() {
		span.SetAttributes(attrFound.Bool(found), attrAttempts.Int(attempts))
		if found {
			span.SetAttributes(attrSize.Int(len(doc.Payload.Data)))
		}
		coordination.EndSpan(span, err)
	}()
	deadline := opts.Clock.Now().Add(opts.Timeout)
	for ; ; attempts++ {
		doc, err := node.Fetch(ctx, name)
		if err == nil {
			return doc, true, nil
		}
		if errors.Is(err, coordination.ErrNotOffered) && opts.Instance == opts.Provider {
			return coordination.State{}, false, nil
		}
		if ctx.Err() != nil || errors.Is(err, coordination.ErrNotRunning) || errors.Is(err, coordination.ErrDuplicateInstance) {
			return coordination.State{}, false, fmt.Errorf("get the simulated environment: %w", err)
		}
		if !opts.Clock.Now().Before(deadline) {
			return coordination.State{}, false, fmt.Errorf("no simulated environment after %s, is instance %q running: %w", opts.Timeout, opts.Provider, err)
		}
		if attempts == 1 {
			opts.Logger.Info("waiting for the simulated environment",
				zap.String("provider", opts.Provider), zap.Duration("timeout", opts.Timeout), zap.Error(err))
		}
		select {
		case <-ctx.Done():
		case <-node.Done():
		case <-opts.Clock.After(retryWait):
		}
	}
}

// buildSnapshot makes a new snapshot. Its span is the snapshot's trace context.
func buildSnapshot(ctx context.Context, node *coordination.Node, opts Options) (doc coordination.State, err error) {
	ctx, span := node.StartSpan(ctx, "blitz.environment.build")
	defer func() { coordination.EndSpan(span, err) }()
	env, err := opts.Build()
	if err != nil {
		return coordination.State{}, err
	}
	pb, err := envwire.ToProto(env)
	if err != nil {
		return coordination.State{}, err
	}
	origin := trace.SpanContextFromContext(ctx)
	if origin.IsValid() {
		header := propagation.MapCarrier{}
		propagation.TraceContext{}.Inject(ctx, header)
		if len(header["tracestate"]) > coordination.MaxTraceStateLength {
			// The message header leaves it out too, and the two must agree.
			delete(header, "tracestate")
		}
		pb.TraceContext = &environmentv1.TraceContext{Traceparent: header["traceparent"], Tracestate: header["tracestate"]}
	}
	data, err := envwire.Marshal(pb)
	if err != nil {
		// Safety net: ToProto returned a valid message.
		return coordination.State{}, err
	}
	return coordination.State{
		Name:        name,
		Payload:     coordination.Payload{Type: payloadType, Version: envwire.SchemaVersion, Data: data},
		SpanContext: origin,
	}, nil
}

// traceDecode decodes the snapshot in a span that links the one it was built
// in. That can be long over and in another trace, so it is not the parent.
func traceDecode(ctx context.Context, node *coordination.Node, doc coordination.State) (*datagen.Environment, error) {
	var opts []trace.SpanStartOption
	if doc.SpanContext.IsValid() {
		opts = append(opts, trace.WithLinks(trace.Link{SpanContext: doc.SpanContext}))
	}
	_, span := node.StartSpan(ctx, "blitz.environment.decode", opts...)
	env, err := decode(doc.Payload)
	coordination.EndSpan(span, err)
	return env, err
}

func decode(p coordination.Payload) (*datagen.Environment, error) {
	if p.Type != payloadType {
		return nil, fmt.Errorf("%w: its type is %q, want %q", errUnusable, p.Type, payloadType)
	}
	pb, err := envwire.Unmarshal(p.Data)
	if err != nil {
		return nil, fmt.Errorf("%w, run the same Blitz version everywhere: %w", errUnusable, err)
	}
	env, err := envwire.FromProto(pb)
	if err != nil {
		// The sender checked it too, so it has other rules.
		return nil, fmt.Errorf("%w, run the same Blitz version everywhere: %w", errUnusable, err)
	}
	return env, nil
}

// reportOthers logs, once per run of an instance, that it uses another
// environment. That takes a provider that started while it could not reach the
// others, for example in a split NATS cluster. A restart of either side fixes
// it, and nothing else can: generators already describe these hosts.
func reportOthers(load *Load, digest []byte, logger *zap.Logger) {
	node := load.Node()
	changed, stopWatching := node.Watch()
	defer stopWatching()
	reported := map[string]uint64{} // incarnation by instance
	for {
		for _, m := range node.Snapshot() {
			other, uses := digestOf(m)
			if !uses || bytes.Equal(other, digest) || reported[m.Instance] == m.Incarnation {
				continue
			}
			reported[m.Instance] = m.Incarnation
			logger.Error("an instance uses another simulated environment, restart it to join this one", zap.String("instance", m.Instance))
		}
		select {
		case <-node.Done():
			return
		case <-load.Done():
			return
		case <-changed:
		}
	}
}

// Sharing returns the other instances in members that use the same environment as
// this one. An instance that still waits for it is not one of them, and neither is
// one that reportOthers complains about.
func Sharing(members []coordination.Member) []coordination.Member {
	var own []byte
	known := false
	for _, m := range members {
		if m.Self {
			own, known = digestOf(m)
		}
	}
	return slices.DeleteFunc(slices.Clone(members), func(m coordination.Member) bool {
		digest, uses := digestOf(m)
		return m.Self || !known || !uses || !bytes.Equal(digest, own)
	})
}

// digestOf returns the digest of the environment that an instance uses, if it uses one. A
// digest that is empty is none of this Blitz, so it is another environment.
func digestOf(m coordination.Member) (digest []byte, uses bool) {
	for _, s := range m.States {
		if s.Name == name {
			return s.Payload.Data, true
		}
	}
	return nil, false
}
