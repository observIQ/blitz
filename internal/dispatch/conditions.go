package dispatch

import (
	"github.com/jonboulle/clockwork"
	"github.com/observiq/blitz/generator/hardware"
	"github.com/observiq/blitz/internal/condition"
	"github.com/observiq/blitz/internal/config"
	"github.com/observiq/blitz/internal/datagen"
	"github.com/observiq/blitz/internal/traffic"
	"go.uber.org/zap"
)

// Conditions gives every generator the hooks into the state of what it
// describes: its host or the program there that it speaks for, its device, and
// the servers its program uses. It also gives them the connections between the
// machines, when the environment has traffic. A nil Conditions says that nothing
// ever happens.
type Conditions struct {
	set   *condition.Set
	clock clockwork.Clock
	env   *datagen.Environment
	graph *datagen.RelationshipGraph

	traffic *traffic.Model // nil when it is off
	rates   *traffic.Rates
}

// NewConditions returns the conditions that effects cause in env, or nil when
// there are none and env has no traffic. The clock decides when they begin and end.
func NewConditions(logger *zap.Logger, clock clockwork.Clock, env *datagen.Environment, effects []condition.Effect) (*Conditions, error) {
	set := condition.NewSet(logger, clock, effects)
	if set == nil && env.Traffic == nil {
		return nil, nil
	}
	graph, err := env.RelationshipGraph()
	if err != nil {
		return nil, err
	}
	c := &Conditions{set: set, clock: clock, env: env, graph: graph}
	if err := c.startTraffic(clock.Now); err != nil {
		return nil, err // safety net: it takes the same graph
	}
	return c, nil
}

// EffectsOf returns what happens to the machines of env while Blitz runs. It is a
// variable so that tests can make something happen.
var EffectsOf = func(env *datagen.Environment) []condition.Effect {
	return append(changeEffects(env), failureEffects(env)...)
}

// ConditionsOf returns the conditions that EffectsOf causes in env, and logs its
// change events and failures, and those of other instances that reach this one. The
// CLI and embedded use both get theirs here. The clock has to be the one that
// everything else in the run follows.
func ConditionsOf(logger *zap.Logger, clock clockwork.Clock, env *datagen.Environment) (*Conditions, error) {
	logChanges(logger, env)
	if err := logFailures(logger, env); err != nil {
		return nil, err
	}
	if err := logReach(logger, env); err != nil {
		return nil, err // safety net: building the environment checks the same
	}
	return NewConditions(logger, clock, env, EffectsOf(env))
}

// host is the hook for the host that a generator describes. A generator that
// speaks for one application follows that one as well as the machine. One that
// speaks for a program of the user's own follows the runtime it runs in.
func (c *Conditions) host(g config.Generator, ordinal int) *condition.Hook {
	if c == nil || !g.DescribesHost() {
		return nil
	}
	h := hostIdentity(c.env, g, ordinal)
	if h == nil {
		return nil // safety net: BindGenerators has found a host for each
	}
	return c.set.Hook(datagen.Endpoint{MachineID: c.graph.MachineID(h), Software: programOf(g, h)})
}

// programOf is the software on h whose state g follows, or "" for none.
func programOf(g config.Generator, h *datagen.SystemIdentity) string {
	if app := g.Application(); app != "" || !g.OwnProgram() {
		return app
	}
	return h.Program()
}

// device is the hook for the network device that a generator describes.
func (c *Conditions) device(g config.Generator, ordinal int) *condition.Hook {
	if c == nil || !describesDevice(g) {
		return nil
	}
	d := deviceFor(c.env, g, ordinal)
	if d == nil {
		return nil // safety net: as in host
	}
	return c.set.Hook(datagen.Endpoint{MachineID: c.graph.MachineID(d)})
}

// hardware is what a hardware generator speaks for.
func (c *Conditions) hardware(g config.Generator, ordinal int) condition.Source {
	if c == nil {
		return condition.Source{}
	}
	m, _ := hardwareMachine(c.env, g, ordinal)
	return hardware.Source(m, c.set.Hook(datagen.Endpoint{MachineID: m.ID}))
}

// peers are the hooks for the servers that meet a requirement of the generator's
// program, such as its database and the standby of that.
func (c *Conditions) peers(g config.Generator, ordinal int, requirement string) condition.Peers {
	if c == nil {
		return condition.Peers{}
	}
	h := hostIdentity(c.env, g, ordinal)
	if h == nil {
		return condition.Peers{} // safety net: as in host
	}
	from := datagen.Endpoint{MachineID: c.graph.MachineID(h), Software: h.Program()}
	var active, standby []*condition.Hook
	for r := range c.graph.From(from.MachineID, datagen.DependsOn) {
		switch {
		case r.From != from || r.Requirement != requirement:
		case r.Standby:
			standby = append(standby, c.set.Hook(r.To))
		default:
			active = append(active, c.set.Hook(r.To))
		}
	}
	return condition.Peers{Servers: append(active, standby...), Link: c.set.Hook(condition.Link(from, requirement))}
}

// CanGoOn returns a function that reports whether a generator can still send
// records, now or later. It cannot when everything it describes is down for good.
func (c *Conditions) CanGoOn(g config.Generator, ordinal int) func() bool {
	if g.Type == config.GeneratorTypeHardware {
		source := c.hardware(g, ordinal)
		return func() bool { return !source.DownForGood() }
	}
	host, device := c.host(g, ordinal), c.device(g, ordinal)
	return func() bool {
		switch {
		case host != nil && !host.DownForGood(), device != nil && !device.DownForGood():
			return true
		case host == nil && device == nil:
			return true
		default:
			return g.DescribesPlatform()
		}
	}
}
