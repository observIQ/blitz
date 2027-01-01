package datagen

import (
	"fmt"
	"time"
)

// MachineClock describes how one machine's clock behaves: which clock it is
// synchronized to, how often, and how far it strays in between. A
// TimeCoordinator turns it into a reading.
//
// Every value is an integer and so is the arithmetic on them, because
// floating-point results may differ between architectures and every process
// that shares an environment has to read the same time.
type MachineClock struct {
	// Upstream is the hostname of the TimeServer or system the machine
	// synchronizes to. Empty for stratum 1, which follows a reference clock.
	Upstream string
	// Stratum is the machine's distance from a reference clock: 1 for a server
	// attached to one, otherwise its upstream's stratum plus 1.
	Stratum int
	// PollSeconds is the time between two synchronizations.
	PollSeconds int
	// OffsetMicros is the constant part of the error each synchronization
	// leaves, as an asymmetric network path causes.
	OffsetMicros int
	// JitterMicros is the RMS of the random part of that error.
	JitterMicros int
	// DriftPPB is how fast the clock gains (or loses, when negative) between
	// synchronizations, in parts per billion: the frequency error left after
	// the time daemon's own correction.
	DriftPPB int
	// StepMicros is the largest error the machine corrects gradually. It jumps
	// to the right time to correct a larger one. 0 means it never jumps.
	StepMicros int
	// Seed drives the random part of each synchronization, and when in the poll
	// interval the machine synchronizes.
	Seed int64
}

// TimeServer is an NTP server that the environment's machines synchronize to,
// directly or through a domain controller. It emits no telemetry of its own.
type TimeServer struct {
	Hostname string
	Clock    *MachineClock
}

// Limits on a clock's values. They are far outside what a real machine shows,
// and keep the arithmetic within 64 bits.
const (
	maxStratum     = 15            // 16 means unsynchronized in NTP
	maxPollSeconds = 1 << 17       // NTP's largest poll interval, 36 hours
	maxDriftPPB    = 500_000       // NTP's frequency tolerance, 500 ppm
	maxErrorMicros = 1_000_000_000 // NTP's panic threshold, 1000 seconds
)

// slewPPM is how fast a clock corrects itself when it does not step, the rate
// Unix kernels allow NTP.
const slewPPM = 500

// TimeCoordinator tells what each machine's clock reads at a given instant.
//
// A reading depends only on the environment and the instant. Processes that
// share an environment therefore agree on every clock without exchanging
// anything, in any order of calls. It is safe for concurrent use.
type TimeCoordinator struct {
	// upstreams holds a copy of each clock another can synchronize to, by
	// hostname. Never written after NewTimeCoordinator.
	upstreams map[string]MachineClock
}

// NewTimeCoordinator returns the TimeCoordinator of env. It fails when a clock
// holds an impossible value, or synchronizes to a machine that env does not
// have or whose stratum is not one less than its own.
func NewTimeCoordinator(env *Environment) (*TimeCoordinator, error) {
	c := &TimeCoordinator{upstreams: map[string]MachineClock{}}
	// The first clock wins a name held twice.
	add := func(name string, clock *MachineClock) {
		if _, taken := c.upstreams[name]; !taken && clock != nil {
			c.upstreams[name] = *clock
		}
	}
	for _, s := range env.TimeServers {
		add(s.Hostname, s.Clock)
	}
	for _, s := range env.Systems {
		add(s.Hostname, s.Clock)
	}

	for _, s := range env.TimeServers {
		if err := c.validate(s.Clock); err != nil {
			return nil, fmt.Errorf("clock of time_server/%s: %w", s.Hostname, err)
		}
	}
	for _, m := range env.Machines() {
		if err := c.validate(*m.clock()); err != nil {
			return nil, fmt.Errorf("clock of %s: %w", m.ID, err)
		}
	}
	return c, nil
}

// validate checks m. A stratum one above the upstream's also rules out clocks
// that follow each other in a circle.
func (c *TimeCoordinator) validate(m *MachineClock) error {
	if m == nil {
		return nil
	}
	upstream := 0 // a reference clock
	if m.Upstream != "" {
		up, ok := c.upstreams[m.Upstream]
		if !ok {
			return fmt.Errorf("upstream %q is not a time server or system with a clock in this environment", m.Upstream)
		}
		upstream = up.Stratum
	}
	switch {
	case m.Stratum != upstream+1 || m.Stratum > maxStratum:
		return fmt.Errorf("stratum is %d, want one more than the upstream's %d and at most %d", m.Stratum, upstream, maxStratum)
	case m.PollSeconds < 1 || m.PollSeconds > maxPollSeconds:
		return fmt.Errorf("poll interval of %d s is not within 1 to %d", m.PollSeconds, maxPollSeconds)
	case m.OffsetMicros < -maxErrorMicros || m.OffsetMicros > maxErrorMicros:
		return fmt.Errorf("offset of %d us is beyond %d", m.OffsetMicros, maxErrorMicros)
	case m.JitterMicros < 0 || m.JitterMicros > maxErrorMicros:
		return fmt.Errorf("jitter of %d us is not within 0 to %d", m.JitterMicros, maxErrorMicros)
	case m.DriftPPB < -maxDriftPPB || m.DriftPPB > maxDriftPPB:
		return fmt.Errorf("drift of %d ppb is beyond %d", m.DriftPPB, maxDriftPPB)
	case m.StepMicros < 0 || m.StepMicros > maxErrorMicros:
		return fmt.Errorf("step threshold of %d us is not within 0 to %d", m.StepMicros, maxErrorMicros)
	}
	return nil
}

// Now returns what clock reads at the instant at. A nil clock is always right.
func (c *TimeCoordinator) Now(clock *MachineClock, at time.Time) time.Time {
	return at.Add(c.Offset(clock, at))
}

// Offset returns how far clock is ahead of the true time at the instant at, or
// behind it when negative. A nil clock is always right. clock must belong to
// the coordinator's environment.
func (c *TimeCoordinator) Offset(clock *MachineClock, at time.Time) time.Duration {
	if clock == nil || clock.PollSeconds < 1 {
		return 0
	}
	return time.Duration(c.offset(clock, at.Unix(), int64(at.Nanosecond())))
}

// offset is Offset in nanoseconds, at sec seconds and nsec nanoseconds after
// the Unix epoch.
//
// The clock drifts from the error its last synchronization left. What it was
// off by just before that synchronization, it corrects at a constant rate, or
// at once when that is more than it corrects gradually.
//
// It takes two of the upstream's readings, so the cost doubles with each
// stratum: about 0.5 us at stratum 4, the highest that GenerateEnvironment
// gives, and 1 ms at 15, the highest allowed.
func (c *TimeCoordinator) offset(m *MachineClock, sec, nsec int64) int64 {
	poll := int64(m.PollSeconds)
	sync := floorDiv(sec-m.phase(), poll)
	elapsed := (sec-m.phase()-sync*poll)*1_000_000 + nsec/1000 // microseconds

	target := c.syncError(m, sync)
	correction := c.syncError(m, sync-1) + m.drift(poll*1_000_000) - target
	if m.StepMicros > 0 && absInt64(correction) > int64(m.StepMicros)*1000 {
		correction = 0
	}
	return target + m.drift(elapsed) + remaining(correction, elapsed, poll)
}

// syncError is the error in nanoseconds that m is left with after its
// synchronization number sync: its upstream's error at that moment, and its own.
func (c *TimeCoordinator) syncError(m *MachineClock, sync int64) int64 {
	e := int64(m.OffsetMicros)*1000 + m.jitter(sync)
	if m.Upstream == "" {
		return e // a reference clock, although a server can lack a name too
	}
	if up, ok := c.upstreams[m.Upstream]; ok {
		e += c.offset(&up, sync*int64(m.PollSeconds)+m.phase(), 0)
	}
	return e
}

// remaining is what is left of a gradual correction after elapsed
// microseconds. One too large to finish at slewPPM goes as fast as it takes to
// finish by the next synchronization, poll seconds after the last.
func remaining(correction, elapsed, poll int64) int64 {
	size := absInt64(correction)
	rate := max(slewPPM, size/(poll*1000)+1) // 1 ppm for 1 s is 1000 ns
	left := max(0, size-elapsed*rate/1000)
	if correction < 0 {
		return -left
	}
	return left
}

// drift is what m gains in elapsed microseconds, in nanoseconds.
func (m *MachineClock) drift(elapsed int64) int64 {
	return elapsed * int64(m.DriftPPB) / 1_000_000
}

// phase is when m synchronizes, in seconds after a multiple of its poll
// interval, so that machines do not all do it at once.
func (m *MachineClock) phase() int64 {
	return int64(mix64(uint64(m.Seed)) % uint64(m.PollSeconds)) // #nosec G115 -- a hash, then less than PollSeconds
}

// jitter is the random part, in nanoseconds, of the error that synchronization
// number sync leaves. The sum of four 16-bit draws is close to normally
// distributed, but never more than 3.47 times its RMS from zero.
func (m *MachineClock) jitter(sync int64) int64 {
	h := mix64(uint64(m.Seed) ^ mix64(uint64(sync)))             // #nosec G115 -- any 64 bits make a hash
	sum := int64(h&0xffff + h>>16&0xffff + h>>32&0xffff + h>>48) // #nosec G115 -- at most 4*65535
	const (
		mean = 2 * 65535
		// The sum's RMS around its mean is 65535/sqrt(3), so this is 1000 (for
		// nanoseconds) times sqrt(3).
		scale = 1732
	)
	return int64(m.JitterMicros) * (sum - mean) * scale / 65535
}

// mix64 is the SplitMix64 generator's step, a hash of x.
func mix64(x uint64) uint64 {
	x += 0x9e3779b97f4a7c15
	x = (x ^ x>>30) * 0xbf58476d1ce4e5b9
	x = (x ^ x>>27) * 0x94d049bb133111eb
	return x ^ x>>31
}

// floorDiv is a/b rounded down, for a positive b.
func floorDiv(a, b int64) int64 {
	q := a / b
	if a%b < 0 {
		q--
	}
	return q
}

func absInt64(v int64) int64 { return max(v, -v) }

// clock returns where the machine holds its clock. A new kind of machine needs
// a Clock field and a case here.
func (m Machine) clock() **MachineClock {
	switch id := m.Identity.(type) {
	case *SystemIdentity:
		return &id.Clock
	case *StorageSystemIdentity:
		return &id.Clock
	case *NetworkSystemIdentity:
		return &id.Clock
	case *ObjectStoreIdentity:
		return &id.Clock
	case *BackupApplianceIdentity:
		return &id.Clock
	case *HCINodeIdentity:
		return &id.Clock
	case *MainframeIdentity:
		return &id.Clock
	case *EdgeGatewayIdentity:
		return &id.Clock
	}
	// Safety net: a kind without a case keeps perfect time, and
	// TestEveryMachineIsInTheHierarchy fails.
	return new(*MachineClock)
}

// clockKind is the range a kind of machine's clock values are drawn from.
type clockKind struct {
	minPoll, maxPoll     int // powers of 2, in seconds
	maxOffset            int // microseconds, either way
	minJitter, maxJitter int // microseconds
	maxDrift             int // parts per billion, either way
	step                 int // microseconds
}

var (
	// referenceClock is a server attached to a satellite receiver.
	referenceClock = clockKind{4, 4, 5, 1, 5, 100, 128_000}
	// ntpClock is a host on a local network running ntpd.
	ntpClock = clockKind{6, 10, 300, 20, 150, 1000, 128_000}
	// chronyClock is ntpClock on Linux, where chrony steps only at startup.
	chronyClock = clockKind{6, 10, 300, 20, 150, 1000, 0}
	// applianceClock is an embedded NTP client with a cheaper oscillator.
	applianceClock = clockKind{6, 10, 500, 50, 500, 5000, 128_000}
	// The poll intervals and step thresholds are the Windows Time service's
	// defaults for the machine's part in the domain.
	domainControllerClock = clockKind{6, 10, 1000, 100, 1000, 5000, 300_000_000}
	domainMemberClock     = clockKind{10, 15, 2000, 200, 2000, 5000, 300_000_000}
	workgroupClock        = clockKind{10, 15, 2000, 200, 2000, 5000, 1_000_000}
)

// upstreamClock is a clock others may synchronize to.
type upstreamClock struct {
	name    string
	stratum int
}

// assignClocks gives env its time servers and every machine its clock.
//
// Two servers follow a reference clock and two more follow those. As in an
// Active Directory domain, the first Windows domain controller holds the PDC
// emulator role and follows an outside server, the other ones follow it, and
// Windows members follow any controller. Every other machine, Samba controllers
// too, follows a stratum 2 server.
func assignClocks(env *Environment, seed int64) {
	draw := func(id string, kind clockKind, upstreams []upstreamClock) *MachineClock {
		// Each machine has its own RNG, so a machine more or less in the fleet
		// does not change the clocks of the others.
		r := seededRNG(seed, id)
		up := upstreams[r.Intn(len(upstreams))] // #nosec G404
		return &MachineClock{
			Upstream:     up.name,
			Stratum:      up.stratum + 1,
			PollSeconds:  1 << randRange(r, kind.minPoll, kind.maxPoll),
			OffsetMicros: randRange(r, -kind.maxOffset, kind.maxOffset),
			JitterMicros: randRange(r, kind.minJitter, kind.maxJitter),
			DriftPPB:     randRange(r, -kind.maxDrift, kind.maxDrift),
			StepMicros:   kind.step,
			Seed:         r.Int63(), // #nosec G404
		}
	}

	addServers := func(count int, kind clockKind, upstreams []upstreamClock) []upstreamClock {
		var added []upstreamClock
		for range count {
			name := fmt.Sprintf("ntp-%02d", len(env.TimeServers)+1)
			clock := draw("time_server/"+name, kind, upstreams)
			env.TimeServers = append(env.TimeServers, &TimeServer{Hostname: name, Clock: clock})
			added = append(added, upstreamClock{name, clock.Stratum})
		}
		return added
	}
	if len(env.TimeServers) == 0 {
		addServers(2, ntpClock, addServers(2, referenceClock, []upstreamClock{{}}))
	}
	var servers []upstreamClock
	for _, s := range env.TimeServers {
		servers = append(servers, upstreamClock{s.Hostname, s.Clock.Stratum})
	}
	primaries, secondaries := servers[:2], servers[2:]

	machines := env.Machines()
	var controllers []upstreamClock
	for _, m := range machines {
		s, ok := m.Identity.(*SystemIdentity)
		if !ok || s.Role != RoleDC {
			continue
		}
		kind, upstreams := domainControllerClock, primaries
		switch {
		case s.OSInfo.Type == OSLinux: // Samba leaves the time to chrony
			kind, upstreams = chronyClock, secondaries
		case len(controllers) > 0:
			upstreams = controllers[:1]
		}
		if s.Clock == nil {
			s.Clock = draw(m.ID, kind, upstreams)
		}
		controllers = append(controllers, upstreamClock{s.Hostname, s.Clock.Stratum})
	}
	for _, m := range machines {
		clock := m.clock()
		if *clock != nil {
			continue // a domain controller, or there before
		}
		kind, upstreams := applianceClock, secondaries
		var os OSType // empty for an appliance
		switch id := m.Identity.(type) {
		case *SystemIdentity:
			os = id.OSInfo.Type
			if os == OSWindows && id.Domain != "" && len(controllers) > 0 {
				upstreams = controllers
			}
		case *HCINodeIdentity:
			os = id.Hypervisor.Type
		}
		switch {
		case os == "":
		case os == OSWindows && len(controllers) > 0:
			kind = domainMemberClock
		case os == OSWindows:
			kind = workgroupClock
		case os == OSLinux || hypervisorHostLinux[os]:
			kind = chronyClock
		default:
			kind = ntpClock
		}
		*clock = draw(m.ID, kind, upstreams)
	}
}
