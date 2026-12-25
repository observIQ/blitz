package wel

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/generator/count"
	"github.com/observiq/blitz/generator/wel/catalog"
	"github.com/observiq/blitz/internal/condition"
	"github.com/observiq/blitz/internal/counttest"
	"github.com/observiq/blitz/internal/datagen"
	"github.com/observiq/blitz/telemetry"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

// mockConsumer implements embed.LogConsumer for tests.
type mockConsumer struct {
	mu       sync.Mutex
	messages []string
}

func (m *mockConsumer) ConsumeLogs(_ context.Context, records []embed.LogRecord) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, r := range records {
		m.messages = append(m.messages, r.Message)
	}
	return nil
}

func (m *mockConsumer) Count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.messages)
}

func (m *mockConsumer) Messages() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := make([]string, len(m.messages))
	copy(cp, m.messages)
	return cp
}

func TestNewGenerator(t *testing.T) {
	logger := zap.NewNop()

	t.Run("valid config", func(t *testing.T) {
		gen, err := New(Config{
			Logger:    logger,
			Workers:   1,
			Rate:      100 * time.Millisecond,
			Computer:  "TESTPC",
			Domain:    "TESTDOMAIN",
			Role:      catalog.RoleMember,
			Usernames: []string{"jsmith"},
			IPs:       []string{"10.0.0.1"},
			Hostnames: []string{"WS01"},
			Consumer:  &mockConsumer{},
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if gen == nil {
			t.Fatal("generator should not be nil")
		}
	})

	t.Run("nil logger", func(t *testing.T) {
		_, err := New(Config{Workers: 1, Consumer: &mockConsumer{}})
		if err == nil {
			t.Error("expected error for nil logger")
		}
	})

	t.Run("nil consumer", func(t *testing.T) {
		_, err := New(Config{Logger: logger, Workers: 1})
		if err == nil {
			t.Error("expected error for nil consumer")
		}
	})

	t.Run("zero workers", func(t *testing.T) {
		_, err := New(Config{Logger: logger, Workers: 0, Consumer: &mockConsumer{}})
		if err == nil {
			t.Error("expected error for zero workers")
		}
	})

	t.Run("default role", func(t *testing.T) {
		gen, err := New(Config{
			Logger:    logger,
			Workers:   1,
			Rate:      time.Second,
			Usernames: []string{"test"},
			Consumer:  &mockConsumer{},
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if gen.role != catalog.RoleMember {
			t.Errorf("expected default role member, got %s", gen.role)
		}
	})

	t.Run("invalid channel filter", func(t *testing.T) {
		_, err := New(Config{
			Logger:    logger,
			Workers:   1,
			Rate:      time.Second,
			Channels:  []string{"NonExistentChannel"},
			Usernames: []string{"test"},
			Consumer:  &mockConsumer{},
		})
		if err == nil {
			t.Error("expected error for invalid channel filter")
		}
	})
}

func TestGeneratorStartStop(t *testing.T) {
	logger := zap.NewNop()
	consumer := &mockConsumer{}
	gen, err := New(Config{
		Logger:    logger,
		Workers:   2,
		Rate:      10 * time.Millisecond,
		Computer:  "TESTPC",
		Domain:    "CONTOSO",
		Role:      catalog.RoleWorkstation,
		Usernames: []string{"jsmith", "admin"},
		IPs:       []string{"10.0.0.1"},
		Hostnames: []string{"WS01"},
		Consumer:  consumer,
	})
	require.NoError(t, err)

	require.NoError(t, gen.Start(context.Background()))

	// Wait for the workers to land at least one record. A fixed sleep
	// would have flake risk under a slow scheduler.
	require.Eventually(t, func() bool {
		return consumer.Count() > 0
	}, 2*time.Second, 5*time.Millisecond, "expected at least one event before Stop")

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	require.NoError(t, gen.Stop(ctx))

	// Verify output is valid XML-like
	for _, msg := range consumer.Messages() {
		if !strings.Contains(msg, "<Event xmlns=") {
			t.Errorf("expected XML event output, got: %s", msg[:min(len(msg), 100)])
		}
	}
}

// TestGeneratorHonorsFiniteCount confirms the WEL generator stops at the
// configured record budget: with a count tracker set, generation completes the
// tracker (Done fires) rather than running unbounded.
func TestGeneratorHonorsFiniteCount(t *testing.T) {
	logger := zap.NewNop()
	consumer := &mockConsumer{}
	gen, err := New(Config{
		Logger:   logger,
		Workers:  2,
		Rate:     5 * time.Millisecond,
		Computer: "TESTPC",
		Domain:   "CONTOSO",
		Role:     catalog.RoleWorkstation,
		Consumer: consumer,
	})
	require.NoError(t, err)

	tracker := count.NewTracker(5)
	gen.SetCountTracker(tracker)

	require.NoError(t, gen.Start(context.Background()))

	select {
	case <-tracker.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("WEL generator should honor the finite count and complete the tracker")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	require.NoError(t, gen.Stop(ctx))

	require.GreaterOrEqual(t, tracker.Emitted(), int64(5), "tracker should record at least the requested count")
	require.Positive(t, consumer.Count(), "consumer should have received records")
}

// TestGeneratorResumesAfterCountReset covers the idle-and-resume path: once the
// budget is exhausted the worker idles (emitting nothing), and a tracker Reset
// unblocks it through the channel Acquire returns, so generation continues.
func TestGeneratorResumesAfterCountReset(t *testing.T) {
	logger := zap.NewNop()
	consumer := &mockConsumer{}
	gen, err := New(Config{
		Logger:   logger,
		Workers:  1,
		Rate:     5 * time.Millisecond,
		Computer: "TESTPC",
		Domain:   "CONTOSO",
		Role:     catalog.RoleWorkstation,
		Consumer: consumer,
	})
	require.NoError(t, err)

	tracker := count.NewTracker(3)
	gen.SetCountTracker(tracker)
	require.NoError(t, gen.Start(context.Background()))

	// The budget completes, then generation holds at the budget: the worker is
	// idle, waiting on the channel Acquire returns, for the whole window.
	require.Eventually(t, func() bool { return consumer.Count() >= 3 }, 5*time.Second, 5*time.Millisecond)
	require.Never(t, func() bool { return consumer.Count() > 3 }, 150*time.Millisecond, 10*time.Millisecond,
		"generation must not exceed the budget while idle")

	// Reset re-opens the budget and unblocks the idle worker.
	tracker.Reset()
	require.Eventually(t, func() bool { return consumer.Count() > 3 }, 5*time.Second, 10*time.Millisecond,
		"generation should resume after the tracker is reset")

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	require.NoError(t, gen.Stop(ctx))
}

func TestGeneratorSupportedTelemetry(t *testing.T) {
	logger := zap.NewNop()
	gen, err := New(Config{
		Logger:    logger,
		Workers:   1,
		Rate:      time.Second,
		Usernames: []string{"test"},
		Consumer:  &mockConsumer{},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	types := gen.SupportedTelemetry()
	if len(types) != 1 {
		t.Fatalf("expected 1 telemetry type, got %d", len(types))
	}
	if types[0] != telemetry.Logs {
		t.Errorf("expected Logs telemetry type, got %v", types[0])
	}
}

func TestIdentityResolvesOneHostname(t *testing.T) {
	newGen := func(computer string, id *datagen.SystemIdentity) *Generator {
		gen, err := New(Config{
			Logger:    zap.NewNop(),
			Workers:   1,
			Rate:      time.Second,
			Computer:  computer,
			Usernames: []string{"test"},
			Consumer:  &mockConsumer{},
			Identity:  id,
		})
		require.NoError(t, err)
		return gen
	}
	id := &datagen.SystemIdentity{Hostname: "IDENTITY-HOST", OSInfo: datagen.OSInfo{Type: datagen.OSWindows}}

	cases := []struct {
		name, computer string
		id             *datagen.SystemIdentity
		want           string
	}{
		{"identity", "", id, "IDENTITY-HOST"},
		{"explicit over identity", "CFG-HOST", id, "CFG-HOST"},
		{"explicit, no identity", "CFG-HOST", nil, "CFG-HOST"},
		{"fallback", "", nil, "BLITZ-WEL"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gen := newGen(tc.computer, tc.id)
			require.Equal(t, tc.want, gen.static.Record()["host.name"])
			require.Equal(t, tc.want, gen.static.Record()["wel.computer"])
			require.Equal(t, tc.want, gen.opts.Computer)
			if tc.id != nil {
				require.Equal(t, "windows", gen.static.Record()["os.type"])
			}
		})
	}
	require.Equal(t, "IDENTITY-HOST", id.Hostname, "shared identity must not be mutated")
}

// TestComputerAndDomainFollowDomainMembership pins real Windows behavior: a
// domain-joined host writes its FQDN in <Computer> and its NetBIOS domain as
// the account domain, while a workgroup host writes its bare name, WORKGROUP as
// its own domain, and its name as that of its users, who are local.
func TestComputerAndDomainFollowDomainMembership(t *testing.T) {
	joined := &datagen.SystemIdentity{Hostname: "WIN-01", Domain: "contoso.local", OSInfo: datagen.OSInfo{Type: datagen.OSWindows}}
	workgroup := &datagen.SystemIdentity{Hostname: "WIN-02", OSInfo: datagen.OSInfo{Type: datagen.OSWindows}}

	cases := []struct {
		name, computer, domain string
		id                     *datagen.SystemIdentity
		wantXML, wantShort     string
		wantDomain             string
	}{
		{name: "domain-joined", id: joined, wantXML: "WIN-01.contoso.local", wantShort: "WIN-01", wantDomain: "CONTOSO"},
		{name: "explicit computer, joined", computer: "PC-9", id: joined, wantXML: "PC-9.contoso.local", wantShort: "PC-9", wantDomain: "CONTOSO"},
		// An explicit domain is the DNS domain the host is joined to, so it
		// drives both <Computer> and the NetBIOS account domain.
		{name: "explicit domain wins", domain: "fabrikam.com", id: joined, wantXML: "WIN-01.fabrikam.com", wantShort: "WIN-01", wantDomain: "FABRIKAM"},
		{name: "explicit workgroup", domain: "WORKGROUP", id: joined, wantXML: "WIN-01", wantShort: "WIN-01", wantDomain: "WORKGROUP"},
		{name: "workgroup", id: workgroup, wantXML: "WIN-02", wantShort: "WIN-02", wantDomain: "WORKGROUP"},
		{name: "no identity", wantXML: "BLITZ-WEL", wantShort: "BLITZ-WEL", wantDomain: "WORKGROUP"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cons := &mockConsumer{}
			gen, err := New(Config{
				Logger:    zap.NewNop(),
				Workers:   1,
				Rate:      time.Second,
				Computer:  tc.computer,
				Domain:    tc.domain,
				Usernames: []string{"test"},
				Consumer:  cons,
				Identity:  tc.id,
			})
			require.NoError(t, err)
			require.NoError(t, gen.generateAndWrite(context.Background(), rand.New(rand.NewSource(1))))

			require.Len(t, cons.messages, 1)
			assert.Contains(t, cons.messages[0], "<Computer>"+tc.wantXML+"</Computer>")
			assert.Equal(t, tc.wantShort, gen.opts.Computer)
			assert.Equal(t, tc.wantShort, gen.static.Record()["host.name"])
			wantUsers, wantWorkgroup := tc.wantDomain, ""
			if tc.wantDomain == "WORKGROUP" {
				wantUsers, wantWorkgroup = tc.wantShort, "WORKGROUP"
			}
			assert.Equal(t, wantUsers, gen.opts.DomainName)
			assert.Equal(t, wantWorkgroup, gen.opts.Workgroup)
			assert.Equal(t, tc.wantDomain, gen.static.Record()["wel.domain"])
		})
	}
}

// TestRoleFollowsIdentity pins that an unset role takes the event pool of the
// host the generator lands on, so a DC emits DC events and a workstation
// workstation events; a set role always wins.
func TestRoleFollowsIdentity(t *testing.T) {
	host := func(role datagen.SystemRole) *datagen.SystemIdentity {
		return &datagen.SystemIdentity{Hostname: "H", Role: role, OSInfo: datagen.OSInfo{Type: datagen.OSWindows}}
	}
	cases := []struct {
		name string
		set  catalog.MachineRole
		id   *datagen.SystemIdentity
		want catalog.MachineRole
	}{
		{"dc host", "", host(datagen.RoleDC), catalog.RoleDC},
		{"server host", "", host(datagen.RoleServer), catalog.RoleMember},
		{"workstation host", "", host(datagen.RoleWorkstation), catalog.RoleWorkstation},
		{"no identity", "", nil, catalog.RoleMember},
		{"set role wins", catalog.RoleWorkstation, host(datagen.RoleDC), catalog.RoleWorkstation},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gen, err := New(Config{
				Logger:    zap.NewNop(),
				Workers:   1,
				Rate:      time.Second,
				Role:      tc.set,
				Usernames: []string{"test"},
				Consumer:  &mockConsumer{},
				Identity:  tc.id,
			})
			require.NoError(t, err)
			require.Equal(t, tc.want, gen.role)
			require.Equal(t, string(tc.want), gen.static.Record()["wel.role"])
		})
	}
}

// TestSingleLabelDomainWarns pins that a domain with no dot, such as a NetBIOS
// name from a config written for earlier releases, is still read as the DNS
// domain but logged at Warn, since <Computer> then ends in that bare label.
func TestSingleLabelDomainWarns(t *testing.T) {
	for _, tc := range []struct {
		domain string
		warns  bool
	}{{"CONTOSO", true}, {"contoso.local", false}, {"WORKGROUP", false}, {"", false}} {
		core, logs := observer.New(zap.WarnLevel)
		_, err := New(Config{
			Logger:    zap.New(core),
			Workers:   1,
			Rate:      time.Second,
			Domain:    tc.domain,
			Usernames: []string{"test"},
			Consumer:  &mockConsumer{},
		})
		require.NoError(t, err)
		assert.Equal(t, tc.warns, logs.Len() == 1, "domain %q", tc.domain)
	}
}

// flakyConsumer rejects its first failFirst calls, then accepts every one.
type flakyConsumer struct {
	mockConsumer
	failFirst int
	calls     int
}

func (f *flakyConsumer) ConsumeLogs(ctx context.Context, records []embed.LogRecord) error {
	f.mu.Lock()
	f.calls++
	failed := f.calls <= f.failFirst
	f.mu.Unlock()
	if failed {
		return errors.New("rejected")
	}
	return f.mockConsumer.ConsumeLogs(ctx, records)
}

// TestGeneratorFailedWriteReleasesPermit pins that a rejected write gives its
// permit back, so the count ends on delivered records.
func TestGeneratorFailedWriteReleasesPermit(t *testing.T) {
	consumer := &flakyConsumer{failFirst: 2}
	gen, err := New(Config{
		Logger:   zap.NewNop(),
		Workers:  1,
		Rate:     time.Millisecond,
		Computer: "TESTPC",
		Domain:   "CONTOSO",
		Role:     catalog.RoleWorkstation,
		Consumer: consumer,
	})
	require.NoError(t, err)
	tracker := count.NewTracker(3)
	gen.SetCountTracker(tracker)
	require.NoError(t, gen.Start(context.Background()))
	t.Cleanup(func() { _ = gen.Stop(context.Background()) })

	select {
	case <-tracker.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("count never completed")
	}
	require.Equal(t, 3, consumer.Count(), "every counted record was delivered")
}

// TestGeneratorRefusedWorkerWakesOnReset pins that a worker refused a permit
// waits for the tracker, then generates again once Reset is called.
func TestGeneratorRefusedWorkerWakesOnReset(t *testing.T) {
	consumer := &mockConsumer{}
	gen, err := New(Config{Logger: zap.NewNop(), Workers: 1, Rate: time.Millisecond, Computer: "TESTPC", Domain: "CONTOSO", Role: catalog.RoleWorkstation, Consumer: consumer})
	require.NoError(t, err)
	tracker := count.NewTracker(1)
	gen.SetCountTracker(tracker)
	require.NoError(t, gen.Start(context.Background()))
	t.Cleanup(func() { _ = gen.Stop(context.Background()) })
	counttest.WakesOnReset(t, tracker, func() int { return consumer.Count() })
}

// TestGeneratorRefusedWorkerStops pins that a worker refused a permit stops
// when the generator stops.
func TestGeneratorRefusedWorkerStops(t *testing.T) {
	consumer := &mockConsumer{}
	gen, err := New(Config{Logger: zap.NewNop(), Workers: 1, Rate: time.Millisecond, Computer: "TESTPC", Domain: "CONTOSO", Role: catalog.RoleWorkstation, Consumer: consumer})
	require.NoError(t, err)
	tracker := count.NewTracker(1)
	gen.SetCountTracker(tracker)
	require.NoError(t, gen.Start(context.Background()))
	counttest.StopsWhileRefused(t, tracker, func() int { return consumer.Count() }, gen.Stop)
}

// The daily uptime event counts from the launch, and from a reboot after that.
func TestUptimeCountsFromTheLaunchOrTheReboot(t *testing.T) {
	clock := clockwork.NewFakeClock()
	on := datagen.Endpoint{MachineID: "system/h"}
	launched := clock.Now().Add(-2 * time.Hour)
	rebooted := []condition.Effect{{Target: on, From: clock.Now().Add(-time.Hour), Until: clock.Now().Add(-10 * time.Minute), Absent: true}}
	elsewhere := []condition.Effect{{Target: datagen.Endpoint{MachineID: "system/other"}}}
	for want, tc := range map[string]struct {
		launched time.Time
		effects  []condition.Effect
	}{
		"7200": {launched, elsewhere},
		"600":  {launched, rebooted},
		"0":    {time.Time{}, elsewhere}, // the start of the generator
	} {
		g, err := New(Config{Logger: zap.NewNop(), Workers: 1, Rate: time.Second, Consumer: &mockConsumer{}, Launched: tc.launched,
			Hook: condition.NewSet(zap.NewNop(), clock, tc.effects).Hook(on)})
		require.NoError(t, err)
		events := g.registry.EventsForChannel("System")
		i := slices.IndexFunc(events, func(e *catalog.EventDefinition) bool { return e.EventID == 6013 })
		_, message := events[i].Generate(rand.New(rand.NewSource(1)), g.opts)
		require.Equal(t, "The system uptime is "+want+" seconds.", message)
	}
}

// The clock can be behind the launch that another instance tells of.
func TestAHostIsNeverUpForLessThanNothing(t *testing.T) {
	clock := clockwork.NewFakeClock()
	on := datagen.Endpoint{MachineID: "system/h"}
	hook := condition.NewSet(zap.NewNop(), clock, []condition.Effect{{Target: datagen.Endpoint{MachineID: "system/other"}}}).Hook(on)
	g, err := New(Config{Logger: zap.NewNop(), Workers: 1, Rate: time.Second, Consumer: &mockConsumer{}, Launched: clock.Now().Add(10 * time.Second), Hook: hook})
	require.NoError(t, err)
	require.Zero(t, g.opts.Uptime())
	clock.Advance(15 * time.Second)
	require.Equal(t, 5*time.Second, g.opts.Uptime())
}

// After a reboot, no event ends a session or a process from before it. The workers
// share what is open.
func TestARebootEndsSessionsAndProcesses(t *testing.T) {
	clock := clockwork.NewFakeClock()
	on := datagen.Endpoint{MachineID: "system/h"}
	reboot := condition.Effect{Target: on, From: clock.Now().Add(time.Hour), Until: clock.Now().Add(time.Hour + time.Minute), Absent: true}
	g, err := New(Config{Logger: zap.NewNop(), Workers: 1, Rate: time.Second, Consumer: &mockConsumer{},
		Hook: condition.NewSet(zap.NewNop(), clock, []condition.Effect{reboot}).Hook(on)})
	require.NoError(t, err)
	events := map[int]*catalog.EventDefinition{}
	for _, e := range g.registry.EventsForChannel("Security") {
		events[e.EventID] = e
	}
	// run returns what the workers began and ended, by the numbers of the events.
	run := func(seed int64, ids ...int) map[int][]string {
		var mu sync.Mutex
		var wg sync.WaitGroup
		seen := map[int][]string{}
		for worker := range int64(4) {
			wg.Go(func() {
				r := rand.New(rand.NewSource(seed + worker))
				for range 20 {
					for _, id := range ids {
						fields := map[string]string{}
						for _, f := range GenerateRecord(r, events[id], g.opts, 1).Data {
							fields[f.Name] = f.Value
						}
						what := fields["TargetLogonId"]
						if id == 4688 {
							what = fields["NewProcessId"] + fields["NewProcessName"]
						} else if id == 4689 {
							what = fields["ProcessId"] + fields["ProcessName"]
						}
						mu.Lock()
						seen[id] = append(seen[id], what)
						mu.Unlock()
					}
				}
			})
		}
		wg.Wait()
		return seen
	}
	before := run(1, 4624, 4688, 4624, 4688, 4634, 4689)
	require.Subset(t, before[4624], before[4634])
	require.Subset(t, before[4688], before[4689])

	clock.Advance(59 * time.Minute)
	later := run(10, 4634, 4689, 4624, 4688, 4624, 4688)
	require.Subset(t, append(later[4624], before[4624]...), later[4634], "nothing has happened yet")
	require.Subset(t, append(later[4688], before[4688]...), later[4689])

	clock.Advance(2 * time.Minute)
	after := run(20, 4634, 4647, 4689, 4624, 4688, 4624, 4634, 4689)
	old := slices.Concat(before[4624], before[4688], later[4624], later[4688])
	for _, what := range slices.Concat(after[4634], after[4647], after[4689]) {
		require.False(t, slices.Contains(old, what), "%s is from before the reboot", what)
	}
	ended := 0
	for _, id := range after[4634] {
		if slices.Contains(after[4624], id) {
			ended++
		}
	}
	require.NotZero(t, ended, "sessions from after the reboot still end")
}

// A host in no domain logs no event of a domain controller, whatever its role says.
func TestADomainControllerWithoutADomain(t *testing.T) {
	core, logs := observer.New(zap.WarnLevel)
	cfg := Config{
		Logger: zap.New(core), Workers: 1, Rate: time.Second, Consumer: &mockConsumer{},
		Role: catalog.RoleDC, Domain: "workgroup",
	}
	gen, err := New(cfg)
	require.NoError(t, err)
	require.NotContains(t, gen.channels, "Directory Service")
	require.NotContains(t, gen.channels, "DNS Server")
	require.Equal(t, 1, logs.FilterMessageSnippet("no domain").Len())

	cfg.Channels = []string{"Directory Service"}
	_, err = New(cfg)
	require.ErrorContains(t, err, `no events available for role "dc"`)

	cfg.Domain = "contoso.local"
	logs.TakeAll()
	gen, err = New(cfg)
	require.NoError(t, err)
	require.Equal(t, []string{"Directory Service"}, gen.channels)
	require.Zero(t, logs.Len(), "a domain controller with a domain is as it should be")
}

// The files and the PowerShell of Windows have the version of the host's release.
func TestEventsHaveTheVersionOfTheHost(t *testing.T) {
	server := datagen.OSInfo{Type: datagen.OSWindows, Name: "Microsoft Windows Server 2022", Version: "10.0.20348.2700", BuildID: "20348"}
	for name, tc := range map[string]struct {
		id   *datagen.SystemIdentity
		want string
	}{
		"windows server": {&datagen.SystemIdentity{Hostname: "H", OSInfo: server}, "20348.2700"},
		"enablement":     {&datagen.SystemIdentity{Hostname: "H", OSInfo: datagen.OSInfo{Type: datagen.OSWindows, Name: "Microsoft Windows 11 Pro", Version: "10.0.26200.9711", BuildID: "26200"}}, "26100.9711"},
		"no identity":    {nil, "19041.1"},
		"another OS":     {&datagen.SystemIdentity{Hostname: "h", OSInfo: datagen.OSInfo{Type: datagen.OSLinux, Version: "12"}}, "19041.1"},
	} {
		t.Run(name, func(t *testing.T) {
			gen, err := New(Config{
				Logger: zap.NewNop(), Workers: 1, Rate: time.Second, Usernames: []string{"test"}, Consumer: &mockConsumer{}, Identity: tc.id,
			})
			require.NoError(t, err)
			r := rand.New(rand.NewSource(1))
			seen := map[string]int{}
			for _, events := range [][]*catalog.EventDefinition{
				catalog.DefaultRegistry(catalog.RoleDC).EventsForChannel("Application"),
				catalog.DefaultRegistry(catalog.RoleDC).EventsForChannel("Microsoft-Windows-Sysmon/Operational"),
				catalog.DefaultRegistry(catalog.RoleDC).EventsForChannel("Microsoft-Windows-PowerShell/Operational"),
			} {
				require.NotEmpty(t, events)
				for _, e := range events {
					data, message := e.Generate(r, gen.optsUnder(gen.static.Record()))
					for _, v := range regexp.MustCompile(`\b(10\.0|5\.1)\.\d+\.\d+`).FindAllString(fmt.Sprint(data)+message, -1) {
						seen[v]++
					}
				}
			}
			require.Equal(t, map[string]int{"10.0." + tc.want: 5, "5.1." + tc.want: 2}, seen)
		})
	}
}

// recordConsumer keeps whole records.
type recordConsumer struct{ records []embed.LogRecord }

func (c *recordConsumer) ConsumeLogs(_ context.Context, records []embed.LogRecord) error {
	c.records = append(c.records, records...)
	return nil
}

// After a patch, the event itself has the new version from the first moment on, as the
// resource of the same record does.
func TestEventsFollowAPatchOfTheHost(t *testing.T) {
	const old, patched = "10.0.20348.5499", "10.0.20348.5622"
	clock := clockwork.NewFakeClock()
	down, back := clock.Now().Add(time.Hour), clock.Now().Add(time.Hour+5*time.Minute)
	on := datagen.Endpoint{MachineID: "system/h"}
	for name, tc := range map[string]struct {
		os                    datagen.OSInfo
		to                    string
		eventOld, eventNew    string
		resourceOld, resource string
	}{
		"windows":    {datagen.OSInfo{Type: datagen.OSWindows, Version: old}, patched, old, patched, old, patched},
		"enablement": {datagen.OSInfo{Type: datagen.OSWindows, Version: "10.0.26200.9457"}, "10.0.26200.9711", "10.0.26100.9457", "10.0.26100.9711", "10.0.26200.9457", "10.0.26200.9711"},
		"another OS": {datagen.OSInfo{Type: datagen.OSLinux, Version: "12"}, "13", "10.0.19041.1", "10.0.19041.1", "12", "13"},
	} {
		t.Run(name, func(t *testing.T) {
			clock := clockwork.NewFakeClockAt(clock.Now())
			set := condition.NewSet(zap.NewNop(), clock, []condition.Effect{
				{Target: on, From: down, Until: back, Absent: true},
				{Target: on, From: back, Attributes: map[string]string{"os.version": tc.to}},
			})
			consumer := &recordConsumer{}
			gen, err := New(Config{
				Logger: zap.NewNop(), Workers: 1, Rate: time.Second, Usernames: []string{"test"}, Consumer: consumer,
				Channels: []string{"Application", "Microsoft-Windows-Sysmon/Operational", "Microsoft-Windows-PowerShell/Operational"},
				Identity: &datagen.SystemIdentity{Hostname: "H", OSInfo: tc.os}, Hook: set.Hook(on),
			})
			require.NoError(t, err)
			r := rand.New(rand.NewSource(1))
			check := func(event, resource string) {
				t.Helper()
				consumer.records = nil
				seen := map[string]bool{}
				for range 500 {
					require.NoError(t, gen.generateAndWrite(t.Context(), r))
				}
				for _, record := range consumer.records {
					require.Equal(t, resource, record.Metadata.Resource["os.version"])
					for _, v := range regexp.MustCompile(`\b(10\.0|5\.1)\.(20348|19041|26\d00)\.\d+`).FindAllString(record.Message, -1) {
						seen[v] = true
					}
				}
				require.Equal(t, map[string]bool{event: true, "5.1." + strings.TrimPrefix(event, "10.0."): true}, seen)
			}
			check(tc.eventOld, tc.resourceOld)
			clock.Advance(back.Sub(clock.Now()) - 1)
			check(tc.eventOld, tc.resourceOld)
			clock.Advance(1) // the reboot is over
			check(tc.eventNew, tc.resource)
			clock.Advance(time.Hour)
			check(tc.eventNew, tc.resource)
		})
	}
}
