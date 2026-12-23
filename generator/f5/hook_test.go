package f5

import (
	"cmp"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/generator"
	"github.com/observiq/blitz/generator/f5/catalog"
	"github.com/observiq/blitz/internal/condition"
	"github.com/observiq/blitz/internal/datagen"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

// Each product counts for as much as its own host sends: the device goes down
// first, then the NGINX host too.
func TestProductsFollowTheirOwnHosts(t *testing.T) {
	clock := clockwork.NewFakeClock()
	device, nginx := datagen.Endpoint{MachineID: "network/lb"}, datagen.Endpoint{MachineID: "system/web"}
	set := condition.NewSet(zap.NewNop(), clock, []condition.Effect{
		{Target: nginx, From: clock.Now(), Rate: 3},
		{Target: device, From: clock.Now().Add(time.Minute), Absent: true},
		{Target: nginx, From: clock.Now().Add(2 * time.Minute), Absent: true},
	})
	g, err := New(zap.NewNop(), Config{Workers: 1, Rate: time.Second, EnabledProducts: []string{"asm", "nginx-plus"}}, &captureConsumer{}, embed.NopTelemetry(),
		generator.WithApplianceHook(set.Hook(device)), generator.WithHook(set.Hook(nginx)))
	require.NoError(t, err)
	r, c := rngFor(1), newCtx(g)
	picks := func() (nginx int) {
		for range 1000 {
			p, ok := g.pickProduct(r)
			require.True(t, ok)
			if p.Host == catalog.HostNGINX {
				nginx++
			}
		}
		return nginx
	}
	require.InDelta(t, 750, picks(), 60)
	clock.Advance(time.Minute)
	require.Equal(t, 1000, picks())
	clock.Advance(time.Minute)
	_, _, ok := g.build(r, c)
	require.False(t, ok, "nothing is left to send")
}

// TestARebootEndsWhatWasOpen pins that no line after a reboot of the BIG-IP is about a
// session or a query from before it. Its address stays, and the F5OS platform, which
// has not rebooted, goes on.
func TestARebootEndsWhatWasOpen(t *testing.T) {
	session := regexp.MustCompile(`:Common:([0-9a-f]{8}): `)
	query := regexp.MustCompile(` (qid \d+) (from|to) (\S+): `)
	listener := regexp.MustCompile(`\((\S+)%0\)$`)
	user := regexp.MustCompile(`user="(\w+/\d+)"`)
	goesOn := false
	for seed := range int64(20) {
		clock := clockwork.NewFakeClock()
		on := datagen.Endpoint{MachineID: "network/lb"}
		down := clock.Now().Add(time.Minute)
		set := condition.NewSet(zap.NewNop(), clock, []condition.Effect{{Target: on, From: down, Until: down.Add(time.Minute), Absent: true}})
		g, err := New(zap.NewNop(), Config{Workers: 1, Rate: time.Second, EnabledProducts: []string{"apm", "dns", "f5os"}}, &captureConsumer{}, embed.NopTelemetry(),
			generator.WithApplianceHook(set.Hook(on)))
		require.NoError(t, err)
		r, c := rngFor(seed), &catalog.Ctx{Device: g.device}
		lines := func() (lines []string) {
			for range 60 {
				c.Now = clock.Now()
				line, _, ok := g.build(r, c)
				require.True(t, ok)
				lines = append(lines, line)
			}
			return lines
		}
		before := lines()
		clock.Advance(90 * time.Second)
		during := lines()
		require.Empty(t, session.FindAllString(strings.Join(during, "\n"), -1), "only the platform is up")
		clock.Advance(time.Minute)
		after := lines()

		of := func(re *regexp.Regexp, lines []string, group func(m []string) string) map[string]bool {
			found := map[string]bool{}
			for _, line := range lines {
				if m := re.FindStringSubmatch(line); m != nil {
					found[group(m)] = true
				}
			}
			delete(found, "")
			return found
		}
		first := func(m []string) string { return m[1] }
		sessions := of(session, before, first)
		require.NotEmpty(t, sessions)
		for s := range of(session, after, first) {
			require.NotContains(t, sessions, s)
		}
		asked := of(query, before, func(m []string) string { return m[1] + m[3] })
		require.NotEmpty(t, asked)
		for q := range of(query, after, func(m []string) string { return m[1] + m[3] }) {
			require.NotContains(t, asked, q)
		}
		require.Equal(t, of(listener, before, first), of(listener, after, first))
		users := func(lines []string) map[string]bool { return of(user, lines, first) }
		still, now := users(during[len(during)-10:]), users(after)
		for u := range still {
			goesOn = goesOn || now[u]
		}
	}
	require.True(t, goesOn, "a session on the platform")
}

// The daemons of a machine that has rebooted are new processes. Those of the other
// machines are not.
func TestDaemonsHaveNewProcessIDsAfterAReboot(t *testing.T) {
	clock := clockwork.NewFakeClock()
	device, nginx := datagen.Endpoint{MachineID: "network/lb"}, datagen.Endpoint{MachineID: "system/web"}
	down := func(from time.Duration) condition.Effect {
		at := clock.Now().Add(from)
		return condition.Effect{Target: device, From: at, Until: at.Add(time.Minute), Absent: true}
	}
	set := condition.NewSet(zap.NewNop(), clock, []condition.Effect{down(time.Minute), down(3 * time.Minute)})
	g, err := New(zap.NewNop(), Config{Workers: 1, Rate: time.Second, EnabledProducts: []string{"dns", "apm", "nginx-plus"}}, &captureConsumer{}, embed.NopTelemetry(),
		generator.WithApplianceHook(set.Hook(device)), generator.WithHook(set.Hook(nginx)))
	require.NoError(t, err)
	id := regexp.MustCompile(` (tmm|apmd)\d*\[(\d+)\]| (\d+)#\d+: \*`) // the last one is NGINX's
	ids := func(seed int64) map[string]string {
		r, c, found := rngFor(seed), newCtx(g), map[string]string{}
		for range 200 {
			c.Now = clock.Now()
			line, _, ok := g.build(r, c)
			require.True(t, ok)
			if m := id.FindStringSubmatch(line); m != nil {
				name := cmp.Or(m[1], "nginx")
				if before, ok := found[name]; ok {
					require.Equal(t, before, m[2]+m[3], name)
				}
				found[name] = m[2] + m[3]
			}
		}
		require.Len(t, found, 3)
		return found
	}
	var last map[string]string
	for range 3 {
		now := ids(1)
		require.Equal(t, now, ids(2), "all workers agree")
		for name := range last {
			require.Equal(t, name == "nginx", now[name] == last[name], name)
		}
		last = now
		clock.Advance(2 * time.Minute)
	}
}
