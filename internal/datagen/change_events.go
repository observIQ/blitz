package datagen

import (
	"errors"
	"fmt"
	"maps"
	"math/rand"
	"slices"
	"strconv"
	"strings"
	"time"
)

// ChangeKind is what kind of change an event is. The set is open: a reader
// follows an event of a kind it does not know by the event's other fields.
type ChangeKind string

// The kinds of change.
const (
	// ChangeDeploy is a new release of the user's own program.
	ChangeDeploy ChangeKind = "deploy"
	// ChangeConfig is a new configuration.
	ChangeConfig ChangeKind = "config_change"
	// ChangePatch is a later release of the operating system, with a reboot.
	ChangePatch ChangeKind = "patch"
	// ChangeUpgrade is a later release of an installed product.
	ChangeUpgrade ChangeKind = "upgrade"
	// ChangeScaleIn takes a member out of a load balancer's pool, and
	// ChangeScaleOut puts it back.
	ChangeScaleIn  ChangeKind = "scale_in"
	ChangeScaleOut ChangeKind = "scale_out"
	// ChangeIncident is a time of errors and slowness, or a crash.
	ChangeIncident ChangeKind = "incident"
	// ChangeCredentialRotation replaces the password of the account that software runs as.
	ChangeCredentialRotation ChangeKind = "credential_rotation" // #nosec G101 -- the name of a kind of event
	// ChangeCertificateRenewal replaces a certificate that software serves.
	ChangeCertificateRenewal ChangeKind = "certificate_renewal"
)

// ChangeEvent is a change to a machine, or to software on it, and what is
// different about its telemetry from then on.
type ChangeEvent struct {
	Time   time.Time
	Kind   ChangeKind
	Target Endpoint
	// Subject is what changed: the program or product, the operating system, the
	// load balancer's pool, the Credential.ID, or the name on the certificate.
	Subject string
	// From and To are its versions, or the sizes of the pool. Empty when the
	// change has none.
	From, To string
	// OS is the operating system after a patch.
	OS *OSInfo

	// Outage is how long the target is down, starting at Time.
	Outage time.Duration
	// The next three hold for Lasts from the end of the outage on, or for good
	// when Lasts is zero. A zero Rate or Latency means unchanged.
	Lasts      time.Duration
	Rate       float64 // factor on how often records come
	ErrorShare float64 // of the records, from 0 to 1, on top of the usual errors
	Latency    float64 // factor on how long things take

	// Peers take over the target's work during the outage. PeerRate is the factor
	// on how often records come from each of them meanwhile.
	Peers    []Endpoint
	PeerRate float64
}

// End is when the outage is over.
func (c *ChangeEvent) End() time.Time { return c.Time.Add(c.Outage) }

// UserProgram is one of the user's own programs. The same one runs on every
// system that has the runtime.
type UserProgram struct {
	Runtime string // the ApplicationIdentity.Name of what it runs in
	Name    string
	Version string
}

// ChangeOpts sets the scale of the change events. The zero value turns them off.
type ChangeOpts struct {
	// Duration is the time in which all of them happen, from
	// EnvironmentOpts.Now on.
	Duration time.Duration
	// Period is the time they would take in a real fleet. An event that is due
	// halfway through Period happens halfway through Duration.
	Period time.Duration
}

const (
	oneDay  = 24 * time.Hour
	oneWeek = 7 * oneDay

	// maxOutageShare bounds an outage, which is not compressed like the time
	// between events, to 1/40 of the duration.
	maxOutageShare = 40
	// minOutage lets a generator that sends every second miss at least one
	// record, even with the jitter of its interval.
	minOutage = 3 * time.Second
	// maxWaves is how often one kind of change can reach the same machines. More
	// of them would leave no time in between.
	maxWaves = 8
)

// programNames are what the user's own programs are called.
var programNames = []string{
	"api-gateway", "auth-service", "payment-service", "user-service",
	"search-service", "order-service", "inventory-service", "notification-service",
}

// deployRuntimes run the user's own programs. One program runs on every server
// that has the runtime.
var deployRuntimes = []string{appIIS, appDotNET, AppNodeJS, AppOpenJDK, appIBMJava}

// configurable is the software whose configuration changes, because a generator
// can show it. Runtimes stand for the program in them.
var configurable = append([]string{AppNginx, AppApacheHTTPServer, AppPostgreSQL}, deployRuntimes...)

// rolloutTiers are in the order that a change reaches them.
var rolloutTiers = []DeploymentTier{TierDev, TierTest, TierStaging, TierProd}

// window is when a machine is down, as offsets from the start.
type window struct{ from, to time.Duration }

// standInGroup is machines of which some have to stay up at any time.
type standInGroup struct {
	limit      int  // how many can be down at once
	backToBack bool // the next one can go down as soon as the last one is up
	// windows is in order of the ends, and starts in order of time, since a pool can
	// have thousands of members, each with a few.
	windows []window
	starts  []time.Duration
}

// busy returns how many are down at some time between from and to.
func (g *standInGroup) busy(from, to time.Duration) int {
	began, _ := slices.BinarySearch(g.starts, to)
	return began - g.over(from) // what is over by from has begun before to
}

// over returns how many windows are over at a time.
func (g *standInGroup) over(at time.Duration) int {
	n, _ := slices.BinarySearchFunc(g.windows, at, func(w window, at time.Duration) int {
		if w.to <= at {
			return -1
		}
		return 1
	})
	return n
}

// free returns when the first of those that busy counts is up again.
func (g *standInGroup) free(from, to time.Duration) time.Duration {
	left := g.windows[g.over(from):]
	return left[slices.IndexFunc(left, func(w window) bool { return w.from < to })].to
}

func (g *standInGroup) add(w window) {
	g.windows = slices.Insert(g.windows, g.over(w.to), w)
	i, _ := slices.BinarySearch(g.starts, w.from)
	g.starts = slices.Insert(g.starts, i, w.from)
}

// changePlanner plans the events. It works in offsets from the start, in the
// compressed time that they happen in.
type changePlanner struct {
	env      *Environment
	now      time.Time
	opts     ChangeOpts
	seed     int64
	machines []Machine
	groups   map[string][]*standInGroup // by Machine.ID
	standby  map[string]bool
}

// assignChangeEvents fills env.ChangeEvents, once everything else is there.
func assignChangeEvents(env *Environment, seed int64, now time.Time, opts ChangeOpts) {
	if opts.Duration <= 0 {
		return
	}
	opts.Period = max(opts.Period, opts.Duration)
	p := &changePlanner{env: env, now: now, opts: opts, seed: seed, machines: env.Machines(), groups: map[string][]*standInGroup{}, standby: map[string]bool{}}
	p.findAlternatives()
	// Those with a date of their own come first, so the others make way.
	p.certificates()
	p.credentials()
	p.patches()
	p.upgrades()
	p.deploys()
	p.incidents()
	p.configs()
	p.scaling()
	slices.SortStableFunc(env.ChangeEvents, func(a, b *ChangeEvent) int { return a.Time.Compare(b.Time) })
}

// findAlternatives reads from the relationships which machines stand in for each
// other. A machine is also a group of its own, so it has one outage at a time.
func (p *changePlanner) findAlternatives() {
	join := func(limit int, ids ...string) {
		g := &standInGroup{limit: limit}
		for _, id := range ids {
			p.groups[id] = append(p.groups[id], g)
		}
	}
	for _, m := range p.machines {
		join(1, m.ID)
	}
	type key struct {
		from        Endpoint
		requirement string
	}
	var order []key
	members := map[key][]string{}
	for _, r := range p.env.Relationships {
		switch r.Type {
		case ReplicatesTo:
			join(1, r.From.MachineID, r.To.MachineID)
			p.standby[r.To.MachineID] = true
		case DependsOn:
			k := key{r.From, r.Requirement}
			if members[k] == nil {
				order = append(order, k)
			}
			members[k] = append(members[k], r.To.MachineID)
		}
	}
	for _, k := range order {
		if n := len(members[k]); n > 1 {
			join(n/2, members[k]...)
		}
	}
}

func (p *changePlanner) rng(purpose string) *rand.Rand { return seededRNG(p.seed, purpose) }

// compress is how long d of the period takes.
func (p *changePlanner) compress(d time.Duration) time.Duration {
	return time.Duration(float64(d) * float64(p.opts.Duration) / float64(p.opts.Period))
}

// outage is how long something that is down for d in a real fleet is down here.
// It is real time unless that takes too much of the duration.
func (p *changePlanner) outage(d time.Duration) time.Duration {
	d = min(d, p.opts.Duration/maxOutageShare)
	return max(d, min(minOutage, p.opts.Duration/4)).Truncate(time.Millisecond)
}

// lasting is outage for a time of errors, which can take longer.
func (p *changePlanner) lasting(d time.Duration) time.Duration {
	return max(min(d, p.opts.Duration/10), 2*p.outage(0)).Truncate(time.Millisecond)
}

// between is a random time from low to high.
func between(r *rand.Rand, low, high time.Duration) time.Duration {
	return low + time.Duration(r.Int63n(int64(high-low)+1)) // #nosec G404
}

// times spreads what happens once in every interval over the period. It leaves
// room at the end for the last one to reach every tier, and returns at least one
// time however short the period is.
func (p *changePlanner) times(r *rand.Rand, every time.Duration) []time.Duration {
	n := int(min(max(1, p.opts.Period/every), maxWaves))
	out := make([]time.Duration, n)
	for i := range out {
		out[i] = time.Duration(float64(p.opts.Duration) * 0.8 * (float64(i) + 0.1 + float64(0.8*r.Float64())) / float64(n)) // #nosec G404 -- converted so that no architecture fuses the product with the sum
	}
	return out
}

// place finds the first moment from at on when the target can be down for the
// given time, while enough of its alternatives are up. It returns false when
// that is not within the duration. The last argument has more groups to respect,
// which are not among those of the machine.
func (p *changePlanner) place(id string, at, outage time.Duration, also ...*standInGroup) (time.Duration, bool) {
	groups := slices.Concat(p.groups[id], also)
	for {
		if at < 0 || at+outage > p.opts.Duration {
			return 0, false
		}
		later := at
		for _, g := range groups {
			if g.busy(at, at+outage) >= g.limit {
				later = max(later, g.free(at, at+outage))
			}
		}
		if later == at {
			break
		}
		at = later
	}
	for _, g := range groups {
		w := window{at, at + outage}
		if !g.backToBack {
			w.to += outage / 2 // it is up for a while before the next one goes down
		}
		g.add(w)
	}
	return at, true
}

// add places the event and adds it. It returns when its outage is over. The
// last argument is that of place.
func (p *changePlanner) add(e ChangeEvent, at time.Duration, also ...*standInGroup) (time.Duration, bool) {
	if e.Outage > 0 {
		var ok bool
		if at, ok = p.place(e.Target.MachineID, at, e.Outage, also...); !ok {
			return 0, false
		}
	} else if at >= p.opts.Duration {
		return 0, false
	}
	at = at.Truncate(time.Millisecond)
	e.Time = p.now.Add(at)
	p.env.ChangeEvents = append(p.env.ChangeEvents, &e)
	return at + e.Outage, true
}

// target is a system and what changes on it.
type target struct {
	Endpoint
	system *SystemIdentity
}

// version is the installed version of the target's application.
func (t target) version() string {
	for _, a := range t.system.Applications {
		if a.Name == t.Software {
			return a.Version
		}
	}
	return ""
}

// rollOut brings a change to the targets, tier by tier with production last, and
// to a quarter of a tier at a time. change returns nil for a target that it does
// not concern. A roll-out that runs out of time stops, and leaves the rest as it
// was. It returns when it is done, or false when it ran out of time.
func (p *changePlanner) rollOut(at time.Duration, targets []target, change func(target) *ChangeEvent) (time.Duration, bool) {
	nextTier, nextBatch := p.compress(min(oneDay, p.opts.Period/30)), p.compress(min(time.Hour, p.opts.Period/200))
	for _, tier := range rolloutTiers {
		var members []target
		for _, t := range targets {
			if t.system.Tier == tier {
				members = append(members, t)
			}
		}
		if len(members) == 0 {
			continue
		}
		// Standbys go first, so a bad change does not reach the primary.
		slices.SortStableFunc(members, func(a, b target) int {
			switch x, y := p.standby[a.MachineID], p.standby[b.MachineID]; {
			case x == y:
				return 0
			case x:
				return -1
			default:
				return 1
			}
		})
		over := at
		for batch := range slices.Chunk(members, (len(members)+3)/4) {
			start := over
			for _, t := range batch {
				e := change(t)
				if e == nil {
					continue
				}
				end, ok := p.add(*e, start)
				if !ok {
					return 0, false
				}
				over = max(over, end+nextBatch)
			}
		}
		at = over + nextTier
	}
	return at, true
}

// releases rolls out one release after another. The next one waits until the one
// before it is everywhere, so versions never go back.
func (p *changePlanner) releases(at []time.Duration, targets []target, next func() func(target) *ChangeEvent) {
	var done time.Duration
	ok := true
	for _, start := range at {
		if done, ok = p.rollOut(max(start, done), targets, next()); !ok {
			return
		}
	}
}

// serversWith lists the servers that run an application.
func (p *changePlanner) serversWith(app string) []target {
	var out []target
	for _, m := range p.machines {
		if s := server(m); s != nil && s.runs(app) {
			out = append(out, target{Endpoint{m.ID, app}, s})
		}
	}
	return out
}

// certificates renews those of web servers. An object store takes a new one while it
// runs, and so does the Kerberos service, which watches the certificate store.
func (p *changePlanner) certificates() {
	for _, c := range p.env.Certificates {
		due := c.Cert.ValidTo.Sub(p.now)
		if c.Application == "" || due < 0 || due >= p.opts.Period {
			continue
		}
		p.add(ChangeEvent{
			Kind: ChangeCertificateRenewal, Target: Endpoint{c.MachineID, c.Application},
			Subject: c.Cert.SubjectCN, Outage: p.outage(10 * time.Second),
		}, p.compress(due))
	}
}

// credentials rotates the passwords of domain users that software runs as, which
// someone has to type in on each machine. Active Directory replaces those of
// computers and of group managed accounts by itself, and nothing notices.
func (p *changePlanner) credentials() {
	r := p.rng("credentials")
	accounts := map[string]*ServiceAccount{}
	for _, a := range p.env.ServiceAccounts {
		if a.Kind == ServiceAccountDomainUser {
			accounts[a.Name] = a
		}
	}
	for _, c := range p.env.Credentials {
		account, due := accounts[c.Account], c.DueAt.Sub(p.now)
		if c.Kind != CredentialServiceAccountPassword || account == nil || due < 0 || due >= p.opts.Period {
			continue
		}
		for _, host := range account.Hosts {
			for _, software := range slices.Concat(account.Applications, account.Services) {
				p.add(ChangeEvent{
					Kind: ChangeCredentialRotation, Target: Endpoint{systemID(host), software}, Subject: c.ID,
					Lasts: p.lasting(between(r, 10*time.Minute, time.Hour)), ErrorShare: 0.3,
				}, p.compress(due))
			}
		}
	}
}

func (p *changePlanner) patches() {
	r := p.rng("patches")
	var names []string
	byName := map[string][]target{}
	current := map[string]OSInfo{}
	for _, m := range p.machines {
		if s, ok := m.Identity.(*SystemIdentity); ok {
			if byName[s.OSInfo.Name] == nil {
				names = append(names, s.OSInfo.Name)
			}
			byName[s.OSInfo.Name] = append(byName[s.OSInfo.Name], target{Endpoint{MachineID: m.ID}, s})
			current[m.ID] = s.OSInfo
		}
	}
	for _, name := range names {
		p.releases(p.times(r, 30*oneDay), byName[name], func() func(target) *ChangeEvent {
			reboot := p.outage(between(r, 2*time.Minute, 10*time.Minute))
			return func(t target) *ChangeEvent {
				from := current[t.MachineID]
				to, ok := nextOSRelease(from)
				if !ok {
					return nil
				}
				current[t.MachineID] = to
				e := &ChangeEvent{Kind: ChangePatch, Target: t.Endpoint, Subject: name, From: from.Version, To: to.Version, OS: &to, Outage: reboot}
				if e.From == e.To { // only the kernel or service pack is new
					e.From, e.To = from.BuildID, to.BuildID
				}
				return e
			}
		})
	}
}

// upgrades gives about half of the products a later release. Servers with a version
// that has no known later one keep it.
func (p *changePlanner) upgrades() {
	r := p.rng("upgrades")
	type fleet struct {
		productReleases
		servers []target
		oldest  int // position of the oldest version on them
	}
	var installed []*fleet
	for _, app := range upgradable() {
		fleets := map[int]*fleet{} // by the row with their releases
		for _, t := range p.serversWith(app) {
			releases, row := upgradesOf(app, t.system.OSInfo, t.system.Arch)
			at := releases.position(t.version())
			if at < 0 || at == len(releases.versions)-1 {
				continue
			}
			if fleets[row] == nil {
				fleets[row] = &fleet{productReleases: releases, oldest: at}
			}
			fleets[row].servers, fleets[row].oldest = append(fleets[row].servers, t), min(fleets[row].oldest, at)
		}
		for _, row := range slices.Sorted(maps.Keys(fleets)) {
			installed = append(installed, fleets[row])
		}
	}
	for i, n := range r.Perm(len(installed)) {
		if 2*i >= len(installed) {
			break
		}
		product := installed[n]
		later := product.versions[product.oldest+1:]
		to := later[r.Intn(len(later))] // #nosec G404
		restart := p.outage(between(r, 30*time.Second, 5*time.Minute))
		p.rollOut(p.times(r, p.opts.Period)[0], product.servers, func(t target) *ChangeEvent {
			from := t.version()
			if product.position(from) >= product.position(to) {
				return nil
			}
			return &ChangeEvent{Kind: ChangeUpgrade, Target: t.Endpoint, Subject: product.app, From: from, To: to, Outage: restart}
		})
	}
}

func (p *changePlanner) deploys() {
	r := p.rng("deploys")
	names := r.Perm(len(programNames))
	for i, runtime := range deployRuntimes {
		targets := p.serversWith(runtime)
		major, minor, patch := 1+r.Intn(4), r.Intn(20), r.Intn(6) // #nosec G404
		version := func() string { return fmt.Sprintf("%d.%d.%d", major, minor, patch) }
		p.env.UserPrograms = append(p.env.UserPrograms, &UserProgram{Runtime: runtime, Name: programNames[names[i]], Version: version()})
		current := map[string]string{}
		for _, t := range targets {
			current[t.MachineID] = version()
		}
		p.releases(p.times(r, oneWeek), targets, func() func(target) *ChangeEvent {
			if r.Intn(3) == 0 { // #nosec G404
				patch++
			} else {
				minor, patch = minor+1, 0
			}
			to, restart := version(), p.outage(between(r, 10*time.Second, time.Minute))
			return func(t target) *ChangeEvent {
				// It is slow until its caches are warm.
				e := &ChangeEvent{
					Kind: ChangeDeploy, Target: t.Endpoint, Subject: programNames[names[i]], From: current[t.MachineID], To: to,
					Outage: restart, Lasts: p.lasting(5 * time.Minute), Latency: 2,
				}
				current[t.MachineID] = to
				return e
			}
		})
	}
}

func (p *changePlanner) incidents() {
	r := p.rng("incidents")
	var targets []Endpoint
	for _, app := range configurable {
		for _, t := range p.serversWith(app) {
			if t.system.Tier == TierProd {
				targets = append(targets, t.Endpoint)
			}
		}
	}
	for _, m := range p.machines {
		if s := server(m); s != nil && s.Tier == TierProd {
			targets = append(targets, Endpoint{MachineID: m.ID})
		}
	}
	if len(targets) == 0 {
		return
	}
	for _, at := range p.times(r, 15*oneDay) {
		e := ChangeEvent{
			Kind: ChangeIncident, Target: targets[r.Intn(len(targets))], Subject: "slow and failing", // #nosec G404
			Lasts:      p.lasting(between(r, time.Hour, 4*time.Hour)),
			ErrorShare: float64(20+r.Intn(31)) / 100, Latency: float64(3 + r.Intn(6)), // #nosec G404
		}
		if r.Intn(3) == 0 { // #nosec G404
			e.Subject, e.Outage = "crash", p.outage(between(r, 5*time.Minute, 15*time.Minute))
		}
		p.add(e, at)
	}
}

// configs changes how much software and network devices log. Each has at most one
// such change, so the factors do not pile up.
func (p *changePlanner) configs() {
	r := p.rng("configs")
	type group struct {
		subject string
		targets []target // of software
		device  string   // or one network device
	}
	var groups []group
	for _, app := range configurable {
		if targets := p.serversWith(app); len(targets) > 0 {
			groups = append(groups, group{subject: app, targets: targets})
		}
	}
	for _, m := range p.machines {
		if n, ok := m.Identity.(*NetworkSystemIdentity); ok {
			groups = append(groups, group{subject: n.Hostname, device: m.ID})
		}
	}
	order := r.Perm(len(groups))
	for i, at := range p.times(r, 5*oneDay) {
		if i == len(order) {
			break
		}
		g := groups[order[i]]
		revision := 1 + r.Intn(200) // #nosec G404
		e := ChangeEvent{
			Kind: ChangeConfig, Subject: g.subject, From: "revision " + strconv.Itoa(revision), To: "revision " + strconv.Itoa(revision+1),
			Rate: []float64{0.4, 2, 3}[r.Intn(3)], // #nosec G404
		}
		if g.device != "" {
			e.Target = Endpoint{MachineID: g.device}
			p.add(e, at)
			continue
		}
		p.rollOut(at, g.targets, func(t target) *ChangeEvent {
			e := e
			e.Target = t.Endpoint
			return &e
		})
	}
}

// scaling takes a member out of a load balancer's pool for a while. The others
// get its requests.
func (p *changePlanner) scaling() {
	r := p.rng("scaling")
	var names []string
	pools := map[string][]Endpoint{}
	for _, d := range p.env.Relationships {
		if d.Type == DependsOn && strings.HasPrefix(d.Requirement, requirementPool) {
			if pools[d.Requirement] == nil {
				names = append(names, d.Requirement)
			}
			pools[d.Requirement] = append(pools[d.Requirement], d.To)
		}
	}
	names = slices.DeleteFunc(names, func(name string) bool { return len(pools[name]) < 2 })
	if len(names) == 0 {
		return
	}
	// One server at a time leaves a pool, so an event knows how many are in it.
	leaving := map[string]*standInGroup{}
	for _, name := range names {
		leaving[name] = &standInGroup{limit: 1, backToBack: true}
	}
	for _, at := range p.times(r, 15*oneDay) {
		name := names[r.Intn(len(names))] // #nosec G404
		pool := pools[name]
		n, i := len(pool), r.Intn(len(pool)) // #nosec G404
		out := ChangeEvent{
			Kind: ChangeScaleIn, Target: pool[i], Subject: name, From: strconv.Itoa(n), To: strconv.Itoa(n - 1),
			Outage:   max(p.outage(0), time.Duration(float64(p.opts.Duration)*(0.05+float64(0.1*r.Float64())))).Truncate(time.Millisecond), // #nosec G404
			PeerRate: float64(n) / float64(n-1),
			Peers:    slices.Delete(slices.Clone(pool), i, i+1),
		}
		if back, ok := p.add(out, at, leaving[name]); ok && back < p.opts.Duration {
			p.add(ChangeEvent{Kind: ChangeScaleOut, Target: out.Target, Subject: name, From: out.To, To: out.From}, back)
		}
	}
}

// checkTime refuses a time that is not set, or outside the years that a simulation can
// start in.
func checkTime(t time.Time) error {
	if t.IsZero() {
		return errors.New("has no time")
	}
	if year := t.Year(); year < 1970 || year > 2200 {
		return fmt.Errorf("happens in the year %d, want 1970 to 2200", year)
	}
	return nil
}

// endpointCheck returns a function that fails for a machine or software that env
// does not have.
func endpointCheck(env *Environment) func(Endpoint) error {
	systems, known, software := map[string]*SystemIdentity{}, map[string]bool{}, softwareIndex{}
	for _, m := range env.Machines() {
		known[m.ID] = true
		systems[m.ID], _ = m.Identity.(*SystemIdentity)
	}
	return func(e Endpoint) error {
		if !known[e.MachineID] {
			return fmt.Errorf("names %q, which is no machine", e.MachineID)
		}
		if s := systems[e.MachineID]; e.Software != "" && (s == nil || !software.has(s, e.Software)) {
			return fmt.Errorf("names %q, which does not run on %q", e.Software, e.MachineID)
		}
		return nil
	}
}

// checkFactors refuses a share of errors outside 0 to 1, and factors that are
// negative, above MaxFactor or no number.
func checkFactors(errorShare float64, factors ...float64) error {
	for _, factor := range factors {
		if !(factor >= 0 && factor <= MaxFactor) { // or NaN
			return fmt.Errorf("has the factor %v, want 0 to %d", factor, MaxFactor)
		}
	}
	if !(errorShare >= 0 && errorShare <= 1) {
		return fmt.Errorf("has the error share %v", errorShare)
	}
	return nil
}

// ValidateChangeEvents reports the first event of env that is out of order,
// happens to something env does not have, or has a value that makes no sense.
func ValidateChangeEvents(env *Environment) error {
	if len(env.ChangeEvents) == 0 {
		return nil
	}
	exists := endpointCheck(env)
	check := func(c *ChangeEvent) error {
		if c.Kind == "" {
			return errors.New("has no kind")
		}
		if err := checkTime(c.Time); err != nil {
			return err
		}
		if c.Outage < 0 || c.Lasts < 0 {
			return errors.New("lasts a negative time")
		}
		if err := checkFactors(c.ErrorShare, c.Rate, c.Latency, c.PeerRate); err != nil {
			return err
		}
		for _, e := range append([]Endpoint{c.Target}, c.Peers...) {
			if err := exists(e); err != nil {
				return err
			}
		}
		return nil
	}
	for i, c := range env.ChangeEvents {
		if c == nil {
			return fmt.Errorf("change_events[%d] is nil", i)
		}
		if err := check(c); err != nil {
			return fmt.Errorf("change_events[%d] %w", i, err)
		}
		if i > 0 && c.Time.Before(env.ChangeEvents[i-1].Time) {
			return fmt.Errorf("change_events[%d] is before the one it follows", i)
		}
	}
	return nil
}
