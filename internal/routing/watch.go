package routing

import (
	"maps"
	"slices"

	"github.com/observiq/blitz/generator/count"
	"github.com/observiq/blitz/telemetry"
)

// mortal is a plugin that a record passes through.
type mortal interface {
	Done() <-chan struct{}
	// failure is why the plugin has failed for good, once Done is closed, or nil when
	// it was stopped.
	failure() error
}

// Stuck says why records of a signal can never count again, or nil if they can. A
// record counts only when every output of its type has it, so one output that failed
// for good is enough. o may be nil.
func (o *Outputs) Stuck(signal telemetry.Type) error {
	if o == nil {
		return nil
	}
	for _, native := range nativeSignals {
		if native.telemetry == signal {
			return firstFailure(o.router.mortals(o.router.byType[native.typeURL], nil))
		}
	}
	return nil // Safety net: there are no other signals.
}

// JoinCount adds the plugins that can use up the count of the run to its sources, one
// for each type that something takes. It ends when the plugin fails for good, or one
// that takes or translates the type does.
func (m *Producers) JoinCount(sources *count.Sources) {
	for _, p := range m.producers {
		if p.tracker == nil {
			continue
		}
		for _, typeURL := range slices.Sorted(maps.Keys(p.source.routes)) {
			if consumers := p.source.routes[typeURL]; len(consumers) > 0 {
				way := p.source.router.mortals(consumers, []mortal{p})
				sources.Add(func() error { return firstFailure(way) })
			}
		}
	}
}

func firstFailure(way []mortal) error {
	for _, m := range way {
		select {
		case <-m.Done():
			if err := m.failure(); err != nil {
				return err
			}
		default:
		}
	}
	return nil
}

// mortals adds the consumers that can fail for good to way, and those behind a
// translator.
func (r *Router) mortals(consumers []int, way []mortal) []mortal {
	for _, c := range consumers {
		if m, ok := r.consumers[c].(mortal); ok {
			way = append(way, m)
		}
		if o, ok := r.consumers[c].(*pluginOutput); ok && o.pair != nil {
			way = o.onward.router.mortals(o.onward.routes[o.pair.GetToTypeUrl()], way)
		}
	}
	return way
}
