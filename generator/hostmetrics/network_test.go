package hostmetrics

import (
	"math/rand"
	"strings"
	"testing"
	"time"

	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/internal/condition"
	"github.com/observiq/blitz/internal/datagen"
	"github.com/observiq/blitz/internal/traffic"
	"github.com/observiq/blitz/internal/traffic/traffictest"
	"github.com/stretchr/testify/require"
)

// networkOf returns the network scraper of a host and a function that scrapes it.
func networkOf(t *testing.T, id *datagen.SystemIdentity, model *traffic.Model, hook *condition.Hook, env *datagen.Environment, scrapers ...string) (*Generator, func() map[string]embed.MetricPoint) {
	t.Helper()
	cons := &mockMetricConsumer{}
	cfg := baseCfg(t, cons)
	cfg.Identity, cfg.Hook, cfg.Environment, cfg.Traffic, cfg.ScraperNames = id, hook, env, model.Host(id), append(scrapers, "network")
	g, err := New(cfg)
	require.NoError(t, err)
	r := rand.New(rand.NewSource(1))
	return g, func() map[string]embed.MetricPoint {
		before := len(cons.Snapshot())
		g.scrape(r)
		out := map[string]embed.MetricPoint{}
		for _, p := range cons.Snapshot()[before:] {
			a := p.Metadata.Attributes
			out[p.Name+" "+a["direction"]+a["state"]] = p
		}
		return out
	}
}

func TestNetworkCountersHoldTheConnections(t *testing.T) {
	env, model, _, clock := traffictest.New(t, 20)
	id := env.Systems[0]
	_, scrape := networkOf(t, id, model, nil, env)
	host := model.Host(id)
	last := scrape()
	require.Len(t, last, 8+len(otherStates))
	for range 200 {
		before := host.At(clock.Now())
		clock.Advance(13 * time.Second)
		moved, now := host.At(clock.Now()), scrape()
		for name, more := range map[string]int64{
			"system.network.io transmit":      moved.Sent.Bytes - before.Sent.Bytes,
			"system.network.io receive":       moved.Received.Bytes - before.Received.Bytes,
			"system.network.packets transmit": moved.Sent.Packets - before.Sent.Packets,
			"system.network.packets receive":  moved.Received.Packets - before.Received.Packets,
		} {
			p := now[name]
			require.Greater(t, *p.IntValue-*last[name].IntValue, more, "the background comes on top")
			require.Equal(t, embed.MetricTypeCounter, p.Type)
			require.Equal(t, id.Interfaces[0].Name, p.Metadata.Attributes["device"])
			require.Equal(t, clock.Now(), p.Metadata.Timestamp)
			require.Equal(t, traffictest.Start, p.Metadata.StartTime, "it booted at the launch")
		}
		require.GreaterOrEqual(t, *now["system.network.io transmit"].IntValue, 40**now["system.network.packets transmit"].IntValue)
		require.LessOrEqual(t, *now["system.network.io transmit"].IntValue, 1514**now["system.network.packets transmit"].IntValue)
		require.Equal(t, moved.Established, *now["system.network.connections ESTABLISHED"].IntValue)
		require.Equal(t, moved.Listen, *now["system.network.connections LISTEN"].IntValue)
		last = now
	}
}

func TestAHostThatTalksToNobodyStillCounts(t *testing.T) {
	env, _, _, _ := traffictest.New(t, 20)
	lone := &datagen.SystemIdentity{
		Hostname: "lone-web-01", OSInfo: env.Systems[0].OSInfo, Interfaces: []datagen.NetworkInterface{{Name: "eth0", IPv4: "10.99.0.1"}},
	}
	other, err := datagen.GenerateEnvironment(datagen.NewSeedConfig(), &datagen.EnvironmentOpts{Now: traffictest.Start, Traffic: true})
	require.NoError(t, err)
	other.Systems = append(other.Systems, lone)
	model, _, clock := traffictest.Of(t, other)
	_, scrape := networkOf(t, lone, model, nil, nil)
	before := scrape()
	require.Zero(t, *before["system.network.connections ESTABLISHED"].IntValue)
	clock.Advance(time.Minute)
	after := scrape()
	for _, name := range []string{"system.network.io receive", "system.network.io transmit", "system.network.packets receive", "system.network.packets transmit"} {
		require.Greater(t, *after[name].IntValue, *before[name].IntValue)
	}
}

func TestNetworkCountersBeginAgainAfterAReboot(t *testing.T) {
	down, up := traffictest.Start.Add(time.Hour), traffictest.Start.Add(time.Hour+time.Minute)
	env, _, _, _ := traffictest.New(t, 20)
	var linux int
	for i, s := range env.Systems {
		if s.OSInfo.Type.SemconvOSType() == "linux" {
			linux = i
		}
	}
	target := datagen.Endpoint{MachineID: traffictest.ID(env, env.Systems[linux])}
	for _, scrapers := range [][]string{nil, {"process"}} {
		env, model, set, clock := traffictest.New(t, 20, condition.Effect{Target: target, From: down, Until: up, Absent: true})
		_, scrape := networkOf(t, env.Systems[linux], model, set.Hook(target), env, scrapers...)
		clock.Advance(50 * time.Minute)
		before := scrape()
		clock.Advance(11*time.Minute + 5*time.Second)
		after := scrape()
		for _, name := range []string{"system.network.io receive", "system.network.packets transmit"} {
			require.Less(t, *after[name].IntValue, *before[name].IntValue, name)
			require.Equal(t, up, after[name].Metadata.StartTime.UTC())
			require.True(t, before[name].Metadata.StartTime.Before(down))
		}
		require.Contains(t, after, "system.network.connections SYN_RECV", "the name that Linux has")
	}
}

// A host that is cut off keeps its counters. They have grown when it is back, by
// the background and by its attempts to reach others.
func TestNetworkCountersGoOnWhileTheHostIsCutOff(t *testing.T) {
	down, up := traffictest.Start.Add(time.Hour), traffictest.Start.Add(time.Hour+20*time.Minute)
	env, _, _, _ := traffictest.New(t, 20)
	target := datagen.Endpoint{MachineID: traffictest.ID(env, env.Systems[0])}
	for name, scrapers := range map[string][]string{"alone": nil, "with the process scraper": {"process"}} {
		t.Run(name, func(t *testing.T) {
			env, model, set, clock := traffictest.New(t, 20, condition.Effect{Target: target, From: down, Until: up, Absent: true, Isolated: true})
			id := env.Systems[0]
			_, scrape := networkOf(t, id, model, set.Hook(target), env, scrapers...)
			host := model.Host(id)
			scrape()
			clock.Advance(59 * time.Minute)
			before, counted := scrape(), host.At(clock.Now())
			clock.Advance(22 * time.Minute) // without a scrape, since nothing leaves the host
			after, moved := scrape(), host.At(clock.Now())
			for name, more := range map[string]int64{
				"system.network.io transmit":      moved.Sent.Bytes - counted.Sent.Bytes,
				"system.network.io receive":       moved.Received.Bytes - counted.Received.Bytes,
				"system.network.packets transmit": moved.Sent.Packets - counted.Sent.Packets,
				"system.network.packets receive":  moved.Received.Packets - counted.Received.Packets,
			} {
				require.Greater(t, *after[name].IntValue-*before[name].IntValue, more, name)
				require.Equal(t, before[name].Metadata.StartTime, after[name].Metadata.StartTime, "it has not booted")
				require.Equal(t, clock.Now(), after[name].Metadata.Timestamp)
			}
		})
	}
}

func TestNetworkCountersStandStillWhenTheClockIsSetBack(t *testing.T) {
	env, _, _, _ := traffictest.New(t, 20)
	target := datagen.Endpoint{MachineID: traffictest.ID(env, env.Systems[0])} // the later outage makes it follow the test's clock
	for name, scrapers := range map[string][]string{"alone": nil, "with the process scraper": {"process"}} {
		t.Run(name, func(t *testing.T) {
			env, model, set, clock := traffictest.New(t, 20, condition.Effect{Target: target, From: traffictest.Start.Add(24 * time.Hour), Absent: true})
			_, scrape := networkOf(t, env.Systems[0], model, set.Hook(target), env, scrapers...)
			clock.Advance(time.Hour)
			before := scrape()
			clock.Advance(-30 * time.Minute)
			scrape()
			clock.Advance(10 * time.Minute)
			back := scrape()
			clock.Advance(80 * time.Minute)
			after := scrape()
			counters := 0
			for name, p := range before {
				if !strings.HasPrefix(name, "system.network.") || p.Metadata.StartTime.IsZero() {
					continue
				}
				counters++
				require.Equal(t, *p.IntValue, *back[name].IntValue, name)
				require.Equal(t, clock.Now().Add(-80*time.Minute), back[name].Metadata.Timestamp, "the time of the clock")
				require.Greater(t, *after[name].IntValue, *p.IntValue, name)
			}
			require.Equal(t, 8, counters)
		})
	}
}

func TestCountersAreTheBackgroundAndTheConnections(t *testing.T) {
	env, _, _, _ := traffictest.New(t, 20)
	id := env.Systems[0]
	down := traffictest.Start.Add(time.Hour)
	target := datagen.Endpoint{MachineID: traffictest.ID(env, id)}
	model, _, clock := traffictest.Of(t, env, condition.Effect{Target: target, From: down, Until: down.Add(time.Minute), Absent: true})
	s := newNetworkScraper(Config{Traffic: model.Host(id)}, id, nil)
	read := func(bytes int64) (values [8]int64, reading traffic.Reading) {
		values = [8]int64{bytes, bytes}
		var into [8]*int64
		for i := range values {
			into[i] = &values[i]
		}
		reading, _ = s.read(into)
		return values, reading
	}
	want := func(r traffic.Reading, bytes, packets int64) [8]int64 {
		return [8]int64{
			r.Received.Bytes + 14*r.Received.Packets + bytes, r.Sent.Bytes + 14*r.Sent.Packets + bytes,
			r.Received.Packets + packets, r.Sent.Packets + packets,
		}
	}
	values, reading := read(1_000_000)
	require.Equal(t, [8]int64{}, values, "nothing has passed at the launch")
	require.Equal(t, traffictest.Start, reading.Boot)
	clock.Advance(30 * time.Minute)
	values, reading = read(1_000_000)
	require.NotZero(t, reading.Sent.Packets)
	require.Equal(t, want(reading, 500_000, 500), values)
	clock.Advance(31*time.Minute + 5*time.Minute)
	values, reading = read(0)
	require.NotZero(t, reading.Sent.Packets)
	require.Equal(t, want(reading, 0, 0), values, "nothing is left from before the reboot")
}

// TestNetworkMetricsAreDescribedAsInTheCollector pins the texts and units of the
// network scraper in hostmetricsreceiver v0.167.0.
func TestNetworkMetricsAreDescribedAsInTheCollector(t *testing.T) {
	want := map[string][2]string{
		"system.network.connections": {"The number of connections.", "{connections}"},
		"system.network.dropped":     {"The number of packets dropped.", "{packets}"},
		"system.network.errors":      {"The number of errors encountered.", "{errors}"},
		"system.network.io":          {"The number of bytes transmitted and received.", "By"},
		"system.network.packets":     {"The number of packets transferred.", "{packets}"},
	}
	env, model, _, _ := traffictest.New(t, 20)
	id := env.Systems[0]
	got := map[string][2]string{}
	for _, r := range newNetworkScraper(Config{Traffic: model.Host(id)}, id, nil).Scrape(rand.New(rand.NewSource(1)), "", nil) {
		got[r.Name] = [2]string{r.Description, r.Unit}
	}
	require.Equal(t, want, got)
}

// A machine without an interface has no traffic to count.
func TestAHostWithoutAnInterface(t *testing.T) {
	env, model, _, _ := traffictest.New(t, 20)
	id := *env.Systems[0]
	id.Interfaces = nil
	points := newNetworkScraper(Config{Traffic: model.Host(env.Systems[0])}, &id, nil).Scrape(rand.New(rand.NewSource(1)), "", nil)
	require.Len(t, points, 8)
}
