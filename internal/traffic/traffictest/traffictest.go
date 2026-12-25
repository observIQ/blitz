// Package traffictest has a small environment with traffic for tests.
package traffictest

import (
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/observiq/blitz/internal/condition"
	"github.com/observiq/blitz/internal/datagen"
	"github.com/observiq/blitz/internal/traffic"
	"go.uber.org/zap"
)

// Start is when the traffic begins, and what the clock says at first.
var Start = time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)

// New returns an environment with the given number of systems and its traffic under
// the given effects, on a clock that stands still until the test advances it.
func New(t testing.TB, systems int, effects ...condition.Effect) (*datagen.Environment, *traffic.Model, *condition.Set, *clockwork.FakeClock) {
	t.Helper()
	seeds := datagen.NewSeedConfig()
	seeds.Shared = 11
	env, err := datagen.GenerateEnvironment(seeds, &datagen.EnvironmentOpts{SystemCount: systems, Now: Start, Traffic: true})
	if err != nil {
		t.Fatal(err)
	}
	m, set, clock := Of(t, env, effects...)
	return env, m, set, clock
}

// Of returns the traffic of env under the given effects, and its clock.
func Of(t testing.TB, env *datagen.Environment, effects ...condition.Effect) (*traffic.Model, *condition.Set, *clockwork.FakeClock) {
	t.Helper()
	clock := clockwork.NewFakeClockAt(Start)
	set := condition.NewSet(zap.NewNop(), clock, effects)
	m, err := traffic.New(env, traffic.Options{Hook: set.Hook, Now: clock.Now})
	if err != nil {
		t.Fatal(err)
	}
	return m, set, clock
}

// ID returns the ID of a machine by its identity.
func ID(env *datagen.Environment, identity any) string {
	for _, m := range env.Machines() {
		if m.Identity == identity {
			return m.ID
		}
	}
	return ""
}

// Server returns the software that something on another machine talks to with a
// protocol. A standby that copies the data does not count.
func Server(t testing.TB, env *datagen.Environment, protocol string) datagen.Endpoint {
	t.Helper()
	graph, err := env.RelationshipGraph()
	if err != nil {
		t.Fatal(err)
	}
	for r := range graph.All() {
		if r.Type == datagen.TalksTo && r.Protocol == protocol && r.From.MachineID != r.To.MachineID && r.To.Software != "" && r.From.Software != r.To.Software {
			return r.To
		}
	}
	t.Fatalf("nobody uses %s", protocol)
	return datagen.Endpoint{}
}

// Platform returns what the browsers on a machine say that they run on, or "" when the
// machine is a device or has a system without a browser of its own.
func Platform(env *datagen.Environment, machineID string) string {
	for _, m := range env.Machines() {
		if s, ok := m.Identity.(*datagen.SystemIdentity); ok && m.ID == machineID {
			return map[string]string{"windows": "(Windows NT ", "darwin": "(Macintosh; ", "linux": "(X11; Linux "}[s.OSInfo.Type.SemconvOSType()]
		}
	}
	return ""
}
