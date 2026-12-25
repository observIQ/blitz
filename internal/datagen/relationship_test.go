package datagen

import (
	"fmt"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/observiq/blitz/internal/scaletest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func graphOf(t testing.TB, env *Environment) *RelationshipGraph {
	t.Helper()
	g, err := NewRelationshipGraph(env)
	require.NoError(t, err)
	return g
}

func machinesByID(env *Environment) map[string]Machine {
	out := map[string]Machine{}
	for _, m := range env.Machines() {
		out[m.ID] = m
	}
	return out
}

// ofType lists the relationships of a type.
func ofType(g *RelationshipGraph, t RelationshipType) []Relationship {
	var out []Relationship
	for r := range g.All() {
		if r.Type == t {
			out = append(out, r)
		}
	}
	return out
}

func dependencies(g *RelationshipGraph, name string) []Relationship {
	return slices.DeleteFunc(ofType(g, DependsOn), func(r Relationship) bool { return r.Requirement != name })
}

// alternatives groups dependencies by who has the requirement.
func alternatives(rs []Relationship) map[Endpoint][]Relationship {
	out := map[Endpoint][]Relationship{}
	for _, r := range rs {
		out[r.From] = append(out[r.From], r)
	}
	return out
}

func systemOf(t testing.TB, machines map[string]Machine, id string) *SystemIdentity {
	t.Helper()
	s, ok := machines[id].Identity.(*SystemIdentity)
	require.True(t, ok, "%s is no system", id)
	return s
}

// How the machines of a fleet can fill a role, told apart here without the
// code under test.
var (
	testDatabases = map[string]struct {
		service, protocol string
		port              int
	}{
		"Microsoft SQL Server 2019": {"MSSQLSERVER", "tds", 1433},
		"PostgreSQL":                {"postgresql", "postgresql", 5432},
		"MySQL":                     {"", "mysql", 3306},
		"Oracle Database 19c":       {"", "tns", 1521},
		"IBM Db2":                   {"", "drda", 25000},
	}
	testClients = map[string][]string{
		"Internet Information Services":    {"Microsoft SQL Server 2019"},
		".NET Runtime 8.0":                 {"Microsoft SQL Server 2019"},
		"Microsoft SharePoint Server 2019": {"Microsoft SQL Server 2019"},
		"Node.js":                          {"PostgreSQL", "MySQL"},
		"OpenJDK Runtime Environment":      {"PostgreSQL", "MySQL", "Oracle Database 19c"},
		"IBM Java":                         {"IBM Db2"},
	}
)

// databaseOn returns which database product the named software on s is.
func databaseOn(s *SystemIdentity, software string) string {
	for product, db := range testDatabases {
		if software == product && s.runs(product) || db.service != "" && software == db.service && s.runsService(db.service) && !s.runs(product) {
			return product
		}
	}
	return ""
}

func hasDatabase(s *SystemIdentity, products []string) bool {
	return slices.ContainsFunc(products, func(p string) bool {
		service := testDatabases[p].service
		return s.runs(p) || service != "" && s.runsService(service)
	})
}

func TestProgramsUseADatabaseOfTheirKindAndTier(t *testing.T) {
	t.Parallel()
	remote, local, standby := 0, 0, 0
	fleets(t, func(t *testing.T, env *Environment) {
		g, machines := graphOf(t, env), machinesByID(env)
		uses := alternatives(dependencies(g, RequirementDatabase))
		for from, targets := range uses {
			client := systemOf(t, machines, from.MachineID)
			require.True(t, client.runs(from.Software), "%v", from)
			require.LessOrEqual(t, len(targets), 2)
			product := ""
			for i, r := range targets {
				server := systemOf(t, machines, r.To.MachineID)
				require.Equal(t, RoleServer, server.Role)
				require.Equal(t, client.Tier, server.Tier, "%v", r)
				got := databaseOn(server, r.To.Software)
				require.Contains(t, testClients[from.Software], got, "%v", r)
				if i > 0 {
					require.Equal(t, product, got)
				}
				product = got
				require.Equal(t, EffectDown, r.Effect)
				require.Equal(t, 1, r.Needed)
				require.Equal(t, i > 0, r.Standby)
				require.Equal(t, testDatabases[got].protocol, r.Protocol)
				require.Equal(t, "tcp", r.Transport)
				require.Equal(t, testDatabases[got].port, r.Port)
				switch {
				case r.Standby:
					standby++
					// It is a copy of the one in use.
					require.True(t, slices.ContainsFunc(slices.Collect(g.From(targets[0].To.MachineID, ReplicatesTo)), func(c Relationship) bool {
						return c.From == targets[0].To && c.To == r.To
					}), "%v", r)
				case r.To.MachineID == from.MachineID:
					local++
				default:
					remote++
				}
			}
			for r := range g.To(targets[0].To.MachineID, ReplicatesTo) {
				require.NotEqual(t, targets[0].To, r.To, "%v writes to a copy", from)
			}
		}
		// Every program that could have a database has one.
		farms := map[DeploymentTier]Endpoint{}
		for _, m := range env.Machines() {
			s, ok := m.Identity.(*SystemIdentity)
			if !ok || s.Role != RoleServer {
				continue
			}
			for _, app := range s.Applications {
				products := testClients[app.Name]
				if products == nil {
					continue
				}
				possible := slices.ContainsFunc(env.Systems, func(o *SystemIdentity) bool {
					return o.Role == RoleServer && o.Tier == s.Tier && hasDatabase(o, products)
				})
				used := uses[Endpoint{m.ID, app.Name}]
				require.Equal(t, possible, len(used) > 0, "%s on %s", app.Name, m.ID)
				if app.Name == "Microsoft SharePoint Server 2019" && possible {
					if other, ok := farms[s.Tier]; ok {
						require.Equal(t, other, used[0].To, "a farm has one database server")
					}
					farms[s.Tier] = used[0].To
				}
			}
		}
	})
	assert.Positive(t, remote)
	assert.Positive(t, local, "a program uses a database beside it")
	assert.Positive(t, standby)
}

// PostgreSQL ships its log only between servers of one architecture, OS and
// release, and the same rule does no harm to the others.
func TestReplicationJoinsLikeWithLike(t *testing.T) {
	t.Parallel()
	seen, sqlServer := map[MachineKind]int{}, 0
	fleets(t, func(t *testing.T, env *Environment) {
		g, machines := graphOf(t, env), machinesByID(env)
		copies := map[Endpoint]int{}
		for _, r := range ofType(g, ReplicatesTo) {
			from, to := machines[r.From.MachineID], machines[r.To.MachineID]
			require.Equal(t, from.Kind, to.Kind, "%v", r)
			require.NotEqual(t, from.ID, to.ID)
			seen[from.Kind]++
			switch a := from.Identity.(type) {
			case *SystemIdentity:
				b := to.Identity.(*SystemIdentity)
				require.Equal(t, a.Role, b.Role)
				require.Equal(t, r.From.Software, r.To.Software)
				if a.Role == RoleDC {
					continue // TestDomainControllersReplicateInARing
				}
				require.Equal(t, a.Tier, b.Tier)
				require.Equal(t, a.Arch, b.Arch)
				require.Equal(t, a.OSInfo.Type, b.OSInfo.Type)
				if r.From.Software == appSQLServer || r.From.Software == serviceSQLServer {
					// Microsoft does not document which side connects.
					require.Equal(t, Relationship{Type: ReplicatesTo, From: r.From, To: r.To}, r)
					sqlServer++
				} else {
					require.NotEmpty(t, r.Protocol)
				}
				copies[r.From]++
				copies[r.To]++
			case *StorageSystemIdentity:
				b := to.Identity.(*StorageSystemIdentity)
				require.Equal(t, Family3PAROS, a.OS.Family)
				require.Equal(t, a.OS.Family, b.OS.Family)
				require.Equal(t, 5785, r.Port)
				copies[r.From]++
				copies[r.To]++
			case *HCINodeIdentity:
				require.Equal(t, a.ClusterName, to.Identity.(*HCINodeIdentity).ClusterName)
			default:
				t.Fatalf("%v", r)
			}
		}
		for e, n := range copies {
			require.Equal(t, 1, n, "%v is in more than one pair", e)
		}
	})
	assert.Positive(t, seen[KindSystem])
	assert.Positive(t, seen[KindStorageSystem])
	assert.Positive(t, seen[KindHCINode])
	assert.Positive(t, sqlServer)
}

func TestDomainControllersReplicateInARing(t *testing.T) {
	t.Parallel()
	sites := 0
	fleets(t, func(t *testing.T, env *Environment) {
		g := graphOf(t, env)
		between := map[[2]string]bool{}
		for _, r := range ofType(g, ReplicatesTo) {
			if r.From.Software == "NTDS" {
				between[[2]string{r.From.MachineID, r.To.MachineID}] = true
				require.True(t, r.OpenedByTarget, "a controller pulls changes")
			}
		}
		bySite := map[string][]*DomainController{}
		for _, dc := range env.Directory.DomainControllers {
			bySite[dc.Site] = append(bySite[dc.Site], dc)
		}
		want := 0
		for _, ring := range bySite {
			slices.SortFunc(ring, func(a, b *DomainController) int { return strings.Compare(a.DSAGUID, b.DSAGUID) })
			for i, dc := range ring {
				next := ring[(i+1)%len(ring)]
				if dc != next {
					require.True(t, between[[2]string{"system/" + dc.Hostname, "system/" + next.Hostname}])
					require.True(t, between[[2]string{"system/" + next.Hostname, "system/" + dc.Hostname}])
				}
			}
			switch n := len(ring); {
			case n == 2:
				want += 2
			case n > 2:
				want += 2 * n
			}
		}
		if len(bySite) > 1 {
			want += 2 * (len(bySite) - 1)
			sites++
			controllers := env.Directory.DomainControllers
			reached := map[string]bool{"system/" + controllers[0].Hostname: true}
			for range controllers {
				for pair := range between {
					if reached[pair[0]] {
						reached[pair[1]] = true
					}
				}
			}
			require.Len(t, reached, len(controllers), "a change reaches every controller")
		}
		require.Len(t, between, want)
	})
	assert.Positive(t, sites, "no fleet has controllers in two sites")
}

func TestHostsUseTwoDomainControllers(t *testing.T) {
	t.Parallel()
	none := 0
	check := func(t *testing.T, env *Environment) {
		g, machines := graphOf(t, env), machinesByID(env)
		controllers := 0
		if env.Directory != nil {
			controllers = len(env.Directory.DomainControllers)
		}
		uses := alternatives(dependencies(g, RequirementDirectory))
		if controllers == 0 {
			none++
			require.Empty(t, uses)
			return
		}
		for _, m := range env.Machines() {
			s, ok := m.Identity.(*SystemIdentity)
			targets := uses[Endpoint{MachineID: m.ID}]
			if !ok || s.Role == RoleDC {
				require.Empty(t, targets, m.ID)
				continue
			}
			require.Len(t, targets, min(controllers, 2), m.ID)
			for i, r := range targets {
				require.Equal(t, RoleDC, systemOf(t, machines, r.To.MachineID).Role)
				require.Equal(t, i > 0, r.Standby)
				require.Equal(t, EffectDegraded, r.Effect, "a host runs on without its domain")
			}
			if s.runs("Microsoft Exchange Server 2019") && s.Role == RoleServer {
				mail := uses[Endpoint{m.ID, "Microsoft Exchange Server 2019"}]
				require.Len(t, mail, min(controllers, 2))
				require.Equal(t, EffectDown, mail[0].Effect, "Exchange does not")
			}
			// It talks to the first one only.
			ports := map[int]string{}
			for r := range g.From(m.ID, TalksTo) {
				if r.To.MachineID == targets[0].To.MachineID && r.From.Software == "" {
					ports[r.Port] = r.Protocol
				}
			}
			for port, protocol := range map[int]string{53: "dns", 88: "kerberos", 389: "ldap"} {
				require.Equal(t, protocol, ports[port], m.ID)
			}
			require.Equal(t, s.OSInfo.Type == OSWindows, ports[445] == "smb")
			if len(targets) == 2 {
				for r := range g.From(m.ID, TalksTo) {
					require.False(t, r.To.MachineID == targets[1].To.MachineID && r.Protocol == "dns")
				}
			}
		}
	}
	fleets(t, check)
	for seed := range int64(20) {
		check(t, clockEnvironment(t, sharedSeed(seed), EnvironmentOpts{SystemCount: 2}))
		check(t, withoutDomain(t, seed, EnvironmentOpts{}))
	}
	assert.Positive(t, none, "no fleet is without a domain controller")
}

func TestClocksAndCertificatesMakeConversations(t *testing.T) {
	t.Parallel()
	clocks, certificates := 0, 0
	fleets(t, func(t *testing.T, env *Environment) {
		g := graphOf(t, env)
		for i, m := range env.Machines()[:len(env.Systems)] {
			s := env.Systems[i]
			var time, certificate []string
			for r := range g.From(m.ID, TalksTo) {
				switch {
				case r.Protocol == "ntp":
					require.Equal(t, "udp/123", fmt.Sprintf("%s/%d", r.Transport, r.Port))
					time = append(time, r.To.MachineID)
				case r.To.Software == "CertSvc":
					require.Equal(t, "tcp/135", fmt.Sprintf("%s/%d", r.Transport, r.Port))
					certificate = append(certificate, r.To.MachineID)
				}
			}
			if strings.HasPrefix(s.Clock.Upstream, "ntp-") {
				require.Empty(t, time, "the ntp servers are no machines")
			} else {
				require.Equal(t, []string{"system/" + s.Clock.Upstream}, time)
				clocks++
			}
			if ca := env.Directory.CAHost; s.OSInfo.Type == OSWindows && ca != "" && ca != s.Hostname {
				require.Equal(t, []string{"system/" + ca}, certificate)
				certificates++
			} else {
				require.Empty(t, certificate)
			}
		}
	})
	assert.Positive(t, clocks)
	assert.Positive(t, certificates)
}

func TestWebTierReachesItsPrograms(t *testing.T) {
	t.Parallel()
	backends, pools, visits, balanced, beside := 0, 0, 0, 0, 0
	programs := []string{"Node.js", "OpenJDK Runtime Environment"}
	web := []string{"Internet Information Services", "nginx", "Apache HTTP Server"}
	fleets(t, func(t *testing.T, env *Environment) {
		g, machines := graphOf(t, env), machinesByID(env)
		for from, targets := range alternatives(dependencies(g, RequirementBackend)) {
			client := systemOf(t, machines, from.MachineID)
			require.Contains(t, web[1:], from.Software)
			for _, r := range targets {
				server := systemOf(t, machines, r.To.MachineID)
				require.Contains(t, programs, r.To.Software)
				require.True(t, server.runs(r.To.Software))
				require.Equal(t, targets[0].To.Software, r.To.Software, "one program on several hosts")
				require.Equal(t, client.Tier, server.Tier)
				port := 8080
				if r.To.Software == programs[1] && server.runs(programs[0]) {
					port = 8081
				}
				require.Equal(t, "http tcp", r.Protocol+" "+r.Transport)
				require.Equal(t, port, r.Port)
				require.False(t, r.Standby)
				if client.runs(programs[0]) || client.runs(programs[1]) {
					require.Equal(t, from.MachineID, r.To.MachineID, "a program on the same host comes first")
				}
			}
			backends++
		}

		pool := map[Endpoint]string{}
		for _, r := range ofType(g, DependsOn) {
			if !strings.HasPrefix(r.Requirement, "pool/") {
				continue
			}
			lb, ok := machines[r.From.MachineID].Identity.(*NetworkSystemIdentity)
			require.True(t, ok)
			require.NotNil(t, lb.LoadBalancing)
			server := systemOf(t, machines, r.To.MachineID)
			require.Equal(t, "pool/"+r.To.Software+"/"+string(server.Tier), r.Requirement)
			require.Empty(t, pool[r.To], "%v is in two pools", r.To)
			port := 443
			if r.To.Software == web[2] && server.runs(web[1]) {
				port = 8443
			}
			require.Equal(t, "https tcp", r.Protocol+" "+r.Transport)
			require.Equal(t, port, r.Port)
			pool[r.To] = r.From.MachineID
			pools++
		}
		hasLB := slices.ContainsFunc(env.NetworkSystems, func(n *NetworkSystemIdentity) bool { return n.LoadBalancing != nil })
		for i, m := range env.Machines()[:len(env.Systems)] {
			s := env.Systems[i]
			for _, app := range web {
				if s.Role == RoleServer && s.runs(app) {
					require.Equal(t, hasLB, pool[Endpoint{m.ID, app}] != "")
				}
			}
			if s.Role != RoleWorkstation {
				continue
			}
			for r := range g.From(m.ID, TalksTo) {
				if r.Protocol != "https" {
					continue
				}
				visits++
				if hasLB {
					balanced++
					require.Equal(t, 443, r.Port)
					require.Equal(t, KindNetworkSystem, machines[r.To.MachineID].Kind, "users come in over the load balancer")
					continue
				}
				server := systemOf(t, machines, r.To.MachineID)
				require.Equal(t, TierProd, server.Tier)
				require.Contains(t, web, r.To.Software)
				if server.runs(web[1]) && server.runs(web[2]) {
					beside++
				}
				require.Equal(t, r.To.Software == web[2] && server.runs(web[1]), r.Port == 8443)
			}
		}
	})
	for _, n := range []int{backends, pools, visits, balanced, beside} {
		assert.Positive(t, n)
	}
	assert.Greater(t, visits, balanced)
}

// requireOwnPorts requires that no two programs of a machine listen on the same port,
// and that each has the same one for all its clients. It returns how many programs have
// another port than the usual one.
func requireOwnPorts(t *testing.T, env *Environment) (moved int) {
	t.Helper()
	type socket struct {
		machineID, transport string
		port                 int
	}
	type service struct {
		Endpoint
		protocol string
	}
	programs, ports := map[socket]string{}, map[service]int{}
	for r := range graphOf(t, env).All() {
		if r.Protocol == "" {
			continue
		}
		server := r.To
		if r.OpenedByTarget {
			server = r.From
		}
		if port, ok := ports[service{server, r.Protocol}]; ok {
			require.Equal(t, port, r.Port, "%v has two ports for %s", server, r.Protocol)
			continue
		}
		ports[service{server, r.Protocol}] = r.Port
		if r.Port == 8443 || r.Port == 8081 {
			moved++
		}
		if r.Protocol == "msrpc" && r.Port == 135 {
			// The endpoint mapper of Windows and Samba has this port. It is one service,
			// which tells the clients of all the others which port those have.
			continue
		}
		at := socket{server.MachineID, r.Transport, r.Port}
		other, taken := programs[at]
		require.False(t, taken, "%q and %q both listen on %v", other, server.Software, at)
		programs[at] = server.Software
	}
	return moved
}

// This goes over everything that listens in the graph. SharePoint, which runs in IIS and
// so on its port, is not there as a server of its own.
func TestNoTwoProgramsListenOnOnePort(t *testing.T) {
	t.Parallel()
	moved := 0
	fleets(t, func(t *testing.T, env *Environment) { moved += requireOwnPorts(t, env) })
	for seed := range int64(40) {
		for _, opts := range []EnvironmentOpts{
			{}, {SystemCount: 3}, {SystemCount: 150},
			{SystemCount: 2, RequiredHosts: []HostRequirement{ // machines for generators
				{Applications: []string{AppNginx, AppApacheHTTPServer}}, {Applications: []string{appNodeJS, appOpenJDK}},
				{Applications: []string{AppNginx}}, {Applications: []string{AppApacheHTTPServer}}, {Applications: []string{AppPostgreSQL}},
				{Roles: []SystemRole{RoleDC}}, {OS: OSWindows, Apps: true},
			}},
		} {
			moved += requireOwnPorts(t, clockEnvironment(t, sharedSeed(seed), opts))
		}
	}
	assert.Greater(t, moved, 40)
}

// An environment that somebody wrote by hand, or that an older Blitz made, can have two
// programs on one port.
func TestTwoProgramsOnOnePortAreAccepted(t *testing.T) {
	env := smallFleet()
	env.Systems[0].Applications = append(env.Systems[0].Applications, &ApplicationIdentity{Name: AppApacheHTTPServer})
	for _, app := range []string{AppNginx, AppApacheHTTPServer} {
		env.Relationships = append(env.Relationships, &Relationship{
			Type: TalksTo, From: Endpoint{MachineID: "system/db-1"}, To: Endpoint{"system/web", app}, Protocol: "https", Transport: "tcp", Port: 443,
		})
	}
	require.Len(t, slices.Collect(graphOf(t, env).To("system/web", TalksTo)), 2)
}

func TestStoresFollowTheirAccounts(t *testing.T) {
	t.Parallel()
	used := 0
	fleets(t, func(t *testing.T, env *Environment) {
		want := map[[2]Endpoint]bool{}
		for _, a := range env.ServiceAccounts {
			if a.Kind != ServiceAccountObjectStore {
				continue
			}
			for _, host := range a.Hosts {
				for _, app := range a.Applications {
					want[[2]Endpoint{{"system/" + host, app}, {MachineID: "object_store/" + a.ObjectStore}}] = true
				}
			}
		}
		got := map[[2]Endpoint]bool{}
		for _, r := range dependencies(graphOf(t, env), RequirementObjectStorage) {
			got[[2]Endpoint{r.From, r.To}] = true
			require.Equal(t, "https tcp/443", fmt.Sprintf("%s %s/%d", r.Protocol, r.Transport, r.Port))
			used++
		}
		require.Equal(t, want, got)
	})
	assert.Positive(t, used)
}

func TestAnAccountWithoutAGrantUsesNoStore(t *testing.T) {
	env := clockEnvironment(t, sharedSeed(3), EnvironmentOpts{SystemCount: 60})
	require.NotEmpty(t, dependencies(graphOf(t, env), RequirementObjectStorage))
	env.AccessPolicies = nil
	require.Empty(t, dependencies(graphOf(t, env), RequirementObjectStorage))
}

func TestStorageHoldsTheDataOfItsHosts(t *testing.T) {
	t.Parallel()
	hypervisors, databases := 0, 0
	fleets(t, func(t *testing.T, env *Environment) {
		g, machines := graphOf(t, env), machinesByID(env)
		uses := alternatives(dependencies(g, RequirementStorage))
		for from, targets := range uses {
			require.Len(t, targets, 1)
			s := systemOf(t, machines, from.MachineID)
			array, ok := machines[targets[0].To.MachineID].Identity.(*StorageSystemIdentity)
			require.True(t, ok)
			require.NotEqual(t, FamilyStoreOnceOS, array.OS.Family, "a backup appliance is no primary storage")
			require.NotEqual(t, "Alletra MP X10000", array.Model, "it stores objects")
			require.GreaterOrEqual(t, s.Location.ProximityTo(array.Location), SameDatacenter)
			require.Equal(t, "iscsi tcp/3260", fmt.Sprintf("%s %s/%d", targets[0].Protocol, targets[0].Transport, targets[0].Port))
			if from.Software == "" {
				require.Contains(t, []OSType{OSESXi, OSXenDom0, OSOpenStackKVM}, s.OSInfo.Type)
				hypervisors++
			} else {
				require.NotEmpty(t, databaseOn(s, from.Software), "%v", from)
				databases++
			}
		}
	})
	assert.Positive(t, hypervisors)
	assert.Positive(t, databases)
}

func TestBackupsGoWhereTheyAreAccepted(t *testing.T) {
	t.Parallel()
	kinds := map[MachineKind]int{}
	fleets(t, func(t *testing.T, env *Environment) {
		g, machines := graphOf(t, env), machinesByID(env)
		for _, m := range env.Machines() {
			targets := slices.Collect(g.From(m.ID, BacksUpTo))
			s, ok := m.Identity.(*SystemIdentity)
			if !ok {
				require.Empty(t, targets)
				continue
			}
			keep := s.Role == RoleDC || s.Role == RoleServer &&
				(s.Tier == TierProd || hasDatabase(s, []string{"Microsoft SQL Server 2019", "PostgreSQL", "MySQL", "Oracle Database 19c", "IBM Db2"}))
			if s.OSInfo.Type == OSESXi || hypervisorHostLinux[s.OSInfo.Type] {
				keep = false
			}
			if !keep {
				require.Empty(t, targets, m.ID)
				continue
			}
			require.Len(t, targets, 1, m.ID)
			protocol, port := "nfs", 2049
			if s.OSInfo.Type == OSWindows {
				protocol, port = "smb", 445
			}
			require.Equal(t, protocol, targets[0].Protocol)
			require.Equal(t, port, targets[0].Port)
			to := machines[targets[0].To.MachineID]
			kinds[to.Kind]++
			switch id := to.Identity.(type) {
			case *BackupApplianceIdentity:
				require.Contains(t, id.Protocols, protocol)
			case *StorageSystemIdentity:
				require.Equal(t, FamilyStoreOnceOS, id.OS.Family)
			default:
				t.Fatalf("%s takes no backups", to.ID)
			}
		}
	})
	assert.Positive(t, kinds[KindBackupAppliance])
	assert.Positive(t, kinds[KindStorageSystem])
}

func TestMachinesAreAttachedToSwitches(t *testing.T) {
	t.Parallel()
	mounts, attached, single := map[mount]int{}, map[MachineKind]int{}, 0
	fleets(t, func(t *testing.T, env *Environment) {
		g, machines := graphOf(t, env), machinesByID(env)
		top := map[PhysicalLocation]string{}
		core := map[string]int{}
		for _, m := range env.Machines() {
			if n, ok := m.Identity.(*NetworkSystemIdentity); ok && n.L2Switching != nil {
				switch modelMounts[n.Model].mount {
				case topOfRack:
					top[rackOf(*n.Location)] = m.ID
				case inRack:
					core[n.Location.Datacenter]++
				}
			}
		}
		uses := alternatives(dependencies(g, RequirementNetwork))
		for _, m := range env.Machines() {
			targets := uses[Endpoint{MachineID: m.ID}]
			for _, r := range targets {
				sw, ok := machines[r.To.MachineID].Identity.(*NetworkSystemIdentity)
				require.True(t, ok)
				require.NotNil(t, sw.L2Switching)
				require.NotEqual(t, m.ID, r.To.MachineID)
				require.Equal(t, EffectDown, r.Effect)
				require.Empty(t, r.Protocol)
				mounts[modelMounts[sw.Model].mount]++
			}
			if len(targets) > 0 {
				attached[m.Kind]++
			}
			at := m.Location()
			switch id := m.Identity.(type) {
			case *SystemIdentity:
				require.LessOrEqual(t, len(targets), 1, "a host has one network interface")
				if id.Role == RoleWorkstation {
					for _, r := range targets {
						sw := machines[r.To.MachineID].Identity.(*NetworkSystemIdentity)
						require.Equal(t, inCloset, modelMounts[sw.Model].mount)
						require.Equal(t, at.Site, sw.Location.Site)
					}
					continue
				}
				if own := top[rackOf(*at)]; own != "" {
					require.Len(t, targets, 1)
					require.Equal(t, own, targets[0].To.MachineID)
					continue
				}
				require.Len(t, targets, min(1, core[at.Datacenter]))
			case *NetworkSystemIdentity:
				if id.L2Switching != nil && modelMounts[id.Model].mount == inRack {
					require.Empty(t, targets, "a core switch is above the others")
				} else if at.Datacenter != "" {
					require.Len(t, targets, min(2, core[at.Datacenter]))
				}
			case *StorageSystemIdentity, *HCINodeIdentity, *ObjectStoreIdentity:
				require.Len(t, targets, min(2, core[at.Datacenter]), m.ID)
				if len(targets) == 2 {
					id := targets[0].To.MachineID
					require.False(t, slices.ContainsFunc(g.Affected(Endpoint{MachineID: id}), func(i Impact) bool {
						return i.On.MachineID == m.ID && i.Requirement == RequirementNetwork
					}), "one of two switches is enough for %s", m.ID)
				} else if len(targets) == 1 {
					single++
				}
			case *EdgeGatewayIdentity:
				require.Empty(t, targets, "it is not at a site with switches")
			}
		}
	})
	assert.Len(t, mounts, 3)
	for _, kind := range []MachineKind{KindSystem, KindStorageSystem, KindNetworkSystem, KindObjectStore, KindBackupAppliance, KindHCINode, KindMainframe} {
		assert.Positive(t, attached[kind], kind)
	}
	assert.Positive(t, single)
}

func TestEdgeGatewaysComeInOverAVPN(t *testing.T) {
	t.Parallel()
	two := 0
	fleets(t, func(t *testing.T, env *Environment) {
		g, machines := graphOf(t, env), machinesByID(env)
		gateways := 0
		for _, n := range env.NetworkSystems {
			if n.VPNTermination != nil {
				gateways++
			}
		}
		uses := alternatives(dependencies(g, RequirementWAN))
		for _, m := range env.Machines() {
			targets := uses[Endpoint{MachineID: m.ID}]
			if m.Kind != KindEdgeGateway {
				require.Empty(t, targets)
				continue
			}
			require.Len(t, targets, min(2, gateways))
			for i, r := range targets {
				require.NotNil(t, machines[r.To.MachineID].Identity.(*NetworkSystemIdentity).VPNTermination)
				require.Equal(t, i > 0, r.Standby)
				require.Equal(t, "udp/4500", fmt.Sprintf("%s/%d", r.Transport, r.Port))
			}
			if len(targets) == 2 {
				two++
			}
		}
	})
	assert.Positive(t, two)
}

// survives fails the nodes of a cluster one after the other. The others notice nothing up to
// a number of them, and after that each one suffers from it.
func survives(t *testing.T, env *Environment, lost int, beyond FailureEffect) {
	g, size := graphOf(t, env), len(env.HCINodes)
	require.Len(t, ofType(g, ReplicatesTo), size*(size-1))
	require.Empty(t, ofType(g, TalksTo), "the vendor's ports are not known")
	var failed []Endpoint
	for i, m := range env.Machines()[:min(lost+1, size)] {
		failed = append(failed, Endpoint{MachineID: m.ID})
		impacts := g.Affected(failed...)
		if i < lost {
			require.Empty(t, impacts, "%d of %d failed", i+1, size)
			continue
		}
		require.Len(t, impacts, size-len(failed), "%d of %d failed", i+1, size)
		for _, impact := range impacts {
			require.Equal(t, beyond, impact.Effect)
		}
	}
}

// Each vendor documents how many nodes a cluster can lose, by its size, and what happens
// when it loses more.
func TestClustersSurviveWhatTheVendorSays(t *testing.T) {
	for name, tc := range map[string]struct {
		vendor     ApplianceVendor
		family     ApplianceOSFamily
		hypervisor OSType
		lost       map[int]int // by the number of nodes
		beyond     FailureEffect
	}{
		"HyperFlex":         {"Cisco", "HX Data Platform", OSESXi, map[int]int{1: 0, 2: 1, 3: 1, 4: 1, 5: 2, 6: 2, 32: 2}, EffectDown},
		"Nutanix with AHV":  {"Nutanix", "AOS", OSNutanixAHV, map[int]int{1: 0, 2: 1, 3: 1, 4: 1, 5: 1, 32: 1}, EffectDown},
		"Nutanix with ESXi": {"Nutanix", "AOS", OSESXi, map[int]int{1: 0, 2: 1, 3: 1, 4: 1, 5: 1, 48: 1}, EffectDown},
		"vSAN":              {"VMware", "vSAN", OSESXi, map[int]int{1: 0, 2: 1, 3: 1, 5: 1, 6: 1, 7: 1, 64: 1}, EffectDegraded},
	} {
		for size, lost := range tc.lost {
			t.Run(fmt.Sprintf("%s, %d nodes", name, size), func(t *testing.T) {
				survives(t, clusterOf(size, tc.vendor, tc.family, tc.hypervisor), lost, tc.beyond)
			})
		}
	}
}

// The clusters that Blitz generates are of a type that it knows.
func TestGeneratedClustersSurvive(t *testing.T) {
	for size, lost := range map[int]int{3: 1, 4: 1, 5: 2, 32: 2} {
		t.Run(fmt.Sprintf("%d nodes", size), func(t *testing.T) {
			env := &Environment{HCINodes: clockEnvironment(t, sharedSeed(1), EnvironmentOpts{HCINodeCount: size}).HCINodes}
			for _, n := range env.HCINodes {
				n.Clock, n.Location = nil, nil
			}
			survives(t, env, lost, EffectDown)
		})
	}
}

// Whatever takes a conversation is in the graph as one too, so that a consumer
// of conversations looks at one type only.
func TestConversationsAreImplied(t *testing.T) {
	t.Parallel()
	reversed := 0
	fleets(t, func(t *testing.T, env *Environment) {
		g := graphOf(t, env)
		talks := map[Relationship]int{}
		for _, r := range ofType(g, TalksTo) {
			talks[r]++
			require.NotEmpty(t, r.Protocol)
			require.Contains(t, []string{"tcp", "udp"}, r.Transport)
			require.Positive(t, r.Port)
			require.False(t, r.OpenedByTarget, "From is always the client")
			require.Empty(t, r.Requirement)
		}
		for r, n := range talks {
			require.Equal(t, 1, n, "%v", r)
		}
		for r := range g.All() {
			if r.Type == TalksTo || r.Protocol == "" {
				continue
			}
			talk := Relationship{Type: TalksTo, From: r.From, To: r.To, Protocol: r.Protocol, Transport: r.Transport, Port: r.Port}
			if r.OpenedByTarget {
				talk.From, talk.To = r.To, r.From
				reversed++
			}
			if r.Standby {
				continue // another relationship may imply the same one
			}
			require.Equal(t, 1, talks[talk], "%v", r)
		}
	})
	assert.Positive(t, reversed)
}

// A standby is not talked to for the dependency's sake.
func TestStandbyHasNoConversation(t *testing.T) {
	env := smallFleet()
	g := graphOf(t, env)
	require.Len(t, dependencies(g, RequirementDatabase), 2)
	require.Equal(t, []Relationship{
		{Type: TalksTo, From: Endpoint{"system/app", "Node.js"}, To: Endpoint{"system/db-1", AppPostgreSQL}, Protocol: "postgresql", Transport: "tcp", Port: 5432},
	}, slices.Collect(g.From("system/app", TalksTo)))
	require.Equal(t, []Relationship{
		{Type: TalksTo, From: Endpoint{"system/db-2", AppPostgreSQL}, To: Endpoint{"system/db-1", AppPostgreSQL}, Protocol: "postgresql", Transport: "tcp", Port: 5432},
	}, slices.Collect(g.From("system/db-2", TalksTo)), "it fetches the changes")
}

func TestEveryRelationshipHasRealEnds(t *testing.T) {
	t.Parallel()
	kinds := map[MachineKind]bool{}
	fleets(t, func(t *testing.T, env *Environment) {
		g, machines := graphOf(t, env), machinesByID(env)
		all := map[Relationship]bool{}
		for r := range g.All() {
			require.False(t, all[r], "%v is there twice", r)
			all[r] = true
			for _, e := range []Endpoint{r.From, r.To} {
				m, ok := machines[e.MachineID]
				require.True(t, ok, "%v", r)
				kinds[m.Kind] = true
				if e.Software != "" {
					s := systemOf(t, machines, e.MachineID)
					require.True(t, s.runs(e.Software) || s.runsService(e.Software), "%v", r)
				}
			}
			require.NotEqual(t, r.From, r.To)
			if r.Type != DependsOn {
				require.Zero(t, r.Requirement+string(r.Effect))
				require.Zero(t, r.Needed)
				require.False(t, r.Standby)
			}
		}
		// Both directions hold the same.
		from, to := 0, 0
		for id := range machines {
			for _, kind := range []RelationshipType{DependsOn, TalksTo, ReplicatesTo, BacksUpTo} {
				for r := range g.From(id, kind) {
					require.True(t, all[r] && r.Type == kind && r.From.MachineID == id)
					from++
				}
				for r := range g.To(id, kind) {
					require.True(t, all[r] && r.Type == kind && r.To.MachineID == id)
					to++
				}
			}
		}
		require.Equal(t, len(all), from)
		require.Equal(t, len(all), to)
	})
	assert.Len(t, kinds, 8, "every kind of machine relates to another")
}

// A conversation may be listed although another relationship implies it.
func TestListedConversationCountsOnce(t *testing.T) {
	for _, first := range []bool{true, false} {
		env := smallFleet()
		talk := &Relationship{Type: TalksTo, From: Endpoint{"system/app", appNodeJS}, To: Endpoint{"system/db-1", AppPostgreSQL}, Protocol: "postgresql", Transport: "tcp", Port: 5432}
		if first {
			env.Relationships = append([]*Relationship{talk}, env.Relationships...)
		} else {
			env.Relationships = append(env.Relationships, talk)
		}
		g, err := NewRelationshipGraph(env)
		require.NoError(t, err, "listed first: %v", first)
		require.Len(t, slices.Collect(g.From("system/app", TalksTo)), 1)
	}
}

// The environment must not hold what the graph can tell from its other lists.
func TestStoredRelationshipsRepeatNothing(t *testing.T) {
	t.Parallel()
	fleets(t, func(t *testing.T, env *Environment) {
		all := map[Relationship]bool{}
		for r := range graphOf(t, env).All() {
			all[r] = true
		}
		require.NotEmpty(t, env.Relationships)
		// A copy, because other tests read env at the same time.
		without := &Environment{}
		from, to := reflect.ValueOf(env).Elem(), reflect.ValueOf(without).Elem()
		for i := range from.NumField() {
			if f := from.Type().Field(i); f.IsExported() && f.Name != "Relationships" {
				to.Field(i).Set(from.Field(i))
			}
		}
		derived := map[Relationship]bool{}
		for r := range graphOf(t, without).All() {
			derived[r] = true
		}
		for _, r := range env.Relationships {
			require.False(t, derived[*r], "%v", *r)
			require.True(t, all[*r], "%v", *r)
		}
	})
}

// smallFleet is a hand-built environment: a program that uses a replicated
// database, behind a web server, with everything on one switch.
func smallFleet() *Environment {
	host := func(name string, apps ...string) *SystemIdentity {
		s := &SystemIdentity{Hostname: name, Role: RoleServer}
		for _, app := range apps {
			s.Applications = append(s.Applications, &ApplicationIdentity{Name: app})
		}
		return s
	}
	db := func(name string) *SystemIdentity {
		s := host(name, AppPostgreSQL)
		s.Services = []*ServiceIdentity{{Name: "postgresql"}}
		return s
	}
	env := &Environment{
		Systems:        []*SystemIdentity{host("web", AppNginx), host("app", appNodeJS, "Redis"), db("db-1"), db("db-2")},
		StorageSystems: []*StorageSystemIdentity{{Serial: "A1"}},
		NetworkSystems: []*NetworkSystemIdentity{{Hostname: "sw-1"}, {Hostname: "sw-2"}},
	}
	on := func(id string, software ...string) Endpoint { return Endpoint{id, strings.Join(software, "")} }
	env.Relationships = []*Relationship{
		{Type: DependsOn, From: on("system/web", AppNginx), To: on("system/app", appNodeJS), Requirement: RequirementBackend, Needed: 1, Effect: EffectDown},
		{Type: DependsOn, From: on("system/app", appNodeJS), To: on("system/db-1", AppPostgreSQL), Requirement: RequirementDatabase, Needed: 1, Effect: EffectDown, Protocol: "postgresql", Transport: "tcp", Port: 5432},
		{Type: DependsOn, From: on("system/app", appNodeJS), To: on("system/db-2", AppPostgreSQL), Requirement: RequirementDatabase, Needed: 1, Effect: EffectDown, Standby: true, Protocol: "postgresql", Transport: "tcp", Port: 5432},
		{Type: DependsOn, From: on("system/app", appNodeJS), To: on("system/app", "Redis"), Requirement: RequirementCache, Needed: 1, Effect: EffectDegraded},
		{Type: DependsOn, From: on("system/db-1", AppPostgreSQL), To: on("storage_system/A1"), Requirement: RequirementStorage, Needed: 1, Effect: EffectDown},
		{Type: DependsOn, From: on("storage_system/A1"), To: on("network_system/sw-1"), Requirement: RequirementNetwork, Needed: 1, Effect: EffectDown},
		{Type: DependsOn, From: on("storage_system/A1"), To: on("network_system/sw-2"), Requirement: RequirementNetwork, Needed: 1, Effect: EffectDown},
		{Type: ReplicatesTo, From: on("system/db-1", AppPostgreSQL), To: on("system/db-2", AppPostgreSQL), Protocol: "postgresql", Transport: "tcp", Port: 5432, OpenedByTarget: true},
	}
	return env
}

func TestAffected(t *testing.T) {
	g := graphOf(t, smallFleet())
	node, nginx, postgres := Endpoint{"system/app", appNodeJS}, Endpoint{"system/web", AppNginx}, Endpoint{"system/db-1", AppPostgreSQL}
	backend := Impact{nginx, RequirementBackend, EffectDown}
	database := Impact{node, RequirementDatabase, EffectDown}
	cache := Impact{node, RequirementCache, EffectDegraded}
	storage := Impact{postgres, RequirementStorage, EffectDown}
	network := Impact{Endpoint{MachineID: "storage_system/A1"}, RequirementNetwork, EffectDown}
	machine := func(ids ...string) []Endpoint {
		var out []Endpoint
		for _, id := range ids {
			out = append(out, Endpoint{MachineID: id})
		}
		return out
	}
	for name, tc := range map[string]struct {
		failed []Endpoint
		want   []Impact
	}{
		"nothing":                           {nil, nil},
		"unknown machine":                   {machine("system/nobody"), nil},
		"nothing needs it":                  {machine("system/web"), nil},
		"primary, the standby takes over":   {machine("system/db-1"), nil},
		"standby":                           {machine("system/db-2"), nil},
		"both databases":                    {machine("system/db-1", "system/db-2"), []Impact{backend, database}},
		"named twice":                       {machine("system/db-1", "system/db-1"), nil},
		"array":                             {machine("storage_system/A1"), []Impact{storage}},
		"array and standby":                 {machine("storage_system/A1", "system/db-2"), []Impact{backend, database, storage}},
		"one of two switches":               {machine("network_system/sw-1"), nil},
		"both switches":                     {machine("network_system/sw-1", "network_system/sw-2"), []Impact{storage, network}},
		"degraded is not passed on":         {[]Endpoint{{"system/app", "Redis"}}, []Impact{cache}},
		"software that nothing needs":       {[]Endpoint{{"system/app", "nginx"}}, nil},
		"software":                          {[]Endpoint{node}, []Impact{backend}},
		"a machine takes its software":      {machine("system/app"), []Impact{backend}},
		"software, then its machine":        {[]Endpoint{node, {MachineID: "system/app"}}, []Impact{backend}},
		"service of the installed database": {[]Endpoint{{"system/db-1", "postgresql"}, {MachineID: "system/db-2"}}, []Impact{backend, database}},
	} {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, tc.want, g.Affected(tc.failed...))
			slices.Reverse(tc.failed)
			assert.Equal(t, tc.want, g.Affected(tc.failed...), "the order does not matter")
		})
	}
}

// The array of a database must not take its standby along.
func TestStandbyKeepsItsDataElsewhere(t *testing.T) {
	t.Parallel()
	pairs := 0
	fleets(t, func(t *testing.T, env *Environment) {
		g := graphOf(t, env)
		arrays := 0
		for _, s := range env.StorageSystems {
			if s.OS.Family != FamilyStoreOnceOS && s.Model != "Alletra MP X10000" {
				arrays++
			}
		}
		on := map[Endpoint]string{}
		for _, r := range dependencies(g, RequirementStorage) {
			on[r.From] = r.To.MachineID
		}
		for _, r := range ofType(g, ReplicatesTo) {
			if on[r.From] != "" && arrays > 1 {
				require.NotEqual(t, on[r.From], on[r.To], "%v", r)
				pairs++
			}
		}
	})
	assert.Positive(t, pairs)
}

// Two machines may need each other: a web server on each proxies to a program
// on the other. A walk has to end, and to blame neither.
func TestAffectedInACircle(t *testing.T) {
	both := func(name string) *SystemIdentity {
		return &SystemIdentity{Hostname: name, Applications: []*ApplicationIdentity{{Name: AppNginx}, {Name: appNodeJS}}}
	}
	env := &Environment{Systems: []*SystemIdentity{both("a"), both("b")}}
	whole := func(id string) Endpoint { return Endpoint{MachineID: "system/" + id} }
	need := func(from, to Endpoint) *Relationship {
		return &Relationship{Type: DependsOn, From: from, To: to, Requirement: "peer", Needed: 1, Effect: EffectDown}
	}
	env.Relationships = []*Relationship{need(whole("a"), whole("b")), need(whole("b"), whole("a"))}
	assert.Equal(t, []Impact{{whole("b"), "peer", EffectDown}}, graphOf(t, env).Affected(whole("a")))

	on := func(id, software string) Endpoint { return Endpoint{"system/" + id, software} }
	env.Relationships = []*Relationship{need(on("a", AppNginx), on("b", appNodeJS)), need(on("b", AppNginx), on("a", appNodeJS))}
	assert.Equal(t, []Impact{{on("b", AppNginx), "peer", EffectDown}}, graphOf(t, env).Affected(whole("a")))
}

// One machine must not take down a fleet that has a second one for its part.
func TestRedundancyHoldsInAFleet(t *testing.T) {
	t.Parallel()
	checked := 0
	fleets(t, func(t *testing.T, env *Environment) {
		g := graphOf(t, env)
		controllers := env.Directory.DomainControllers
		if len(controllers) < 2 {
			return
		}
		checked++
		for _, dc := range controllers[:2] {
			for _, i := range g.Affected(Endpoint{MachineID: "system/" + dc.Hostname}) {
				require.NotEqual(t, RequirementDirectory, i.Requirement, "%v", i)
			}
		}
		// Without any, hosts are degraded, and go on serving.
		var all []Endpoint
		for _, dc := range controllers {
			all = append(all, Endpoint{MachineID: "system/" + dc.Hostname})
		}
		hosts := 0
		for _, i := range g.Affected(all...) {
			if i.Requirement == RequirementDirectory && i.On.Software == "" {
				require.Equal(t, EffectDegraded, i.Effect)
				hosts++
			}
		}
		require.Equal(t, len(env.Systems)-len(controllers), hosts)
	})
	assert.Positive(t, checked)
}

func TestRelationshipsFollowTheirSeed(t *testing.T) {
	opts := EnvironmentOpts{SystemCount: 60, StorageSystemCount: 8, NetworkSystemCount: 12}
	first := clockEnvironment(t, sharedSeed(42), opts)
	require.NotEmpty(t, first.Relationships)
	assert.Equal(t, first, clockEnvironment(t, sharedSeed(42), opts))

	seeds := sharedSeed(42)
	seeds.Relationships = 43
	other := clockEnvironment(t, seeds, opts)
	assert.NotEqual(t, first.Relationships, other.Relationships)
	first.Relationships, other.Relationships = nil, nil
	assert.Equal(t, first, other)
}

// A new machine changes only the relationships it becomes part of.
func TestMoreMachinesKeepTheRelationshipsOfTheOthers(t *testing.T) {
	t.Parallel()
	for seed := range int64(30) {
		opts := EnvironmentOpts{SystemCount: 40, StorageSystemCount: 5, NetworkSystemCount: 10, ObjectStoreCount: 2}
		more := opts
		more.StorageSystemCount++
		more.NetworkSystemCount += 2
		more.ObjectStoreCount++
		more.BackupApplianceCount = 2
		more.EdgeGatewayCount = 3
		more.RequiredHosts = []HostRequirement{
			{Applications: []string{AppNginx}}, {Applications: []string{AppPostgreSQL}}, {Applications: []string{AppPostgreSQL}},
			{Applications: []string{AppPostgreSQL}}, {OS: OSMacOS}, {OS: OSESXi}, {OS: OSAIX},
		}
		before, after := clockEnvironment(t, sharedSeed(seed), opts), clockEnvironment(t, sharedSeed(seed), more)
		require.Greater(t, len(after.Machines()), len(before.Machines()))
		require.Greater(t, requireRelationshipsKept(t, before, after, fmt.Sprintf("seed %d", seed)), len(before.Relationships)/3, "seed %d", seed)
	}
}

// requireRelationshipsKept requires that after, which is before with more
// machines, changes only the relationships that new machines take part in.
func requireRelationshipsKept(t *testing.T, before, after *Environment, at string) (kept int) {
	t.Helper()
	old := machinesByID(before)

	type requirement struct {
		from Endpoint
		kind RelationshipType
		name string
	}
	about := func(r *Relationship) requirement { return requirement{r.From, r.Type, r.Requirement} }
	joined, now, moved := map[requirement]bool{}, map[Relationship]bool{}, map[string]bool{}
	for r := range graphOf(t, after).All() {
		now[r] = true
		if _, known := old[r.To.MachineID]; !known {
			joined[about(&r)] = true
		}
		if _, known := old[r.From.MachineID]; !known && strings.HasPrefix(r.Requirement, requirementPool) {
			moved[r.Requirement] = true // to a new load balancer
		}
	}
	for _, r := range before.Relationships {
		if joined[about(r)] || moved[r.Requirement] {
			continue // it now uses a new machine
		}
		if r.Requirement == RequirementStorage && slices.ContainsFunc(before.Relationships, func(c *Relationship) bool {
			return c.Type == ReplicatesTo && c.To == r.From && joined[requirement{c.From, DependsOn, RequirementStorage}]
		}) {
			continue // its primary now uses the new array, so the array that one had is free for it
		}
		if r.Type == TalksTo && old[r.To.MachineID].Kind == KindNetworkSystem {
			continue // a user goes to a web server, and a new one may be behind another load balancer
		}
		require.True(t, now[*r], "%s: %v is gone", at, *r)
		kept++
	}
	return kept
}

func TestSmallFleetsHaveAGraph(t *testing.T) {
	for seed := range int64(60) {
		env := clockEnvironment(t, sharedSeed(seed), EnvironmentOpts{SystemCount: 1, StorageSystemCount: 1, NetworkSystemCount: 1, HCINodeCount: 1})
		graphOf(t, env)
	}
	assert.Empty(t, slices.Collect(graphOf(t, &Environment{}).All()))

	// Machines that nothing is known about.
	bare := &Environment{
		Systems:        []*SystemIdentity{{Hostname: "one"}, {Hostname: "one"}, {Hostname: "dc", Role: RoleDC}},
		StorageSystems: []*StorageSystemIdentity{{}}, NetworkSystems: []*NetworkSystemIdentity{{}}, ObjectStores: []*ObjectStoreIdentity{{}},
		BackupAppliances: []*BackupApplianceIdentity{{}}, Mainframes: []*MainframeIdentity{{}}, EdgeGateways: []*EdgeGatewayIdentity{{}},
		HCINodes: []*HCINodeIdentity{{Hostname: "h1"}, {Hostname: "h2"}},
	}
	assert.Empty(t, slices.Collect(graphOf(t, bare).All()), "nodes in no cluster are not one cluster")
	assert.NotPanics(t, func() { assignRelationships(bare, 1) })
	graphOf(t, bare)
}

func TestNewRelationshipGraphRejects(t *testing.T) {
	good := Relationship{Type: DependsOn, From: Endpoint{"system/app", appNodeJS}, To: Endpoint{"system/db-1", AppPostgreSQL}, Requirement: "x", Needed: 1, Effect: EffectDown}
	with := func(change func(*Relationship)) []*Relationship {
		r := good
		change(&r)
		return []*Relationship{&r}
	}
	for name, tc := range map[string]struct {
		relationships []*Relationship
		want          string
	}{
		"nil":                 {[]*Relationship{nil}, "relationships[0] is nil"},
		"no type":             {with(func(r *Relationship) { r.Type = "" }), "has no type"},
		"unknown machine":     {with(func(r *Relationship) { r.To = Endpoint{MachineID: "system/nobody"} }), `"system/nobody"`},
		"unknown from":        {with(func(r *Relationship) { r.From.MachineID = "" }), `""`},
		"unknown software":    {with(func(r *Relationship) { r.From.Software = "COBOL" }), `"COBOL"`},
		"software on a box":   {with(func(r *Relationship) { r.To = Endpoint{"storage_system/A1", "x"} }), `"x"`},
		"itself":              {with(func(r *Relationship) { r.To = r.From }), "itself"},
		"no requirement":      {with(func(r *Relationship) { r.Requirement = "" }), "requirement"},
		"needs none":          {with(func(r *Relationship) { r.Needed = 0 }), "needs 0 of 1"},
		"needs more":          {with(func(r *Relationship) { r.Needed = 2 }), "needs 2 of 1"},
		"no effect":           {with(func(r *Relationship) { r.Effect = "" }), "effect"},
		"negative port":       {with(func(r *Relationship) { r.Port = -1 }), "port -1"},
		"port too high":       {with(func(r *Relationship) { r.Port = 65536 }), "port 65536"},
		"port of no protocol": {with(func(r *Relationship) { r.Port = 1 }), "protocol"},
		"no port":             {with(func(r *Relationship) { r.Protocol, r.Transport = "https", "tcp" }), "port 0"},
		"no transport":        {with(func(r *Relationship) { r.Protocol, r.Port = "https", 443 }), `the transport ""`},
		"unknown transport":   {with(func(r *Relationship) { r.Protocol, r.Transport, r.Port = "https", "pigeon", 443 }), `the transport "pigeon"`},
		"only a standby":      {with(func(r *Relationship) { r.Standby = true }), `requirement "x" of "system/app" has only standbys`},
		"standby of nothing":  {with(func(r *Relationship) { r.Type, r.Requirement, r.Needed, r.Effect, r.Standby = TalksTo, "", 0, "", true }), "only a depends_on"},
		"twice":               {[]*Relationship{&good, &good}, "is there twice"},
		"twice the target":    {append(with(func(r *Relationship) { r.Standby = true }), &good), `has the target "system/db-1" twice`},
		"asks without clock":  {with(func(r *Relationship) { r.From.Software, r.Protocol, r.Transport, r.Port = "", "ntp", "udp", 123 }), "no clock"},
		"asked back": {[]*Relationship{{Type: ReplicatesTo, From: good.To, To: good.From, Protocol: "ntp", Transport: "udp", Port: 123, OpenedByTarget: true}},
			`"system/app" ask for the time, but it has no clock`},
		"server as client": {[]*Relationship{{Type: TalksTo, From: good.From, To: good.To, OpenedByTarget: true}}, "opened by its target"},
		"disagreement": {append(with(func(r *Relationship) { r.Effect = EffectDegraded; r.To.MachineID = "system/db-2" }), &good),
			"disagree"},
	} {
		t.Run(name, func(t *testing.T) {
			env := smallFleet()
			env.Relationships = tc.relationships
			g, err := NewRelationshipGraph(env)
			require.ErrorContains(t, err, tc.want)
			require.Nil(t, g)
		})
	}

	env := smallFleet()
	env.Relationships = with(func(r *Relationship) { r.Type, r.Requirement, r.Needed, r.Effect = "manages", "", 0, "" })
	require.Len(t, slices.Collect(graphOf(t, env).From("system/app", "manages")), 1, "a later build may add a type")

	env.Relationships = with(func(r *Relationship) { r.To.Software = "postgresql" })
	require.Equal(t, AppPostgreSQL, slices.Collect(graphOf(t, env).From("system/app", DependsOn))[0].To.Software, "the service is the application")

	env = smallFleet()
	env.Directory = &Directory{CAHost: "nobody"}
	env.Systems[0].OSInfo.Type = OSWindows
	_, err := NewRelationshipGraph(env)
	require.ErrorContains(t, err, `"system/nobody"`)
}

// Each machine in a rack relates to every top-of-rack switch there, and an environment from
// another process can have any number. TestClusterLimits has the nodes of a cluster.
func TestNewRelationshipGraphLimitsWhatMultiplies(t *testing.T) {
	for name, tc := range map[string]struct {
		most int
		env  func(n int) *Environment
		want string
	}{
		"switches of a rack": {maxRackHeight, func(n int) *Environment {
			env := &Environment{Systems: []*SystemIdentity{{Hostname: "web", Location: &PhysicalLocation{Site: "s", Rack: "r"}}}}
			for i := range n {
				for _, rack := range []string{"r", "other"} {
					env.NetworkSystems = append(env.NetworkSystems, &NetworkSystemIdentity{
						Hostname: fmt.Sprintf("%s-%d", rack, i), Model: "EX4300-48T", L2Switching: &L2SwitchingCapability{}, Location: &PhysicalLocation{Site: "s", Rack: rack},
					})
					if i == maxRackHeight {
						break // only the first rack has too many
					}
				}
			}
			return env
		}, `the rack "s/r" has more than 100 top-of-rack switches`},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := NewRelationshipGraph(tc.env(tc.most))
			require.NoError(t, err)

			g, err := NewRelationshipGraph(tc.env(tc.most + 1))
			require.EqualError(t, err, tc.want)
			require.Nil(t, g)
		})
	}
}

func TestRelationshipGraphDoesNotFollowTheEnvironment(t *testing.T) {
	env := smallFleet()
	g := graphOf(t, env)
	want := slices.Collect(g.All())
	require.NotEmpty(t, want)
	env.Relationships[0].Type = BacksUpTo
	env.Relationships = nil
	assert.Equal(t, want, slices.Collect(g.All()))
	for range g.All() {
		break // stopping early is fine
	}
	for range g.From("system/app", DependsOn) {
		break
	}
}

func TestRelationshipGraphIsSafeForConcurrentUse(t *testing.T) {
	g := graphOf(t, smallFleet())
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 100 {
				assert.Len(t, slices.Collect(g.From("system/app", DependsOn)), 3)
				assert.Len(t, slices.Collect(g.To("system/db-1", TalksTo)), 2)
				assert.Len(t, g.Affected(Endpoint{MachineID: "system/db-1"}, Endpoint{MachineID: "system/db-2"}), 2)
			}
		})
	}
	wg.Wait()
}

func BenchmarkRelationshipGraph(b *testing.B) {
	env, err := GenerateEnvironment(sharedSeed(1), &EnvironmentOpts{
		SystemCount: 1000, StorageSystemCount: 20, NetworkSystemCount: 60, Now: clockNow,
	})
	require.NoError(b, err)
	g := graphOf(b, env)
	machines := env.Machines()
	b.Run("build", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			graphOf(b, env)
		}
	})
	b.Run("neighbors of every machine", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			n := 0
			for _, m := range machines {
				for range g.From(m.ID, TalksTo) {
					n++
				}
			}
			if n == 0 {
				b.Fatal("no relationships")
			}
		}
	})
	b.Run("affected by each machine", func(b *testing.B) {
		b.ReportAllocs()
		i := 0
		for b.Loop() {
			g.Affected(Endpoint{MachineID: machines[i%len(machines)].ID})
			i++
		}
	})
	core := slices.IndexFunc(env.NetworkSystems, func(n *NetworkSystemIdentity) bool {
		return n.L2Switching != nil && modelMounts[n.Model].mount == inRack
	})
	require.GreaterOrEqual(b, core, 0)
	b.Run("affected by a core switch", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			g.Affected(Endpoint{MachineID: "network_system/" + env.NetworkSystems[core].Hostname})
		}
	})
}

// The memory that the relationships take grows with the fleet, not with its square. Time
// does not tell that here. Each machine looks at every candidate for some purposes, which
// costs next to nothing, unless coverage counts each step atomically.
func TestRelationshipsGrowWithTheFleet(t *testing.T) {
	allocated := func(machines int) float64 {
		env := clockEnvironment(t, sharedSeed(42), EnvironmentOpts{SystemCount: machines})
		env.Relationships = nil
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		assignRelationships(env, 1)
		runtime.ReadMemStats(&after)
		require.NotEmpty(t, env.Relationships)
		return float64(after.TotalAlloc - before.TotalAlloc)
	}
	require.Less(t, allocated(6000)/allocated(1500), 6.0, "four times the machines")
}

func TestRelationshipsOfOneSystemTakeLinearTime(t *testing.T) {
	scaletest.RequireLinear(t, 5000, func(programs int) func() {
		env := &Environment{Systems: []*SystemIdentity{{Hostname: "client"}, {Hostname: "server"}}}
		for i := range programs {
			name := fmt.Sprintf("program-%d", i)
			env.Systems[1].Applications = append(env.Systems[1].Applications, &ApplicationIdentity{Name: name})
			env.Relationships = append(env.Relationships, &Relationship{Type: TalksTo, From: Endpoint{MachineID: "system/client"}, To: Endpoint{"system/server", name}})
		}
		return func() {
			_, err := NewRelationshipGraph(env)
			require.NoError(t, err)
		}
	})
}

// TestEnvironmentSharesOneGraph pins that every caller gets the same graph and
// that it finds machines both ways.
func TestEnvironmentSharesOneGraph(t *testing.T) {
	env, err := GenerateEnvironment(NewSeedConfig(), &EnvironmentOpts{SystemCount: 5})
	require.NoError(t, err)
	graph, err := env.RelationshipGraph()
	require.NoError(t, err)
	require.NotNil(t, graph)
	again, err := env.RelationshipGraph()
	require.NoError(t, err)
	require.Same(t, graph, again)

	for _, m := range env.Machines() {
		require.Equal(t, m.ID, graph.MachineID(m.Identity))
		got, ok := graph.Machine(m.ID)
		require.True(t, ok)
		require.Equal(t, m.Kind, got.Kind)
		require.Same(t, m.Identity, got.Identity)
	}
	require.Empty(t, graph.MachineID(&SystemIdentity{}))
	_, ok := graph.Machine("system/none")
	require.False(t, ok)

	broken := &Environment{Relationships: []*Relationship{nil}}
	_, err = broken.RelationshipGraph()
	require.Error(t, err)
}
