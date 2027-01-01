package dispatch

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/observiq/blitz/coordination"
	tracesgen "github.com/observiq/blitz/generator/traces"
	"github.com/observiq/blitz/internal/config"
	"github.com/observiq/blitz/internal/datagen"
	"github.com/observiq/blitz/internal/envshare"
	"github.com/observiq/blitz/internal/traffic"
	"go.uber.org/zap"
)

const (
	ratesState   = "traffic-rates"
	ratesType    = "blitz.traffic.rates"
	ratesVersion = 1

	// ratesSettle is how long an instance waits for the rates that the others know.
	ratesSettle = 2 * time.Second
	// ratesLead is how many windows ahead new rates begin, so that every instance
	// has them by then.
	ratesLead = 2
)

// startTraffic works out the connections between the machines, with the load of the
// generators bound there. It does nothing when the environment has no traffic.
func (c *Conditions) startTraffic(now func() time.Time) (err error) {
	if c.env.Traffic == nil {
		return nil
	}
	c.rates = traffic.NewRates()
	c.rates.Set("", 0, traffic.RatesOf(c.env))
	c.traffic, err = traffic.New(c.env, traffic.Options{Hook: c.set.Hook, Now: now, Launched: c.env.Launched(), Booted: c.env.Booted(), Rates: c.rates})
	return err
}

// ShareRates makes the rates of this instance's generators known to the others of
// the simulation once load takes over, and theirs to this one, until the node stops or
// a later load takes over. They are the only thing about the traffic that does not
// follow from the environment. Every instance passes on all it knows, so those of an
// instance that has left stay known, and so do the ones of an earlier load. It first
// waits a moment for the rates that the others know. When older ones of this instance
// arrive after that and take the place of its own, its own begin again.
func (c *Conditions) ShareRates(ctx context.Context, logger *zap.Logger, load *envshare.Load, instance string) {
	if c == nil || c.traffic == nil {
		return
	}
	ctx = coordination.Untraced(ctx)
	node := load.Node()
	heard, warned := map[string]bool{}, map[string]bool{} // by instance
	merge := func() (news bool) {
		for _, m := range node.Snapshot() {
			for _, s := range m.States {
				if s.Name != ratesState {
					continue
				}
				err := fmt.Errorf("they have type %q and version %d", s.Payload.Type, s.Payload.Version)
				if s.Payload.Type == ratesType && s.Payload.Version == ratesVersion {
					var more bool
					more, err = c.rates.Merge(s.Payload.Data)
					news = more || news
				}
				if err != nil && !warned[m.Instance] {
					logger.Warn("cannot use the generator rates of an instance, so its traffic can differ from this one's: run the same Blitz version everywhere",
						zap.String("instance", m.Instance), zap.Error(err))
				}
				heard[m.Instance], warned[m.Instance] = true, err != nil
			}
		}
		return news
	}
	own := traffic.RatesOf(c.env)
	// hold does nothing when the last known rates of this instance are its own.
	hold := func() { c.rates.Set(instance, c.traffic.WindowAt(c.traffic.Now())+ratesLead, own) }
	publish := func() error {
		data, err := c.rates.Marshal(c.traffic.WindowAt(c.traffic.Now()) - traffic.History)
		if err != nil {
			return err // safety net: rates always have a JSON form
		}
		return node.SetState(ctx, ratesState, coordination.Payload{Type: ratesType, Version: ratesVersion, Data: data})
	}

	// An earlier run of this instance may have had other rates, which the others
	// still know. The new ones begin after them.
	func() {
		changed, stopWatching := node.Watch()
		defer stopWatching()
		settled := c.clock.NewTimer(ratesSettle)
		defer settled.Stop()
		for merge(); !allHeard(node.Snapshot(), heard); merge() {
			select {
			case <-changed:
				continue
			case <-settled.Chan():
			case <-ctx.Done():
			case <-node.Done():
			}
			return
		}
	}()
	load.Prepare(func() error {
		// Once more, since the load before this one has passed rates on until now.
		merge()
		c.rates.Drop("")
		hold()
		if err := publish(); err != nil {
			return fmt.Errorf("share the generator rates: %w", err)
		}
		return nil
	})
	load.Go(func() {
		changed, stopWatching := node.Watch()
		defer stopWatching()
		for {
			// Not after a later load has published, which this would undo.
			load.IfCurrent(func() {
				if merge() {
					hold()
					if err := publish(); err != nil {
						logger.Warn("could not pass on the generator rates", zap.Error(err))
					}
				}
			})
			select {
			case <-node.Done():
				return
			case <-load.Done():
				return
			case <-changed:
			}
		}
	})
}

// allHeard reports whether there are other instances and the rates of all are here.
func allHeard(members []coordination.Member, heard map[string]bool) bool {
	for _, m := range members {
		if !m.Self && !heard[m.Instance] {
			return false
		}
	}
	return len(members) > 1
}

// views are what the generators see of the traffic. Those that speak for the same
// program or device share a view. The load is that of all of them, so no request,
// login or flow record may be told twice.
type views struct {
	mu        sync.Mutex // guards the maps
	requests  map[datagen.Endpoint]*traffic.Requests
	sessions  map[datagen.Endpoint]*traffic.Sessions
	exporters map[*datagen.NetworkSystemIdentity]*traffic.Exporter
}

// viewOf returns the view in seen of k, and makes it the first time.
func viewOf[K comparable, V any](v *views, seen *map[K]V, k K, create func(K) V) V {
	v.mu.Lock()
	defer v.mu.Unlock()
	if view, ok := (*seen)[k]; ok {
		return view
	}
	if *seen == nil {
		*seen = map[K]V{}
	}
	view := create(k)
	(*seen)[k] = view
	return view
}

// flows are the connections that go through the device of a flow generator.
func (c *Conditions) flows(g config.Generator, ordinal int) *traffic.Exporter {
	if c == nil || c.traffic == nil {
		return nil
	}
	d := flowExporter(c.env, g, ordinal)
	if d == nil {
		return nil // safety net: RequiredRouters has asked for one
	}
	return viewOf(&c.views, &c.views.exporters, d, func(d *datagen.NetworkSystemIdentity) *traffic.Exporter {
		perSecond := 0.0
		for _, b := range c.env.GeneratorsOn(datagen.Machine{Identity: d}) {
			if b.Type == string(g.Type) {
				perSecond += b.EventsPerSecond()
			}
		}
		return c.traffic.Exporter(d, perSecond)
	})
}

// speaker is the program that a generator speaks for. ok is false without traffic.
func (c *Conditions) speaker(g config.Generator, ordinal int) (e datagen.Endpoint, ok bool) {
	if c == nil || c.traffic == nil {
		return e, false
	}
	h := hostIdentity(c.env, g, ordinal)
	if h == nil {
		return e, false // safety net: as in host
	}
	return datagen.Endpoint{MachineID: c.graph.MachineID(h), Software: programOf(g, h)}, true
}

func (c *Conditions) requests(g config.Generator, ordinal int) *traffic.Requests {
	e, ok := c.speaker(g, ordinal)
	if !ok {
		return nil
	}
	return viewOf(&c.views, &c.views.requests, e, c.traffic.Requests)
}

func (c *Conditions) sessions(g config.Generator, ordinal int) *traffic.Sessions {
	e, ok := c.speaker(g, ordinal)
	if !ok {
		return nil
	}
	return viewOf(&c.views, &c.views.sessions, e, c.traffic.Sessions)
}

func (c *Conditions) hostTraffic(g config.Generator, ordinal int) *traffic.Host {
	if _, ok := c.speaker(g, ordinal); !ok {
		return nil
	}
	return c.traffic.Host(hostIdentity(c.env, g, ordinal))
}

func (c *Conditions) programTraffic(g config.Generator, ordinal int) tracesgen.Traffic {
	e, ok := c.speaker(g, ordinal)
	if !ok {
		return tracesgen.Traffic{}
	}
	protocol, port := c.traffic.Listens(e)
	return tracesgen.Traffic{
		Requests: viewOf(&c.views, &c.views.requests, e, c.traffic.Requests),
		Protocol: protocol,
		Port:     port,
		Database: c.traffic.Calls(e, datagen.RequirementDatabase),
		Cache:    c.traffic.Calls(e, datagen.RequirementCache),
	}
}
