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
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/observiq/blitz/coordination"
	"github.com/observiq/blitz/internal/datagen"
	"github.com/observiq/blitz/internal/envwire"
	environmentv1 "github.com/observiq/blitz/proto/blitz/environment/v1"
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
var errUnusable = errors.New("cannot use the simulation's environment")

// Share returns the environment of the simulation that load's node belongs to, and
// offers it to the others until the node stops. The span in ctx becomes the trace
// context of a snapshot this call builds.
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
	if err := node.Offer(trace.ContextWithSpanContext(ctx, doc.SpanContext), name, doc.Payload); err != nil {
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
	deadline := opts.Clock.Now().Add(opts.Timeout)
	for attempt := 0; ; attempt++ {
		doc, err := node.Fetch(ctx, name)
		if err == nil && opts.Instance == opts.Provider {
			opts.Logger.Info("the simulation already has an environment and this instance takes it, its environment settings count only when it builds a new one")
		}
		if errors.Is(err, coordination.ErrNotOffered) && opts.Instance == opts.Provider {
			doc, err = buildSnapshot(ctx, opts)
			if err != nil {
				return coordination.State{}, nil, err
			}
			opts.Logger.Info("built the simulated environment for every instance")
		}
		if err == nil {
			env, err := decode(doc.Payload)
			return doc, env, err
		}
		if ctx.Err() != nil || errors.Is(err, coordination.ErrNotRunning) || errors.Is(err, coordination.ErrDuplicateInstance) {
			return coordination.State{}, nil, fmt.Errorf("get the simulated environment: %w", err)
		}
		if !opts.Clock.Now().Before(deadline) {
			return coordination.State{}, nil, fmt.Errorf("no simulated environment after %s, is instance %q running: %w", opts.Timeout, opts.Provider, err)
		}
		if attempt == 0 {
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

// buildSnapshot makes a new snapshot.
func buildSnapshot(ctx context.Context, opts Options) (coordination.State, error) {
	env, err := opts.Build()
	if err != nil {
		return coordination.State{}, err
	}
	pb, err := envwire.ToProto(env)
	if err != nil {
		return coordination.State{}, err
	}
	span := trace.SpanContextFromContext(ctx)
	if span.IsValid() {
		header := propagation.MapCarrier{}
		propagation.TraceContext{}.Inject(ctx, header)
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
		SpanContext: span,
	}, nil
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
		return nil, fmt.Errorf("%w: %w", errUnusable, err)
	}
	return env, nil
}

// reportOthers logs, once per run of an instance, that it uses another
// environment. That takes a provider that started while it could not reach the
// others, for example in a split NATS cluster. Only a restart of all instances of one side
// fixes it: generators already describe these hosts, and an instance that starts takes
// the environment of any other.
func reportOthers(load *Load, digest []byte, logger *zap.Logger) {
	node := load.Node()
	changed, stopWatching := node.Watch()
	defer stopWatching()
	reported := map[string]uint64{} // incarnation by instance
	for {
		for _, m := range node.Snapshot() {
			for _, s := range m.States {
				if s.Name != name || bytes.Equal(s.Payload.Data, digest) || reported[m.Instance] == m.Incarnation {
					continue
				}
				reported[m.Instance] = m.Incarnation
				logger.Error("an instance uses another simulated environment, stop every instance that uses one of the two, then start them again", zap.String("instance", m.Instance))
			}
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
