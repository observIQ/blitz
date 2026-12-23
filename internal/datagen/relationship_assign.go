package datagen

import (
	"hash/fnv"
	"slices"
)

const (
	appExchange    = "Microsoft Exchange Server 2019"
	appDotNET      = ".NET Runtime 8.0"
	appOracle      = "Oracle Database 19c"
	appIBMJava     = "IBM Java"
	appDb2         = "IBM Db2"
	appRedis       = "Redis"
	modelObjectMP  = "Alletra MP X10000" // stores objects, not blocks
	protocolSMB    = "smb"
	protocolNFS    = "nfs"
	protocolIPsec  = "ipsec"
	portHTTPS      = 443
	portHTTPSToo   = 8443 // for a second web server on the machine
	portHTTP       = 8080 // of a program behind a web server
	portHTTPToo    = 8081 // for a second program on the machine
	maxAlternative = 2
)

// conversation is what goes over the network for a relationship.
type conversation struct {
	protocol, transport string
	port                int
	openedByTarget      bool
}

func (c conversation) of(r Relationship) Relationship {
	r.Protocol, r.Transport, r.Port, r.OpenedByTarget = c.protocol, c.transport, c.port, c.openedByTarget
	return r
}

// dataStore is a product that keeps data for programs.
type dataStore struct {
	app     string
	clients conversation
	// replicas is how a standby gets its copy. A product without it has no
	// standby, and an empty one means that the way is not documented.
	replicas *conversation
}

var databases = []dataStore{
	{appSQLServer, conversation{"tds", "tcp", 1433, false}, &conversation{}}, // port 5022, but no source tells which side connects
	{AppPostgreSQL, conversation{"postgresql", "tcp", 5432, false}, &conversation{"postgresql", "tcp", 5432, true}},
	{appMySQL, conversation{"mysql", "tcp", 3306, false}, &conversation{"mysql", "tcp", 3306, true}},
	{appOracle, conversation{"tns", "tcp", 1521, false}, nil},
	{appDb2, conversation{"drda", "tcp", 25000, false}, nil}, // the default from 11.5.6 on
}

var caches = []dataStore{
	{appRedis, conversation{"resp", "tcp", 6379, false}, &conversation{"resp", "tcp", 6379, true}},
}

// databaseClients are the programs that keep their data in a database, with
// the products they work with.
var databaseClients = map[string][]string{
	appIIS:        {appSQLServer},
	appDotNET:     {appSQLServer},
	appSharePoint: {appSQLServer},
	appNodeJS:     {AppPostgreSQL, appMySQL},
	appOpenJDK:    {AppPostgreSQL, appMySQL, appOracle},
	appIBMJava:    {appDb2},
}

// programRuntimes run the programs behind a web server, and use a cache.
var programRuntimes = []string{appNodeJS, appOpenJDK}

// deploymentTiers are in the order that load balancers list their pools.
var deploymentTiers = []DeploymentTier{TierProd, TierStaging, TierTest, TierDev}

// blockStorageClients are the hypervisors that keep their guests on an array.
var blockStorageClients = map[OSType]bool{OSESXi: true, OSXenDom0: true, OSOpenStackKVM: true}

// candidate is an endpoint that machines choose from.
type candidate struct {
	Endpoint
	hash uint64
	at   *PhysicalLocation
	port int // of a web server, a program behind one or a load balancer
}

// store is a database or cache on one server.
type store struct {
	candidate
	product *dataStore
	server  *SystemIdentity
	standby *store
	primary *store // set on a standby
	array   string // Machine.ID of the array that holds its data
}

// relationshipAssigner draws the relationships that nothing else in env tells.
// A machine ranks the candidates for each purpose by a hash of its own ID, the
// purpose and the candidate. So one more candidate changes only the choices
// that it wins.
type relationshipAssigner struct {
	env      *Environment
	seed     uint64
	machines []Machine
}

func hashText(text string) uint64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte(text))
	return h.Sum64()
}

func newCandidate(id, software string, at *PhysicalLocation) candidate {
	return candidate{Endpoint: Endpoint{id, software}, hash: hashText(id + "\x00" + software), at: at}
}

// newWebCandidate is newCandidate for what answers HTTP or HTTPS on a port.
func newWebCandidate(id, software string, port int) candidate {
	c := newCandidate(id, software, nil)
	c.port = port
	return c
}

// webPort returns the port that a web server or a program behind one listens on. Of two
// on a machine that have the same one by default, always the same one gets another.
func (s *SystemIdentity) webPort(app string) int {
	switch {
	case app == AppApacheHTTPServer && s.runs(AppNginx):
		return portHTTPSToo
	case app == appOpenJDK && s.runs(appNodeJS):
		return portHTTPToo
	case slices.Contains(programRuntimes, app):
		return portHTTP
	default:
		return portHTTPS
	}
}

// choose returns the n best candidates for a purpose, best first.
func (a *relationshipAssigner) choose(purpose string, n int, from []candidate) []candidate {
	key := mix64(a.seed ^ hashText(purpose))
	var best []candidate
	var scores []uint64 // of best
	for at := range from {
		// Most candidates end here, in a fleet where many machines have many.
		score, i := mix64(key^from[at].hash), len(best)
		if i == n && score <= scores[n-1] {
			continue
		}
		for i > 0 && score > scores[i-1] {
			i--
		}
		best, scores = slices.Insert(best, i, from[at]), slices.Insert(scores, i, score)
		if len(best) > n {
			best, scores = best[:n], scores[:n]
		}
	}
	return best
}

func (a *relationshipAssigner) add(r Relationship) {
	a.env.Relationships = append(a.env.Relationships, &r)
}

// need adds a DependsOn on any one of several targets. With standby, only the
// first is in use.
func (a *relationshipAssigner) need(from Endpoint, name string, effect FailureEffect, standby bool, c conversation, targets ...candidate) {
	for i, to := range targets {
		a.add(c.of(Relationship{
			Type: DependsOn, From: from, To: to.Endpoint,
			Requirement: name, Needed: 1, Effect: effect, Standby: standby && i > 0,
		}))
	}
}

// server returns the system behind m when it is a server.
func server(m Machine) *SystemIdentity {
	if s, ok := m.Identity.(*SystemIdentity); ok && s.Role == RoleServer {
		return s
	}
	return nil
}

// assignRelationships fills env.Relationships, once everything else is there.
func assignRelationships(env *Environment, seed int64) {
	a := &relationshipAssigner{env: env, seed: mix64(uint64(seed)), machines: env.Machines()} // #nosec G115 -- any 64 bits
	a.directory()
	databaseServers := a.stores(databases)
	a.programs(databaseServers, a.stores(caches))
	a.webServers()
	a.arrays(databaseServers)
	a.backups(databaseServers)
	a.network()
	a.edgeGateways()
}

// directory has every member of the domain use one controller, with another as
// its alternate. Hosts run on without either, but Exchange stops.
func (a *relationshipAssigner) directory() {
	if a.env.Directory == nil {
		return
	}
	var controllers []candidate
	isController := map[string]bool{}
	for _, dc := range a.env.Directory.DomainControllers {
		controllers = append(controllers, newCandidate(systemID(dc.Hostname), "", nil))
		isController[dc.Hostname] = true
	}
	for _, account := range a.env.Directory.ComputerAccounts {
		if isController[account.Hostname] {
			continue
		}
		id := systemID(account.Hostname)
		use := a.choose("directory/"+id, maxAlternative, controllers)
		a.need(Endpoint{MachineID: id}, RequirementDirectory, EffectDegraded, true, conversation{}, use...)
	}
	for _, m := range a.machines {
		if s := server(m); s != nil && s.runs(appExchange) {
			// The controllers that the host itself uses.
			use := a.choose("directory/"+m.ID, maxAlternative, controllers)
			a.need(Endpoint{m.ID, appExchange}, RequirementDirectory, EffectDown, true, conversation{"ldap", "tcp", 3268, false}, use...)
		}
	}
}

// stores finds the servers of the products. About half of those that could be
// the standby of an earlier one are.
func (a *relationshipAssigner) stores(products []dataStore) []*store {
	var out []*store
	alone := map[storeKind][]*store{}
	for _, m := range a.machines {
		s := server(m)
		if s == nil {
			continue
		}
		for i := range products {
			p := &products[i]
			software := p.app
			if !s.runs(software) {
				software = applicationServices[p.app]
				if software == "" || !s.runsService(software) {
					continue
				}
			}
			added := &store{candidate: newCandidate(m.ID, software, s.Location), product: p, server: s}
			if p.replicas != nil {
				a.pair(added, alone)
			}
			out = append(out, added)
		}
	}
	return out
}

// storeKind is what a store and its standby have in common, as log shipping needs.
type storeKind struct {
	product  *dataStore
	software string
	tier     DeploymentTier
	arch     Arch
	os       OSType
}

// pair may make a store the standby of an earlier one of its kind. alone has those
// that are no standby and have none, in order.
func (a *relationshipAssigner) pair(added *store, alone map[storeKind][]*store) {
	kind := storeKind{added.product, added.Software, added.server.Tier, added.server.Arch, added.server.OSInfo.Type}
	earlier := alone[kind]
	if len(earlier) == 0 || !a.draw("standby/", added.candidate) {
		alone[kind] = append(earlier, added)
		return
	}
	primary := earlier[0]
	alone[kind] = earlier[1:]
	primary.standby, added.primary = added, primary
	a.add(added.product.replicas.of(Relationship{Type: ReplicatesTo, From: primary.Endpoint, To: added.Endpoint}))
}

// draw is a coin toss that belongs to c.
func (a *relationshipAssigner) draw(purpose string, c candidate) bool {
	return mix64(a.seed^hashText(purpose)^c.hash)&1 == 0
}

// storePool has the stores that the programs of one name and tier can use.
type storePool struct {
	all        []candidate
	onMachine  map[string][]candidate
	byEndpoint map[Endpoint]*store
}

func newStorePool(tier DeploymentTier, products []string, stores []*store) *storePool {
	p := &storePool{onMachine: map[string][]candidate{}, byEndpoint: map[Endpoint]*store{}}
	for _, d := range stores {
		if d.primary != nil || d.server.Tier != tier || !slices.Contains(products, d.product.app) {
			continue
		}
		p.byEndpoint[d.Endpoint] = d
		p.all = append(p.all, d.candidate)
		p.onMachine[d.MachineID] = append(p.onMachine[d.MachineID], d.candidate)
	}
	return p
}

// use has a program in a tier use one of the stores in its pool, and that store's
// standby when it fails. One on the same machine comes first, unless the program
// shares its store with others.
func (a *relationshipAssigner) use(from Endpoint, tier DeploymentTier, name string, effect FailureEffect, pool *storePool) {
	purpose, stores := name+"/"+from.MachineID+"/"+from.Software, pool.all
	if from.Software == appSharePoint {
		purpose = name + "/farm/" + string(tier) // a farm has one configuration database
	} else if local := pool.onMachine[from.MachineID]; len(local) > 0 {
		stores = local
	}
	for _, c := range a.choose(purpose, 1, stores) {
		d := pool.byEndpoint[c.Endpoint]
		targets := []candidate{c}
		if d.standby != nil {
			targets = append(targets, d.standby.candidate)
		}
		a.need(from, name, effect, true, d.product.clients, targets...)
	}
}

// programs gives the programs their database and cache.
func (a *relationshipAssigner) programs(databaseServers, cacheServers []*store) {
	// Grouped once, since both the programs and the stores grow with the fleet.
	type users struct {
		program string // empty for all that use a cache
		tier    DeploymentTier
	}
	pools := map[users]*storePool{}
	poolOf := func(u users, products []string, stores []*store) *storePool {
		if pools[u] == nil {
			pools[u] = newStorePool(u.tier, products, stores)
		}
		return pools[u]
	}
	for _, m := range a.machines {
		s := server(m)
		if s == nil {
			continue
		}
		for _, app := range s.Applications {
			from := Endpoint{m.ID, app.Name}
			if products := databaseClients[app.Name]; products != nil {
				a.use(from, s.Tier, RequirementDatabase, EffectDown, poolOf(users{app.Name, s.Tier}, products, databaseServers))
			}
			if slices.Contains(programRuntimes, app.Name) {
				a.use(from, s.Tier, RequirementCache, EffectDegraded, poolOf(users{"", s.Tier}, []string{appRedis}, cacheServers))
			}
		}
	}
}

// webServers puts programs behind the web servers, the web servers behind load
// balancers, and users in front.
func (a *relationshipAssigner) webServers() {
	type pool struct {
		app  string
		tier DeploymentTier
	}
	programs, pools := map[DeploymentTier]*backendPool{}, map[pool][]candidate{}
	programsIn := func(tier DeploymentTier) *backendPool {
		if programs[tier] == nil {
			programs[tier] = &backendPool{onMachine: map[string][]candidate{}, running: map[string][]candidate{}}
		}
		return programs[tier]
	}
	for _, m := range a.machines {
		if s := server(m); s != nil {
			for _, app := range programRuntimes {
				if s.runs(app) {
					programsIn(s.Tier).add(newWebCandidate(m.ID, app, s.webPort(app)))
				}
			}
			for _, app := range webApps {
				if s.runs(app) {
					pools[pool{app, s.Tier}] = append(pools[pool{app, s.Tier}], newWebCandidate(m.ID, app, s.webPort(app)))
				}
			}
		}
	}
	for _, m := range a.machines {
		s := server(m)
		if s == nil {
			continue
		}
		for _, app := range []string{AppNginx, AppApacheHTTPServer} { // IIS runs its programs itself
			if s.runs(app) {
				for _, c := range a.backends(m.ID, app, programsIn(s.Tier)) {
					a.need(Endpoint{m.ID, app}, RequirementBackend, EffectDown, false, conversation{"http", "tcp", c.port, false}, c)
				}
			}
		}
	}

	var balancers []candidate
	for _, m := range a.machines {
		if n, ok := m.Identity.(*NetworkSystemIdentity); ok && n.LoadBalancing != nil {
			balancers = append(balancers, newWebCandidate(m.ID, "", portHTTPS))
		}
	}
	https := func(c candidate) conversation { return conversation{"https", "tcp", c.port, false} }
	var entrances []candidate // to production
	for _, tier := range deploymentTiers {
		for _, app := range webApps {
			members := pools[pool{app, tier}]
			if len(members) == 0 {
				continue
			}
			name := requirementPool + app + "/" + string(tier)
			balancer := a.choose(name, 1, balancers)
			for _, b := range balancer {
				for _, c := range members {
					a.need(b.Endpoint, name, EffectDegraded, false, https(c), c)
				}
			}
			if tier != TierProd {
				continue
			}
			if len(balancer) == 0 {
				entrances = append(entrances, members...)
			} else if !slices.Contains(entrances, balancer[0]) {
				entrances = append(entrances, balancer[0])
			}
		}
	}
	for _, m := range a.machines {
		if s, ok := m.Identity.(*SystemIdentity); ok && s.Role == RoleWorkstation {
			for _, c := range a.choose("web/"+m.ID, 1, entrances) {
				a.add(https(c).of(Relationship{Type: TalksTo, From: Endpoint{MachineID: m.ID}, To: c.Endpoint}))
			}
		}
	}
}

// backendPool has the programs in one tier that a web server can pass requests to.
type backendPool struct {
	all       []candidate
	onMachine map[string][]candidate
	running   map[string][]candidate // by their runtime
}

func (p *backendPool) add(c candidate) {
	p.all = append(p.all, c)
	p.onMachine[c.MachineID] = append(p.onMachine[c.MachineID], c)
	p.running[c.Software] = append(p.running[c.Software], c)
}

// backends returns the program that a web server passes requests to: one on the
// same machine, or else one on up to two others.
func (a *relationshipAssigner) backends(id, app string, programs *backendPool) []candidate {
	purpose := "backend/" + id + "/" + app
	if local := programs.onMachine[id]; len(local) > 0 {
		return a.choose(purpose, 1, local)
	}
	best := a.choose(purpose, 1, programs.all)
	if len(best) == 0 {
		return nil
	}
	return a.choose(purpose, maxAlternative, programs.running[best[0].Software])
}

// arrays puts the data of databases and hypervisors on an array in the same
// datacenter, and that of a standby on another than its primary's if there is
// one. Hosts have only Ethernet ports, so they use iSCSI.
func (a *relationshipAssigner) arrays(databaseServers []*store) {
	var arrays []candidate
	for _, m := range a.machines {
		if s, ok := m.Identity.(*StorageSystemIdentity); ok && s.OS != nil && s.OS.Family != FamilyStoreOnceOS && s.Model != modelObjectMP {
			arrays = append(arrays, newCandidate(m.ID, "", s.Location))
		}
	}
	a.replicateArrays(arrays)
	nearby := newNearby(SameDatacenter, arrays)
	keep := func(from Endpoint, at *PhysicalLocation, not string) string {
		best := a.choose("storage/"+from.MachineID, 2, nearby.to(at))
		if len(best) == 0 {
			return ""
		}
		if len(best) > 1 && best[0].MachineID == not {
			best = best[1:]
		}
		a.need(from, RequirementStorage, EffectDown, false, conversation{"iscsi", "tcp", 3260, false}, best[0])
		return best[0].MachineID
	}
	for _, d := range databaseServers { // a primary comes before its standby
		not := ""
		if d.primary != nil {
			not = d.primary.array
		}
		d.array = keep(d.Endpoint, d.at, not)
	}
	for _, m := range a.machines {
		if s := server(m); s != nil && blockStorageClients[s.OSInfo.Type] {
			keep(Endpoint{MachineID: m.ID}, s.Location, "")
		}
	}
}

// replicateArrays pairs 3PAR arrays, as stores does databases. The ports of the
// other families are not documented where this could check them.
func (a *relationshipAssigner) replicateArrays(arrays []candidate) {
	family := map[string]ApplianceOSFamily{}
	for _, m := range a.machines {
		if s, ok := m.Identity.(*StorageSystemIdentity); ok && s.OS != nil {
			family[m.ID] = s.OS.Family
		}
	}
	var primary *candidate
	for i, c := range arrays {
		switch {
		case family[c.MachineID] != Family3PAROS:
		case primary == nil:
			primary = &arrays[i]
		case a.draw("standby/", c):
			a.add(conversation{"3par-rcopy", "tcp", 5785, false}.of(Relationship{Type: ReplicatesTo, From: primary.Endpoint, To: c.Endpoint}))
			primary = nil
		}
	}
}

// nearby finds the candidates that are close enough to a place, once for all places
// of a datacenter.
type nearby struct {
	least Proximity // SameSite or SameDatacenter
	from  []candidate
	known map[PhysicalLocation][]candidate
}

func newNearby(least Proximity, from []candidate) *nearby {
	return &nearby{least, from, map[PhysicalLocation][]candidate{}}
}

func (n *nearby) to(at *PhysicalLocation) []candidate {
	if at == nil {
		return nil
	}
	place := PhysicalLocation{Site: at.Site, Datacenter: at.Datacenter}
	if place.Datacenter == "" {
		place.Room = at.Room // which can be as close
	}
	out, ok := n.known[place]
	if !ok {
		out = slices.DeleteFunc(slices.Clone(n.from), func(c candidate) bool { return place.ProximityTo(c.at) < n.least })
		n.known[place] = out
	}
	return out
}

// backups sends the backups of domain controllers, databases and production
// servers to an appliance that takes them over the network share of their OS.
// Hypervisors have no such client, and their guests are not machines here.
func (a *relationshipAssigner) backups(databaseServers []*store) {
	targets := map[string][]candidate{}
	for _, m := range a.machines {
		switch id := m.Identity.(type) {
		case *BackupApplianceIdentity:
			for _, protocol := range id.Protocols {
				targets[protocol] = append(targets[protocol], newCandidate(m.ID, "", nil))
			}
		case *StorageSystemIdentity:
			if id.OS != nil && id.OS.Family == FamilyStoreOnceOS {
				for _, protocol := range []string{protocolSMB, protocolNFS} {
					targets[protocol] = append(targets[protocol], newCandidate(m.ID, "", nil))
				}
			}
		}
	}
	hasDatabase := map[string]bool{}
	for _, d := range databaseServers {
		hasDatabase[d.MachineID] = true
	}
	for _, m := range a.machines {
		s, ok := m.Identity.(*SystemIdentity)
		if !ok || s.OSInfo.Type == OSESXi || hypervisorHostLinux[s.OSInfo.Type] {
			continue
		}
		if s.Role != RoleDC && !hasDatabase[m.ID] && (s.Role != RoleServer || s.Tier != TierProd) {
			continue
		}
		over := conversation{protocolNFS, "tcp", 2049, false}
		if s.OSInfo.Type == OSWindows {
			over = conversation{protocolSMB, "tcp", 445, false}
		}
		for _, c := range a.choose("backup/"+m.ID, 1, targets[over.protocol]) {
			a.add(over.of(Relationship{Type: BacksUpTo, From: Endpoint{MachineID: m.ID}, To: c.Endpoint}))
		}
	}
}

// network connects what no top-of-rack switch does. A system has one network
// interface and so one switch. Other machines have two, and one is enough.
func (a *relationshipAssigner) network() {
	var core, access []candidate
	isCore, isAccess := map[string]bool{}, map[string]bool{}
	for _, m := range a.machines {
		n, ok := m.Identity.(*NetworkSystemIdentity)
		if !ok || n.L2Switching == nil || n.Location == nil {
			continue
		}
		switch modelMounts[n.Model].mount {
		case inRack:
			core = append(core, newCandidate(m.ID, "", n.Location))
			isCore[m.ID] = true
		case inCloset:
			access = append(access, newCandidate(m.ID, "", n.Location))
			isAccess[m.ID] = true
		}
	}
	coreInDatacenter, coreAtSite, accessAtSite := newNearby(SameDatacenter, core), newNearby(SameSite, core), newNearby(SameSite, access)
	top := rackSwitches(a.machines)
	for _, m := range a.machines {
		at := m.Location()
		if at == nil || isCore[m.ID] {
			continue
		}
		if above := top[at.place()]; len(above) > 0 && !slices.Contains(above, m.ID) {
			continue // the graph derives it
		}
		links, switches := maxAlternative, coreInDatacenter.to(at)
		if s, ok := m.Identity.(*SystemIdentity); ok {
			links = 1
			if s.Role == RoleWorkstation {
				switches = accessAtSite.to(at)
			}
		} else if isAccess[m.ID] {
			switches = coreAtSite.to(at) // a closet is outside the datacenter
		}
		for _, c := range a.choose("network/"+m.ID, links, switches) {
			a.add(attachment(m.ID, c.MachineID))
		}
	}
}

// edgeGateways has each gateway come in through a VPN gateway, with another as
// its fallback.
func (a *relationshipAssigner) edgeGateways() {
	var concentrators []candidate
	for _, m := range a.machines {
		if n, ok := m.Identity.(*NetworkSystemIdentity); ok && n.VPNTermination != nil && slices.Contains(n.VPNTermination.Protocols, protocolIPsec) {
			concentrators = append(concentrators, newCandidate(m.ID, "", nil))
		}
	}
	for _, m := range a.machines {
		if m.Kind == KindEdgeGateway {
			a.need(Endpoint{MachineID: m.ID}, RequirementWAN, EffectDown, true, conversation{protocolIPsec, "udp", 4500, false},
				a.choose("wan/"+m.ID, maxAlternative, concentrators)...)
		}
	}
}
