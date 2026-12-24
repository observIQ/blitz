package dispatch

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/observiq/blitz/coordination"
	"github.com/observiq/blitz/internal/datagen"
	"github.com/observiq/blitz/internal/envshare"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
	"go.uber.org/zap"
)

const (
	attrFailureID        = attribute.Key("blitz.failure.id")
	attrFailureKind      = attribute.Key("blitz.failure.kind")
	attrFailureInstances = attribute.Key("blitz.failure.instances")
	attrChangeKind       = attribute.Key("blitz.change.kind")
	attrChangeMachine    = attribute.Key("blitz.change.machine")
	attrChangeInstance   = attribute.Key("blitz.change.instance")
)

// reaching returns the failures and change events of other instances that reach
// the partition of env's own.
func reaching(env *datagen.Environment) ([]datagen.FailureReach, []datagen.ChangeReach, error) {
	consequences, err := datagen.Consequences(env)
	if err != nil {
		return nil, nil, err
	}
	failures, err := datagen.FailuresReaching(env, env.Instance(), consequences)
	if err != nil {
		return nil, nil, err // safety net: SpeakFor has checked the partitions
	}
	changes, err := datagen.ChangesReaching(env, env.Instance())
	return failures, changes, err
}

// logReach writes to the log what other instances' failures and change events do in
// the partition of this one. People parse these lines, so the messages and fields
// stay as docs/coordination.md has them.
func logReach(logger *zap.Logger, env *datagen.Environment) error {
	if env.Instance() == "" || len(env.Failures)+len(env.ChangeEvents) == 0 {
		return nil
	}
	failures, changes, err := reaching(env)
	if err != nil {
		return err
	}
	logger.Info("failures and changes from other instances", zap.String("instance", env.Instance()),
		zap.Int("failures", len(failures)), zap.Int("changes", len(changes)))
	for _, f := range failures {
		logger.Info("failure from another instance", zap.String("id", f.ID), zap.String("kind", string(f.Kind)), zap.Strings("from", f.Instances),
			zap.Time("start", f.From), zap.Time("end", f.Until), zap.Int("affected", len(f.On)), zap.Array("described", endpoints(f.Described)))
	}
	for _, c := range changes {
		logger.Info("change from another instance", zap.Time("time", c.Time), zap.String("kind", string(c.Kind)), zap.String("from", c.Instance),
			zap.Object("target", endpoint(c.Target)), zap.Int("peers", len(c.Peers)), zap.Int("clients", len(c.Clients)),
			zap.Array("described", endpoints(c.Described)))
	}
	return nil
}

// moment is when a failure or change begins for this instance, and when it is over.
type moment struct {
	from, until time.Time // until is zero for one that lasts for good
	span        string
	attributes  []attribute.KeyValue
}

// goesOn reports whether it is not over at t.
func (m moment) goesOn(t time.Time) bool { return m.until.IsZero() || m.until.After(t) }

// timelineOf returns the failures and changes that begin in the partition of env's
// own instance or reach it, in order of time.
func timelineOf(env *datagen.Environment) ([]moment, error) {
	partitions, err := datagen.NewPartitionMap(env)
	if err != nil {
		return nil, err // safety net, as in reaching
	}
	var out []moment
	failure := func(name string, f *datagen.Failure, instances []string, from, until time.Time) {
		out = append(out, moment{from, until, name, []attribute.KeyValue{
			attrFailureID.String(f.ID), attrFailureKind.String(string(f.Kind)), attrFailureInstances.StringSlice(instances)}})
	}
	change := func(name string, c *datagen.ChangeEvent, instance string) {
		until := c.End().Add(c.Lasts)
		if c.Lasts == 0 && (c.Rate > 0 || c.ErrorShare > 0 || c.Latency > 0) {
			until = time.Time{}
		}
		out = append(out, moment{c.Time, until, name, []attribute.KeyValue{
			attrChangeKind.String(string(c.Kind)), attrChangeMachine.String(c.Target.MachineID), attrChangeInstance.String(instance)}})
	}
	for _, f := range env.Failures {
		if instances := partitions.Owners(f.Targets); slices.Contains(instances, env.Instance()) {
			failure("blitz.failure.inject", f, instances, f.Time, f.End())
		}
	}
	for _, c := range env.ChangeEvents {
		if partitions.Owner(c.Target.MachineID) == env.Instance() {
			change("blitz.change.inject", c, env.Instance())
		}
	}
	failures, changes, err := reaching(env)
	if err != nil {
		return nil, err
	}
	for _, f := range failures {
		failure("blitz.failure.reach", f.Failure, f.Instances, f.From, f.Until)
	}
	for _, c := range changes {
		change("blitz.change.reach", c.ChangeEvent, c.Instance)
	}
	slices.SortStableFunc(out, func(a, b moment) int { return cmp.Compare(a.from.UnixNano(), b.from.UnixNano()) })
	return out, nil
}

// traceTimeline records a span when a failure or change begins in this instance's
// partition or reaches it, from when load takes over until the node stops or a later
// load takes over. An instance that joins in the middle of one records it at once, and
// so does a later load. Each span is a trace of its own that links the span in ctx.
// The others derive the same timeline without a message, so there is no trace to
// continue: the ID of a failure is what the spans of all instances have in common.
func traceTimeline(ctx context.Context, load *envshare.Load, env *datagen.Environment) error {
	timeline, err := timelineOf(env)
	if err != nil {
		return err
	}
	ctx = context.WithoutCancel(ctx) // it ends when the environment is there
	node, clock := load.Node(), load.Clock
	load.Go(func() {
		for _, m := range timeline {
			if !m.goesOn(load.Began()) {
				continue
			}
			if wait := m.from.Sub(clock.Now()); wait > 0 {
				select {
				case <-node.Done():
				case <-load.Done():
				case <-clock.After(wait):
				}
			}
			select {
			case <-node.Done():
				return
			default:
			}
			record := func() {
				_, span := node.StartOperation(ctx, m.span, trace.WithAttributes(m.attributes...))
				coordination.EndSpan(span, nil)
			}
			if load.IfCurrent(record) {
				continue
			}
			// The next load records what goes on, and what is still to come. This one is
			// left with what began in its time, and was over before it got here.
			if m.from.After(load.Ended()) {
				return
			}
			if !m.goesOn(load.Ended()) {
				record()
			}
		}
	})
	return nil
}
