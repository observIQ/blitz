package datagen

import (
	"cmp"
	"errors"
	"fmt"
	"math/rand"
	"net"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Part is one of the base lists of an Environment, or its domain. Everything else in
// it is derived from these. The name is the one of the wire field.
type Part string

// The parts of an Environment.
const (
	PartDomain           Part = "domain"
	PartNetworks         Part = "networks"
	PartUsers            Part = "users"
	PartGroups           Part = "groups"
	PartSystems          Part = "systems"
	PartStorageSystems   Part = "storage_systems"
	PartNetworkSystems   Part = "network_systems"
	PartObjectStores     Part = "object_stores"
	PartBackupAppliances Part = "backup_appliances"
	PartHCINodes         Part = "hci_nodes"
	PartMainframes       Part = "mainframes"
	PartEdgeGateways     Part = "edge_gateways"
)

var parts = []Part{
	PartDomain, PartNetworks, PartUsers, PartGroups, PartSystems, PartStorageSystems, PartNetworkSystems,
	PartObjectStores, PartBackupAppliances, PartHCINodes, PartMainframes, PartEdgeGateways,
}

// Parts lists the parts in the order in which they are generated. A part refers only
// to those before it.
func Parts() []Part { return slices.Clone(parts) }

// Contributor changes an environment while GenerateEnvironment builds it. Its methods
// are called in the order they are listed in. An error from any of them ends the build
// and is returned as it is, so it says who caused it.
//
// The functions that a method gets check what it has done, and say what is wrong with
// it. The method calls them after each change by one party, to know whom to blame.
type Contributor interface {
	// Seeds returns the seeds to replace, by their key in the configuration. now is
	// what the environment takes as the time. Whoever makes the SeedConfig calls it,
	// before GenerateEnvironment.
	Seeds(now time.Time) (map[string]int64, error)
	// Begin starts an environment. When the one before was impossible with its seed, what
	// was asked for it does not count any more. Whoever calls Seeds calls it too, for each
	// try.
	Begin()
	// Values may replace the values that users get one of. name is one of
	// UserValueNames, and builtIn has to stay as it is.
	Values(name string, builtIn []WeightedValue, use func([]WeightedValue) error) error
	// Override may replace a part of env, which has the built-in one, and all the
	// parts before it. It calls check once when it has. The machines come when all
	// built-in ones have their addresses, and what is generated later builds on the new
	// part.
	Override(part Part, env *Environment, check func() error) error
	// Add may append to parts of env, which has all of them. check is about one part.
	Add(env *Environment, check func(Part) error) error
	// Blame returns err with the name of whoever has replaced part.
	Blame(part Part, err error) error
	// Names may give the subjects, which are machines of env, other hostnames, by calling
	// rename with one for each of them. An empty one leaves the name as it is. first is
	// the position of the first subject among all machines that are named, which stays
	// the same however many come later. It is called again for machines that are added
	// for opts.Partitions.
	Names(env *Environment, subjects []Machine, first int, rename func([]string) error) error
	// Identities may set env.ExtraIdentities. env has all its machines, with their final
	// names.
	Identities(env *Environment) error
	// Finish is the last chance to refuse the contributions.
	Finish() error
}

// ExtraIdentity is an identity of a type that only plugins know.
type ExtraIdentity struct {
	TypeURL string // "type.googleapis.com/acme.medical.v1.InfusionPump"
	Value   []byte // the message
}

// timeServerNames are the hosts that assignClocks adds later.
var timeServerNames = []string{"ntp-01", "ntp-02", "ntp-03", "ntp-04"}

// contribution is the state of a build that a Contributor takes part in.
type contribution struct {
	by  Contributor
	env *Environment
	// draws is the domain that the stages draw from. It is there without a request too,
	// and has a certificate authority whatever its type.
	draws *DomainIdentity
	opts  *EnvironmentOpts
	seed  int64 // for what a contribution leaves open
	// book has the addresses, once the built-in machines have theirs.
	book *addressBook
	// later has the parts with machines that env does not have yet.
	later *Environment
	// replaced has the parts that a contribution has taken the place of.
	replaced map[Part]bool
	// checked is how many entries of each part are known to be good.
	checked map[Part]int
	// open are the interfaces of the part being checked, and what each has left open.
	open []openPort
	// order lists the machines as they are named: the ones there first come first, so
	// a machine more never moves the others.
	order []Machine
	named int // how many of them have their final name
}

// openPort is an interface of a contributed machine.
type openPort struct {
	*NetworkInterface
	owner string // in errors
	r     *rand.Rand
	// inSubnet is set when the contribution says which subnet it is in, by its ID or
	// by an address.
	inSubnet bool
	// dataPort is set for one of a network device, which need not have an IP address.
	dataPort bool
}

// override lets the contributor replace a part that was just generated.
func (c *contribution) override(part Part) error {
	if c.idle() {
		return nil
	}
	machines := c.machinesOf(part)
	err := c.by.Override(part, c.env, func() error {
		c.checked[part] = 0
		if part != PartDomain && c.env.length(part) == 0 {
			return errors.New("the new list has no entries")
		}
		c.replaced[part] = true
		for _, m := range machines {
			c.book.release(m)
		}
		return c.check(part)
	})
	c.checked[part] = c.env.length(part)
	return err
}

// domain gives env the domain that the configuration asks for. A contributor that replaces
// the built-in one asks for one as well, and may choose another type.
func (c *contribution) domain(builtIn *DomainIdentity) error {
	c.draws = builtIn
	offer := *builtIn
	offer.Type = cmp.Or(c.opts.DomainType, DomainTypes()[0])
	if offer.Type == DomainSamba {
		offer = sambaDomain(offer)
	}
	c.env.Domain = &offer
	if err := c.override(PartDomain); err != nil {
		return err
	}
	switch {
	case c.replaced[PartDomain]:
		c.opts.DomainType = c.env.Domain.Type
		draws := *c.env.Domain
		draws.CA = cmp.Or(draws.CA, builtIn.CA)
		c.draws, c.env.DNSSuffix = &draws, draws.Name
	case c.opts.DomainType == "":
		c.env.Domain = nil
	}
	// Only now, since the contributor decides what there is to check.
	return c.blame(PartDomain, c.opts.checkDomain())
}

// overrideMachines does so for every part with machines. book has the addresses of the
// built-in ones, which all keep theirs unless a new machine takes it.
func (c *contribution) overrideMachines(book *addressBook) error {
	if c.idle() {
		return nil
	}
	c.book, c.later = book, &Environment{Users: c.env.Users}
	none := &Environment{}
	for part := range partKinds {
		c.later.Take(part, c.env, true)
		c.env.Take(part, none, true)
	}
	for _, part := range parts {
		if partKinds[part] == "" {
			continue
		}
		c.env.Take(part, c.later, true)
		c.later.Take(part, none, true)
		if err := c.override(part); err != nil {
			return err
		}
	}
	return nil
}

func (c *contribution) machinesOf(part Part) []Machine {
	var out []Machine
	for _, m := range c.env.Machines() {
		if m.part() == part {
			out = append(out, m)
		}
	}
	return out
}

// idle reports whether nobody contributes, so that there is nothing to check.
func (c *contribution) idle() bool { return c.by == nil }

// blame returns err with the name of whoever has replaced part, if somebody has.
func (c *contribution) blame(part Part, err error) error {
	if err != nil && c.replaced[part] {
		return c.by.Blame(part, err)
	}
	return err
}

// unlucky is an error about a replaced part and what was drawn, which another seed may not
// give.
func (c *contribution) unlucky(part Part, format string, args ...any) error {
	return &SeedError{c.by.Blame(part, fmt.Errorf(format, args...))}
}

// checkReplaced finds what a new part has in common with what was generated after it.
func (c *contribution) checkReplaced() error {
	owners := map[string][]ownedKey{}
	for _, k := range uniqueKeys(c.env) {
		all := append(owners[k.key], k)
		owners[k.key] = all
		if len(all) == 1 {
			continue
		}
		for _, one := range all {
			if c.replaced[one.part] {
				return c.unlucky(one.part, "the %s and the %s both have the %s", all[len(all)-2].owner, k.owner, k.key)
			}
		}
	}
	return nil
}

// needed returns the requirements that something needs, and what does.
func needed[T any](reqs []T, neededBy []string) (some []T, by []string) {
	for i, req := range reqs[:min(len(reqs), len(neededBy))] {
		if neededBy[i] != "" {
			some, by = append(some, req), append(by, neededBy[i])
		}
	}
	return some, by
}

// add lets it append to all of them, and then sees whether the parts it has replaced
// still have what the generators need.
func (c *contribution) add() error {
	if c.idle() {
		return nil
	}
	if err := c.checkReplaced(); err != nil {
		return err
	}
	c.extendOrder()
	if err := c.by.Add(c.env, c.check); err != nil {
		return err
	}
	if c.replaced[PartSystems] {
		hosts, neededBy := needed(c.opts.RequiredHosts, c.opts.HostsNeededBy)
		if i, have, need := missingHost(c.env.Systems, hosts); i >= 0 {
			return c.unlucky(PartSystems, "%s needs %s, and the environment has %d of the %d that the configuration takes",
				neededBy[i], hosts[i].Describe(), have, need)
		}
	}
	if !c.replaced[PartNetworkSystems] {
		return nil
	}
	vendors, neededBy := needed(c.opts.RequiredVendors, c.opts.VendorsNeededBy)
	for i, vendor := range vendors {
		need := 0
		for _, v := range vendors[:i+1] {
			if v == vendor {
				need++
			}
		}
		if have := vendorCount(c.env.NetworkSystems, vendor); have < need {
			return c.unlucky(PartNetworkSystems, "%s needs a device of vendor %q, and the environment has %d of the %d that the configuration takes",
				neededBy[i], vendor, have, need)
		}
	}
	if have := routerCount(c.env.NetworkSystems); have < c.opts.NeededRouters {
		return c.unlucky(PartNetworkSystems, "the flow generators need %d devices that route (l3_routing), and the environment has %d",
			c.opts.NeededRouters, have)
	}
	return nil
}

// markUsed adds the hostnames of all machines to used. Those of a contributor count in
// upper and lower case, since two names cannot differ in that alone.
func (c *contribution) markUsed(used map[string]bool) {
	for _, m := range c.env.Machines() {
		name := m.hostname()
		if name == nil {
			continue
		}
		used[*name] = true
		if !c.idle() {
			used[strings.ToUpper(*name)], used[strings.ToLower(*name)] = true, true
		}
	}
}

// extendOrder puts the machines that are new behind the others.
func (c *contribution) extendOrder() {
	known := map[any]bool{}
	for _, m := range c.order {
		known[m.Identity] = true
	}
	for _, m := range c.env.Machines() {
		if m.hostname() != nil && !known[m.Identity] {
			c.order = append(c.order, m)
		}
	}
}

// name lets the contributor rename the machines that it has not named yet. A stage that
// adds machines later can call it again, and the names of the others stay.
func (c *contribution) name() error {
	if c.idle() {
		return nil
	}
	c.extendOrder()
	first := c.named
	machines := c.order[first:]
	if len(machines) == 0 {
		return nil
	}
	return c.by.Names(c.env, slices.Clone(machines), first, func(names []string) error {
		if len(names) != len(machines) {
			return fmt.Errorf("the number of names is %d, and there are %d machines", len(names), len(machines))
		}
		owners := map[string]string{}
		for i, m := range c.order {
			name := *m.hostname()
			if i >= first {
				name = cmp.Or(names[i-first], name)
				if err := checkHostname(name); err != nil {
					return fmt.Errorf("the name of the %s: %w", m.label(), err)
				}
			}
			if owner, taken := owners[strings.ToLower(name)]; taken {
				return fmt.Errorf("the %s and the %s both get the name %q", owner, m.label(), name)
			}
			owners[strings.ToLower(name)] = m.label()
		}
		for i, m := range machines {
			if names[i] != "" {
				m.rename(names[i], c.env.DNSSuffix)
			}
		}
		c.named = len(c.order)
		return nil
	})
}

// finish ends the build for the contributor, when env has all its machines.
func (c *contribution) finish() error {
	if c.idle() {
		return nil
	}
	if err := c.by.Identities(c.env); err != nil {
		return err
	}
	return c.by.Finish()
}

// check completes and checks the entries of a part that are new.
func (c *contribution) check(part Part) error {
	from := c.checked[part]
	c.checked[part] = c.env.length(part)
	c.open = nil
	if err := c.checkEntries(part, from); err != nil {
		return err
	}
	owners := map[string]string{}
	for _, k := range uniqueKeys(c.env) {
		if owner, taken := owners[k.key]; taken {
			return fmt.Errorf("the %s and the %s both have the %s", owner, k.owner, k.key)
		}
		owners[k.key] = k.owner
	}
	if part == PartHCINodes {
		if _, err := checkClusters(c.env.Machines()); err != nil {
			return err
		}
	}
	if part == PartNetworks {
		if err := checkRanges(c.env.Networks, from); err != nil {
			return err
		}
	}
	if part == PartNetworks && c.book != nil {
		return c.book.include(c.env.Networks[from:])
	}
	return c.address(part, from)
}

func (c *contribution) checkEntries(part Part, from int) error {
	env := c.env
	switch part {
	case PartDomain:
		return c.checkDomain(env.Domain)
	case PartNetworks:
		return eachNew(env.Networks, from, "network", func(n *NetworkIdentity) string { return n.ID }, checkNetwork)
	case PartUsers:
		if err := eachNew(env.Users, from, "user", func(u *UserIdentity) string { return u.Username }, c.checkUser); err != nil {
			return err
		}
	case PartGroups:
		if from == 0 { // the new groups say who is in them
			for _, u := range env.Users {
				u.GroupSIDs = slices.DeleteFunc(u.GroupSIDs, func(sid string) bool {
					return !slices.ContainsFunc(env.Groups, func(g *GroupIdentity) bool {
						return g.SID == sid && slices.Contains(g.MemberSIDs, u.SID)
					})
				})
			}
		}
		if err := eachNew(env.Groups, from, "group", func(g *GroupIdentity) string { return g.Name }, c.checkGroup); err != nil {
			return err
		}
	default:
		return c.checkMachines(part, from)
	}
	env.linkMembers()
	return nil
}

// eachNew runs check on the entries of list from an index on, and puts the entry's name
// in front of the error.
func eachNew[T any](list []*T, from int, kind string, name func(*T) string, check func(*T) error) error {
	for i, entry := range list[from:] {
		if err := check(entry); err != nil {
			return fmt.Errorf("%s %q (entry %d): %w", kind, name(entry), i, err)
		}
	}
	return nil
}

// needsDomain is the error for something that is there only in a domain.
func needsDomain(what string) error {
	return fmt.Errorf("%s, but the environment has no domain. Set environment.domain_name to get one", what)
}

func (c *contribution) checkDomain(d *DomainIdentity) error {
	if d == nil {
		return errors.New("there is no domain")
	}
	kind, err := ParseDomainType(cmp.Or(string(d.Type), string(DomainTypes()[0])))
	if err != nil {
		return err
	}
	d.Type = kind
	switch {
	case !validDomainName(d.Name):
		return fmt.Errorf("the domain name %q is not valid", d.Name)
	case !validDomainName(d.ForestName):
		return fmt.Errorf("the forest name %q is not valid", d.ForestName)
	case d.NetBIOSName == "" || len(d.NetBIOSName) > netBIOSNameLength:
		return fmt.Errorf("the NetBIOS name %q does not have 1 to %d characters", d.NetBIOSName, netBIOSNameLength)
	case !domainSIDPattern.MatchString(d.DomainSID) || !validSID(d.DomainSID):
		return fmt.Errorf("the SID %q is not one of a domain", d.DomainSID)
	case d.FunctionalLevel == "":
		return errors.New("there is no functional level")
	case len(d.Sites) == 0 || slices.Contains(d.Sites, ""):
		return errors.New("a site is missing or has no name")
	case kind == DomainSamba && d.CA != nil:
		return errors.New("there is a certificate authority, which a samba domain does not have")
	case kind == DomainSamba:
		return nil
	case d.CA == nil || d.CA.CommonName == "":
		return errors.New("there is no certificate authority, or it has no name")
	case !d.CA.ValidFrom.Before(d.CA.ValidTo):
		return errors.New("the certificate authority is never valid")
	}
	return nil
}

func checkNetwork(n *NetworkIdentity) error {
	if n.ID == "" || n.Name == "" {
		return errors.New("it has no ID or no name")
	}
	if err := n.Validate(); err != nil {
		return err
	}
	if _, subnet, _ := net.ParseCIDR(n.CIDR); n.Gateway != "" && !subnet.Contains(net.ParseIP(n.Gateway)) {
		return fmt.Errorf("the gateway %q is not an address in %s", n.Gateway, n.CIDR)
	}
	for _, r := range [][2]string{{n.CIDR, "224.0.0.0/4"}, {n.IPv6CIDR, "ff00::/8"}} {
		if prefix, err := netip.ParsePrefix(r[0]); err == nil && prefix.Overlaps(netip.MustParsePrefix(r[1])) {
			return fmt.Errorf("%s has multicast addresses, which no machine can have", r[0])
		}
	}
	for _, server := range n.DNSServers {
		if _, err := netip.ParseAddr(server); err != nil {
			return fmt.Errorf("the DNS server %q is not an IP address", server)
		}
	}
	if n.VLAN < 0 || n.VLAN > maxVLAN {
		return fmt.Errorf("there is no VLAN %d", n.VLAN)
	}
	return nil
}

// validSID reports whether sid is one: an authority, and then parts of 32 bits.
func validSID(sid string) bool {
	if !sidPattern.MatchString(sid) {
		return false
	}
	for _, part := range strings.Split(sid, "-")[3:] {
		if _, err := strconv.ParseUint(part, 10, 32); err != nil {
			return false
		}
	}
	return true
}

func (c *contribution) checkUser(u *UserIdentity) error {
	if err := errors.Join(checkLength("username", u.Username, maxUsernameLength), checkLength(valueDepartment, u.Department, maxDepartmentLength)); err != nil {
		return err
	}
	switch {
	case u.Username == "" || u.DisplayName == "" || u.UPN == "" && c.env.Domain != nil:
		return errors.New("it has no username, no display name or no UPN")
	case c.env.Domain == nil && (u.SID != "" || u.UPN != "" || u.DN != "" || len(u.GroupSIDs) > 0):
		return needsDomain("it has a SID, a UPN, a DN or a group")
	case derivedName(u.Username, c.env.Domain != nil):
		return fmt.Errorf("the username %q is one that Blitz gives to an account of its own", u.Username)
	case c.env.Domain == nil:
		return nil
	case !validSID(u.SID):
		return fmt.Errorf("the SID %q is not valid", u.SID)
	case derivedSID(u.SID, c.env.Domain.DomainSID):
		return fmt.Errorf("the SID %q is one that Blitz gives to an account or group of its own", u.SID)
	case !strings.HasPrefix(u.DN, "CN=") || !strings.Contains(u.DN, ","):
		return fmt.Errorf("the DN %q is not one of a user", u.DN)
	}
	for _, sid := range u.GroupSIDs {
		if !slices.ContainsFunc(c.env.Groups, func(g *GroupIdentity) bool { return g.SID == sid }) {
			return fmt.Errorf("it is in the group %q, which the environment does not have", sid)
		}
	}
	return nil
}

func (c *contribution) checkGroup(g *GroupIdentity) error {
	switch {
	case c.env.Domain == nil:
		return needsDomain("it is a group of a domain")
	case g.Name == "":
		return errors.New("it has no name")
	case !validSID(g.SID):
		return fmt.Errorf("the SID %q is not valid", g.SID)
	case derivedSID(g.SID, c.env.Domain.DomainSID):
		return fmt.Errorf("the SID %q is one that Blitz gives to an account or group of its own", g.SID)
	case slices.ContainsFunc(computerGroups, func(bg builtinGroup) bool { return strings.EqualFold(bg.name, g.Name) }):
		return fmt.Errorf("the name %q is one that Blitz gives to a group of its own", g.Name)
	case !strings.HasPrefix(g.DN, "CN=") || !strings.Contains(g.DN, ","):
		return fmt.Errorf("the DN %q is not one of a group", g.DN)
	case !slices.Contains([]GroupScope{GroupScopeLocal, GroupScopeGlobal, GroupScopeUniversal}, g.Scope):
		return fmt.Errorf("there is no scope %q", g.Scope)
	case !slices.Contains([]GroupType{GroupTypeSecurity, GroupTypeDistribution}, g.Type):
		return fmt.Errorf("there is no type %q", g.Type)
	}
	for _, sid := range g.MemberSIDs {
		if !slices.ContainsFunc(c.env.Users, func(u *UserIdentity) bool { return u.SID == sid }) {
			return fmt.Errorf("its member %q is no user of the environment", sid)
		}
	}
	return nil
}

// linkMembers writes a membership that a user or a group tells into the other as well.
func (e *Environment) linkMembers() {
	groups, users := map[string]*GroupIdentity{}, map[string]*UserIdentity{}
	member := map[[2]string]bool{} // user and group, on both sides
	for _, g := range e.Groups {
		groups[g.SID] = g
	}
	for _, u := range e.Users {
		users[u.SID] = u
		for _, sid := range u.GroupSIDs {
			member[[2]string{u.SID, sid}] = true
		}
	}
	for _, g := range e.Groups {
		in := map[string]bool{}
		for _, sid := range g.MemberSIDs {
			in[sid] = true
			if key := [2]string{sid, g.SID}; !member[key] {
				member[key] = true
				users[sid].GroupSIDs = append(users[sid].GroupSIDs, g.SID)
			}
		}
		for _, u := range e.Users {
			if member[[2]string{u.SID, g.SID}] && !in[u.SID] {
				in[u.SID] = true
				g.MemberSIDs = append(g.MemberSIDs, u.SID)
			}
		}
	}
}

// checkMachines completes and checks the new machines of a part.
func (c *contribution) checkMachines(part Part, from int) error {
	kind, i := partKinds[part], 0
	for _, m := range c.env.Machines() {
		if m.Kind != kind {
			continue
		}
		if i++; i <= from {
			continue
		}
		if err := c.checkMachine(m); err != nil {
			return fmt.Errorf("%s (entry %d): %w", m.label(), i-from-1, err)
		}
	}
	return nil
}

func (c *contribution) checkMachine(m Machine) error {
	if *m.clock() != nil || *m.location() != nil || len(m.Hardware()) > 0 {
		return errors.New("it has a clock, a location or hardware, which Blitz gives to every machine")
	}
	suffix := c.env.DNSSuffix
	if name := m.hostname(); name != nil {
		if err := checkHostname(*name); err != nil {
			return err
		}
		if fqdn := m.fqdn(); *fqdn == "" {
			*fqdn = fqdnFor(*name, suffix)
		} else if *fqdn != fqdnFor(*name, suffix) {
			return fmt.Errorf("the FQDN %q is not %q. Leave it empty to get that", *fqdn, fqdnFor(*name, suffix))
		}
	}
	if s, ok := m.Identity.(*SystemIdentity); ok {
		if err := s.complete(c.env.Domain); err != nil {
			return err
		}
		if len(s.Interfaces) == 0 {
			s.Interfaces = []NetworkInterface{{Name: interfaceName(s.OSInfo.Type)}}
		}
		return c.connect(m)
	}
	port := m.managementInterface()
	if *port == nil {
		*port = &NetworkInterface{}
	}
	if err := c.connect(m); err != nil {
		return err
	}
	if o, ok := m.Identity.(*ObjectStoreIdentity); ok {
		if o.S3Endpoint == "" {
			o.S3Endpoint = "https://" + o.FQDN
		}
	}
	return m.Identity.(interface{ Validate() error }).Validate()
}

// complete fills in what follows from the rest of s, and checks it. domain may be nil.
func (s *SystemIdentity) complete(domain *DomainIdentity) error {
	if domain != nil {
		s.Domain = cmp.Or(s.Domain, domain.Name)
		s.OUPath = cmp.Or(s.OUPath, generateOUPath(s.Role, domain.Name))
	}
	refs := make([]*string, 0, len(s.Services)+len(s.Applications))
	for _, v := range s.Services {
		if v.Name == "" {
			return errors.New("a service has no name")
		}
		refs = append(refs, &v.SystemRef)
	}
	for _, a := range s.Applications {
		if a.Name == "" {
			return errors.New("an application has no name")
		}
		refs = append(refs, &a.SystemRef)
	}
	for _, ref := range refs {
		if *ref = cmp.Or(*ref, s.Hostname); *ref != s.Hostname {
			return fmt.Errorf("a service or application is on %q", *ref)
		}
	}
	if err := s.checkMembership(domain); err != nil {
		return err
	}
	switch {
	case !simulatableOSes[s.OSInfo.Type]:
		return fmt.Errorf("Blitz has no operating system type %q", s.OSInfo.Type)
	case s.OSInfo.Name == "" || s.OSInfo.Version == "":
		return errors.New("its operating system has no name or no version")
	case !slices.Contains([]SystemRole{RoleServer, RoleWorkstation, RoleDC, RoleRouter}, s.Role):
		return fmt.Errorf("Blitz has no role %q", s.Role)
	case !slices.Contains(DeploymentTiers, s.Tier):
		return fmt.Errorf("Blitz has no tier %q", s.Tier)
	case s.HostID == "":
		return errors.New("it has no host ID")
	}
	if _, err := ParseArch(string(s.Arch)); err != nil {
		return fmt.Errorf("Blitz has no architecture %q", s.Arch)
	}
	return nil
}

// checkMembership checks what s has from a domain, which may be nil.
func (s *SystemIdentity) checkMembership(domain *DomainIdentity) error {
	if domain == nil {
		switch {
		case s.Role == RoleDC:
			return needsDomain("it is a domain controller")
		case s.Domain != "" || s.OUPath != "":
			return needsDomain("it has a domain or an organizational unit")
		case s.Cert != nil:
			return needsDomain("it has a certificate")
		}
		return nil
	}
	_, hasSamba := SambaReleaseOf(s.OSInfo)
	switch {
	case s.Domain != domain.Name:
		return fmt.Errorf("it is in the domain %q, and the environment has %q", s.Domain, domain.Name)
	case domain.Type == DomainSamba && s.Role == RoleDC && !hasSamba:
		return fmt.Errorf("it is a domain controller that runs %s %s, which has none for a samba domain", s.OSInfo.Name, s.OSInfo.Version)
	case domain.Type == DomainSamba && s.Cert != nil:
		return errors.New("it has a certificate, but a samba domain has no certificate authority")
	case domain.Type == DomainSamba:
		return nil
	case s.Role == RoleDC && s.OSInfo.Type != OSWindows:
		return fmt.Errorf("it is a domain controller that runs %s", s.OSInfo.Type)
	case s.Cert != nil && s.Cert.Issuer != domain.CA.CommonName:
		return fmt.Errorf("its certificate is from %q, which is not the CA of the domain", s.Cert.Issuer)
	}
	return nil
}

// connect checks the values of m and what its interfaces have of an address and a subnet,
// and gives them a subnet if they lack one. address does the rest, when the whole part is
// known.
func (c *contribution) connect(m Machine) error {
	if err := m.checkValues(); err != nil {
		return err
	}
	system, isHost := m.Identity.(*SystemIdentity)
	for i, port := range m.interfaces() {
		open := openPort{
			NetworkInterface: port, owner: m.label(), inSubnet: port.SubnetID != "", dataPort: i > 0 && !isHost,
			r: seededRNG(c.seed, fmt.Sprintf("%s/%d", m.ID, i)),
		}
		if port.MACAddress != "" {
			mac, err := net.ParseMAC(port.MACAddress)
			if err != nil {
				return fmt.Errorf("%q is not a MAC address", port.MACAddress)
			}
			port.MACAddress = mac.String()
		}
		var addrs []netip.Addr
		if port.IPv4 != "" {
			addr, err := netip.ParseAddr(port.IPv4)
			if err != nil || !addr.Is4() {
				return fmt.Errorf("%q is not an IPv4 address", port.IPv4)
			}
			addrs = append(addrs, addr)
		}
		if port.IPv6 != "" {
			addr, err := netip.ParseAddr(port.IPv6)
			if err != nil || !addr.Is6() || addr.Is4In6() {
				return fmt.Errorf("%q is not an IPv6 address", port.IPv6)
			}
			addrs, port.IPv6 = append(addrs, addr), addr.String()
		}
		switch {
		case port.SubnetID != "":
			if c.book.subnets[port.SubnetID] == nil {
				return fmt.Errorf("it is in the subnet %q, which the environment does not have", port.SubnetID)
			}
		case len(addrs) > 0:
			at := slices.IndexFunc(c.env.Networks, func(n *NetworkIdentity) bool { return c.book.subnets[n.ID].contains(addrs[0]) })
			if at < 0 {
				return fmt.Errorf("its address %s is in no subnet of the environment", addrs[0])
			}
			port.SubnetID, open.inSubnet = c.env.Networks[at].ID, true
		case open.dataPort: // it has no subnet
		case isHost:
			port.SubnetID = pickNetworkForRole(open.r, system.Role, c.book.planned).ID
		default:
			port.SubnetID = managementNetwork(c.book.planned).ID
		}
		if port.SubnetID != "" {
			s := c.book.subnets[port.SubnetID]
			for _, addr := range addrs {
				if !s.admits(addr) {
					return fmt.Errorf("its address %s is not one for a machine in the subnet %q, %s", addr, port.SubnetID,
						strings.TrimSpace(s.network.CIDR+" "+s.network.IPv6CIDR))
				}
			}
			if isHost { // a built-in appliance does not tell it
				port.VLAN = cmp.Or(port.VLAN, s.network.VLAN)
			}
			if port.VLAN != 0 && port.VLAN != s.network.VLAN {
				return fmt.Errorf("it is in the VLAN %d, and the subnet %q has %d", port.VLAN, port.SubnetID, s.network.VLAN)
			}
		}
		c.open = append(c.open, open)
	}
	return nil
}

// address claims the addresses that the machines of a part from an index on have been
// given, and then fills in the ones that they lack. A built-in machine that has one of
// them makes room, if the part replaces another.
func (c *contribution) address(part Part, from int) error {
	if len(c.open) == 0 {
		return nil // no machines
	}
	added := map[any]bool{}
	for _, m := range c.machinesOf(part)[from:] {
		added[m.Identity] = true
	}
	holders := map[string]Machine{}
	for _, m := range slices.Concat(c.env.Machines(), c.later.Machines()) {
		if !added[m.Identity] {
			for _, i := range m.interfaces() {
				for _, address := range i.addresses() {
					holders[address] = m
				}
			}
		}
	}
	given := map[string]string{} // whose it is
	var moving []Machine
	for _, port := range c.open {
		for _, address := range port.addresses() {
			other, taken := given[address]
			if m, held := holders[address]; held {
				if from == 0 && c.replaced[part] && !c.replaced[m.part()] {
					if !slices.Contains(moving, m) {
						moving = append(moving, m)
					}
				} else {
					other, taken = m.label(), true
				}
			}
			if taken && other != port.owner {
				return fmt.Errorf("the %s and the %s both have the address %q", other, port.owner, address)
			}
			given[address] = port.owner
		}
	}
	for _, m := range moving {
		c.book.release(m)
	}
	for _, port := range c.open {
		c.book.reserve(port.NetworkInterface)
	}
	for _, port := range c.open {
		if err := c.book.fill(port); err != nil {
			return fmt.Errorf("the %s: %w", port.owner, err)
		}
	}
	return c.blame(PartNetworks, c.book.assign(moving...))
}

// ownedKey is something that only one entry of an environment can have.
type ownedKey struct {
	key, owner string
	part       Part
}

// uniqueKeys lists what has to be unique, in the order of the environment. The addresses
// are not in it, since address sees to them.
func uniqueKeys(env *Environment) []ownedKey {
	var out []ownedKey
	var part Part
	add := func(owner, what, value string) {
		if value != "" {
			out = append(out, ownedKey{fmt.Sprintf("%s %q", what, value), owner, part})
		}
	}
	part = PartNetworks
	for _, n := range env.Networks {
		owner := fmt.Sprintf("network %q", n.ID)
		add(owner, "ID", n.ID)
		add(owner, "CIDR", n.CIDR)
	}
	part = PartUsers
	for _, u := range env.Users {
		owner := fmt.Sprintf("user %q", u.Username)
		add(owner, "username", strings.ToLower(u.Username))
		add(owner, "UPN", strings.ToLower(u.UPN))
		add(owner, "SID", u.SID)
	}
	part = PartGroups
	for _, g := range env.Groups {
		owner := fmt.Sprintf("group %q", g.Name)
		add(owner, "name", strings.ToLower(g.Name))
		add(owner, "SID", g.SID)
	}
	for _, m := range env.Machines() {
		part = m.part()
		if name := m.hostname(); name != nil {
			add(m.label(), "hostname", strings.ToLower(*name))
		} else {
			add(m.label(), "serial number", m.Identity.(*StorageSystemIdentity).Serial)
		}
	}
	return out
}

var (
	hostnamePattern  = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?$`)
	sidPattern       = regexp.MustCompile(`^S-1(-\d+)+$`)
	domainSIDPattern = regexp.MustCompile(`^S-1-5-21-\d+-\d+-\d+$`)
)

func checkHostname(name string) error {
	if !hostnamePattern.MatchString(name) {
		return fmt.Errorf("%q is not a hostname: that is 1 to 63 letters, digits and hyphens, with no hyphen at either end", name)
	}
	if slices.Contains(timeServerNames, strings.ToLower(name)) {
		return fmt.Errorf("%q is the name of a time server", name)
	}
	return nil
}

func validDomainName(name string) bool {
	for label := range strings.SplitSeq(name, ".") {
		if !hostnamePattern.MatchString(label) {
			return false
		}
	}
	return len(name) <= 253-64 // a hostname goes in front
}
