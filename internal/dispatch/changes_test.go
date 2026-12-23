package dispatch

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"

	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/internal/condition"
	"github.com/observiq/blitz/internal/config"
	"github.com/observiq/blitz/internal/datagen"
)

var changeTime = time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)

// changed is an environment with two servers and the given events.
func changed(events ...*datagen.ChangeEvent) *datagen.Environment {
	apps := []*datagen.ApplicationIdentity{{Name: "nginx", Version: "1.30.5"}, {Name: "Node.js", Version: "20.10.0"}}
	return &datagen.Environment{
		Systems:        []*datagen.SystemIdentity{{Hostname: "a", Applications: apps}, {Hostname: "b"}},
		NetworkSystems: []*datagen.NetworkSystemIdentity{{Hostname: "fw"}},
		ChangeEvents:   events,
	}
}

func TestEffectsOfEachChange(t *testing.T) {
	nginx, node := datagen.Endpoint{MachineID: "system/a", Software: "nginx"}, datagen.Endpoint{MachineID: "system/a", Software: "Node.js"}
	machine, peer := datagen.Endpoint{MachineID: "system/a"}, datagen.Endpoint{MachineID: "system/b"}
	back := changeTime.Add(time.Minute)
	down := func(e datagen.Endpoint) condition.Effect {
		return condition.Effect{Target: e, From: changeTime, Until: back, Absent: true}
	}
	for name, tc := range map[string]struct {
		event datagen.ChangeEvent
		want  []condition.Effect
	}{
		"deploy": {
			datagen.ChangeEvent{Kind: datagen.ChangeDeploy, Target: node, Subject: "order-service", From: "1.0.0", To: "1.1.0", Outage: time.Minute, Lasts: time.Hour, Latency: 2},
			[]condition.Effect{
				down(node),
				{Target: node, From: back, Until: back.Add(time.Hour), Latency: 2},
				{Target: node, From: back, Attributes: map[string]string{"service.name": "order-service", "service.version": "1.1.0"}},
			},
		},
		"upgrade": {
			datagen.ChangeEvent{Kind: datagen.ChangeUpgrade, Target: nginx, Subject: "nginx", From: "1.30.5", To: "1.30.6", Outage: time.Minute},
			[]condition.Effect{down(nginx), {Target: nginx, From: back, Attributes: map[string]string{"service.name": "nginx", "service.version": "1.30.6"}}},
		},
		"upgrade of a runtime": {
			datagen.ChangeEvent{Kind: datagen.ChangeUpgrade, Target: node, Subject: "Node.js", From: "20.10.0", To: "20.11.1", Outage: time.Minute},
			[]condition.Effect{down(node), {Target: node, From: back, Attributes: map[string]string{"process.runtime.version": "20.11.1"}}},
		},
		"patch": {
			datagen.ChangeEvent{Kind: datagen.ChangePatch, Target: machine, Outage: time.Minute, OS: &datagen.OSInfo{Version: "12", BuildID: "6.1", Description: "Debian"}},
			[]condition.Effect{down(machine), {Target: machine, From: back, Attributes: map[string]string{"os.version": "12", "os.build_id": "6.1", "os.description": "Debian"}}},
		},
		"config change": {
			datagen.ChangeEvent{Kind: datagen.ChangeConfig, Target: nginx, From: "revision 1", To: "revision 2", Rate: 3},
			[]condition.Effect{{Target: nginx, From: changeTime, Rate: 3}},
		},
		"scale in": {
			datagen.ChangeEvent{Kind: datagen.ChangeScaleIn, Target: nginx, From: "2", To: "1", Outage: time.Minute, Peers: []datagen.Endpoint{peer}, PeerRate: 2},
			[]condition.Effect{down(nginx), {Target: peer, From: changeTime, Until: back, Rate: 2}},
		},
		"scale out": {datagen.ChangeEvent{Kind: datagen.ChangeScaleOut, Target: nginx}, nil},
		"incident": {
			datagen.ChangeEvent{Kind: datagen.ChangeIncident, Target: nginx, Lasts: time.Minute, ErrorShare: 0.5, Latency: 4},
			[]condition.Effect{{Target: nginx, From: changeTime, Until: back, ErrorShare: 0.5, Latency: 4}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			tc.event.Time = changeTime
			env := changed(&tc.event)
			var got []condition.Effect
			for _, e := range changeEffects(env) {
				if !e.From.IsZero() {
					got = append(got, e)
				}
			}
			require.Equal(t, tc.want, got)
		})
	}
}

// Programs have their name and version from the start also when nothing releases
// them during the run, or when nothing happens at all.
func TestVersionsWithoutARelease(t *testing.T) {
	incident := &datagen.ChangeEvent{Time: changeTime, Kind: datagen.ChangeIncident, Target: datagen.Endpoint{MachineID: "system/b"}, Lasts: time.Minute, Latency: 2}
	for name, env := range map[string]*datagen.Environment{"another event": changed(incident), "no event": changed()} {
		t.Run(name, func(t *testing.T) {
			env.UserPrograms = []*datagen.UserProgram{
				{Runtime: "Node.js", Name: "order-service", Version: "1.0.0"},
				{Runtime: "IIS", Name: "user-service", Version: "3.2.1"}, // which nobody has
			}
			effects := changeEffects(env)
			require.Contains(t, effects, condition.Effect{
				Target:     datagen.Endpoint{MachineID: "system/a", Software: "Node.js"},
				Attributes: map[string]string{"service.name": "order-service", "service.version": "1.0.0", "process.runtime.version": "20.10.0"},
			})
			for _, e := range effects {
				require.NotEqual(t, "user-service", e.Attributes["service.name"])
			}
		})
	}
}

// Software has a version before the first event too, and a program has the one
// that its first release replaces, on every server.
func TestVersionsBeforeTheFirstEvent(t *testing.T) {
	env := changed(
		&datagen.ChangeEvent{Time: changeTime, Kind: datagen.ChangeDeploy, Target: datagen.Endpoint{MachineID: "system/a", Software: "Node.js"}, Subject: "order-service", From: "1.0.0", To: "1.1.0"},
		&datagen.ChangeEvent{Time: changeTime.Add(1), Kind: datagen.ChangeDeploy, Target: datagen.Endpoint{MachineID: "system/a", Software: "Node.js"}, Subject: "order-service", From: "1.1.0", To: "1.2.0"},
	)
	env.UserPrograms = []*datagen.UserProgram{{Runtime: "Node.js", Name: "order-service", Version: "1.0.0"}}
	var got []condition.Effect
	for _, e := range changeEffects(env) {
		if e.From.IsZero() {
			got = append(got, e)
		}
	}
	require.Equal(t, []condition.Effect{
		{Target: datagen.Endpoint{MachineID: "system/a", Software: "nginx"}, Attributes: map[string]string{"service.name": "nginx", "service.version": "1.30.5"}},
		{Target: datagen.Endpoint{MachineID: "system/a", Software: "Node.js"}, Attributes: map[string]string{"service.name": "order-service", "service.version": "1.0.0", "process.runtime.version": "20.10.0"}},
	}, got)
}

func TestNothingChangesWithoutEvents(t *testing.T) {
	core, logs := observer.New(zapcore.InfoLevel)
	conds, err := ConditionsOf(zap.New(core), clockwork.NewRealClock(), changed())
	require.NoError(t, err)
	require.Nil(t, conds)
	require.Zero(t, logs.Len())
}

func TestTheTimelineIsLogged(t *testing.T) {
	core, logs := observer.New(zapcore.InfoLevel)
	_, err := ConditionsOf(zap.New(core), clockwork.NewRealClock(), changed(&datagen.ChangeEvent{
		Time: changeTime, Kind: datagen.ChangeIncident, Target: datagen.Endpoint{MachineID: "system/a", Software: "nginx"}, Subject: "crash",
		From: "1", To: "2", Outage: time.Minute, Lasts: time.Hour, Rate: 2, ErrorShare: 0.5, Latency: 3,
	}))
	require.NoError(t, err)
	require.Equal(t, 1, logs.FilterMessage("change events planned").Len())
	entries := logs.FilterMessage("change event").All()
	require.Len(t, entries, 1)
	require.Equal(t, map[string]any{
		"time": changeTime, "kind": "incident", "machine": "system/a", "software": "nginx", "subject": "crash", "from": "1", "to": "2",
		"outage": time.Minute, "lasts": time.Hour, "rate": 2.0, "error_share": 0.5, "latency": 3.0,
	}, entries[0].ContextMap())
}

// The process scraper shows an upgrade as new processes of the product, and a
// patch as a reboot.
func TestProcessesFollowTheTimeline(t *testing.T) {
	gens := []config.Generator{
		{Type: config.GeneratorTypeHostMetrics, Machine: "m", HostMetrics: config.HostMetricsGeneratorConfig{Rate: fast, OS: "linux", Scrapers: []string{"process"}}},
		{Type: config.GeneratorTypeNginx, Machine: "m", Nginx: config.NginxGeneratorConfig{Workers: 1, Rate: fast}},
	}
	env := hookEnv(t, gens...)
	clock := clockwork.NewFakeClock()
	host := hostIdentity(env, gens[0], 0)
	machine := datagen.Endpoint{MachineID: "system/" + host.Hostname}
	installed := host.Applications[slices.IndexFunc(host.Applications, func(a *datagen.ApplicationIdentity) bool { return a.Name == datagen.AppNginx })].Version
	upgraded, patched := clock.Now().Add(time.Hour), clock.Now().Add(2*time.Hour)
	env.ChangeEvents = []*datagen.ChangeEvent{
		{Time: upgraded, Kind: datagen.ChangeUpgrade, Target: datagen.Endpoint{MachineID: machine.MachineID, Software: "nginx"}, Subject: "nginx", From: installed, To: "1.30.6", Outage: time.Minute},
		{Time: patched, Kind: datagen.ChangePatch, Target: machine, OS: &datagen.OSInfo{Version: "new"}, Outage: time.Minute},
	}
	require.NoError(t, datagen.ValidateChangeEvents(env))
	conds, err := NewConditions(zap.NewNop(), clock, env, EffectsOf(env))
	require.NoError(t, err)
	out := &sink{}
	mod, err := ForEmbedAt(zap.NewNop(), gens[0], 0, out.consumers(), nil, env, conds, embed.NopTelemetry())
	require.NoError(t, err)
	require.NoError(t, mod.Start(context.Background()))
	t.Cleanup(func() { assert.NoError(t, mod.Stop(context.Background())) })

	// scrape returns the processes of a scrape that begins from now on, by command.
	// That is the second one to come, since the clock can jump in the middle of one.
	scrape := func() (nginx, others []embed.MetricPointMetadata) {
		from := clock.Now()
		var last time.Time
		require.Eventually(t, advancing(clock, 10*fast, func() bool {
			out.mu.Lock()
			defer out.mu.Unlock()
			times := map[time.Time]bool{}
			for _, p := range out.points {
				if last = p.Metadata.Timestamp; last.After(from) {
					times[last] = true
				}
			}
			return len(times) > 1
		}), 10*time.Second, 5*time.Millisecond)
		out.mu.Lock()
		defer out.mu.Unlock()
		for _, p := range out.points {
			switch {
			case p.Name != "process.threads" || !p.Metadata.Timestamp.Equal(last):
			case p.Metadata.Resource["process.executable.name"] == "nginx":
				nginx = append(nginx, p.Metadata)
			default:
				others = append(others, p.Metadata)
			}
		}
		require.NotEmpty(t, nginx)
		require.NotEmpty(t, others)
		return nginx, others
	}

	nginx, _ := scrape()
	require.Equal(t, installed, nginx[0].Resource["service.version"])
	clock.Advance(upgraded.Add(2 * time.Minute).Sub(clock.Now()))
	nginx, others := scrape()
	for _, p := range nginx {
		require.Equal(t, "1.30.6", p.Resource["service.version"])
		require.False(t, p.StartTime.Before(upgraded.Add(time.Minute)))
	}
	for _, p := range others {
		require.True(t, p.StartTime.Before(upgraded), "%v", p.Resource["process.command_line"])
	}
	clock.Advance(patched.Add(2 * time.Minute).Sub(clock.Now()))
	nginx, others = scrape()
	for _, p := range append(nginx, others...) {
		require.Equal(t, "new", p.Resource["os.version"])
		require.False(t, p.StartTime.Before(patched.Add(time.Minute)))
	}
}

// A host with two versions of a runtime reports the first, which is the one that an
// upgrade starts from.
func TestOfTwoVersionsTheFirstCounts(t *testing.T) {
	env := &datagen.Environment{Systems: []*datagen.SystemIdentity{{Hostname: "a", Applications: []*datagen.ApplicationIdentity{
		{Name: "Node.js", Version: "20.10.0"}, {Name: "Node.js", Version: "18.19.0"},
	}}}}
	require.Equal(t, []condition.Effect{{
		Target: datagen.Endpoint{MachineID: "system/a", Software: "Node.js"}, Attributes: map[string]string{"process.runtime.version": "20.10.0"},
	}}, versionsAtStart(env))
}
