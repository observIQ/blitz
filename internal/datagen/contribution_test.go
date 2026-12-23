package datagen

import (
	"errors"
	"fmt"
	"math/rand"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// namesByPosition is a contributor that calls each machine by its position.
type namesByPosition struct{ Contributor }

func (namesByPosition) Values(string, []WeightedValue, func([]WeightedValue) error) error { return nil }
func (namesByPosition) Override(Part, *Environment, func() error) error                   { return nil }
func (namesByPosition) Add(*Environment, func(Part) error) error                          { return nil }
func (namesByPosition) Identities(*Environment) error                                     { return nil }
func (namesByPosition) Begin()                                                            {}
func (namesByPosition) Finish() error                                                     { return nil }

func (namesByPosition) Names(_ *Environment, subjects []Machine, first int, rename func([]string) error) error {
	names := make([]string, len(subjects))
	for i := range names {
		names[i] = fmt.Sprintf("ward-%d", first+i)
	}
	return rename(names)
}

// TestLaterMachinesGetNamesToo pins that a stage that adds machines can have those named
// alone: the ones there before keep their names, and nobody can take one of them.
func TestLaterMachinesGetNamesToo(t *testing.T) {
	env, err := GenerateEnvironment(NewSeedConfig(), &EnvironmentOpts{SystemCount: 3, Contributor: namesByPosition{}})
	require.NoError(t, err)
	c := &contribution{by: namesByPosition{}, env: env}
	c.extendOrder()
	c.named = len(c.order)
	var before []string
	for _, m := range c.order {
		before = append(before, *m.hostname())
	}

	more := *env.Systems[0]
	more.Hostname = "added"
	env.Systems = append(env.Systems, &more)
	require.NoError(t, c.name())
	require.Equal(t, fmt.Sprintf("ward-%d", len(before)), more.Hostname)
	for i, name := range before {
		require.Equal(t, name, *c.order[i].hostname())
	}

	c.by = namesTaken{}
	require.NoError(t, c.name(), "nobody asks for the names of no machines")
	again := *env.Systems[0]
	again.Hostname = "added"
	env.Systems = append(env.Systems, &again)
	require.ErrorContains(t, c.name(), `both get the name "ward-0"`)
	require.Equal(t, "added", again.Hostname)
}

type namesTaken struct{ namesByPosition }

func (namesTaken) Names(_ *Environment, _ []Machine, _ int, rename func([]string) error) error {
	return rename([]string{"ward-0"})
}

// partitionNames names every machine by its position, or replaces a part, and writes down
// what it is called for.
type partitionNames struct {
	namesByPosition
	replace func(part Part, env *Environment) bool
	name    func(first int, m Machine) string
	calls   []string
	seen    int // machines, when Identities is called
}

func (p *partitionNames) Override(part Part, env *Environment, check func() error) error {
	if p.replace == nil || !p.replace(part, env) {
		return nil
	}
	return check()
}

func (p *partitionNames) Blame(part Part, err error) error { return fmt.Errorf("%s: %w", part, err) }

func (p *partitionNames) Names(_ *Environment, subjects []Machine, first int, rename func([]string) error) error {
	p.calls = append(p.calls, "names")
	names := make([]string, len(subjects))
	for i, m := range subjects {
		names[i] = fmt.Sprintf("ward-%d", first+i)
		if p.name != nil {
			names[i] = p.name(first+i, m)
		}
	}
	return rename(names)
}

func (p *partitionNames) Identities(env *Environment) error {
	p.calls, p.seen = append(p.calls, "identities"), len(env.Machines())
	return nil
}

func (p *partitionNames) Finish() error {
	p.calls = append(p.calls, "finish")
	return nil
}

func partitioned(t *testing.T, by Contributor, instances int) *Environment {
	t.Helper()
	seeds := NewSeedConfig()
	seeds.Shared = 1
	env, err := GenerateEnvironment(seeds, &EnvironmentOpts{
		DomainType: DomainWindows, SystemCount: 3, Partitions: instanceNames(instances), Contributor: by, Traffic: true,
		RequiredVendors: []ApplianceVendor{VendorF5}, RequiredHosts: []HostRequirement{{OS: OSWindows, Roles: []SystemRole{RoleDC}}},
		HostsNeededBy: []string{"the wel generator"}, VendorsNeededBy: []string{"the f5 generator"},
	})
	require.NoError(t, err)
	require.NoError(t, ValidateAddresses(env))
	require.NoError(t, ValidateHardware(env))
	_, err = NewPartitionMap(env)
	require.NoError(t, err)
	return env
}

// TestMachinesAddedForPartitionsAreNamedToo pins that their names stay the same when
// another instance joins, and that the contributor has its last word after them.
func TestMachinesAddedForPartitionsAreNamedToo(t *testing.T) {
	two, three := &partitionNames{}, &partitionNames{}
	names := map[string]string{} // by address
	first := partitioned(t, two, 2)
	for _, m := range first.Machines() {
		if name := m.hostname(); name != nil {
			require.Regexp(t, `^ward-\d+$`, *name)
			names[m.interfaces()[0].IPv4] = *name
		}
	}
	second := partitioned(t, three, 3)
	require.Greater(t, len(second.Machines()), len(first.Machines()), "this needs an instance that lacks something")
	found := 0
	for _, m := range second.Machines() {
		if want, ok := names[m.interfaces()[0].IPv4]; ok && m.hostname() != nil {
			require.Equal(t, want, *m.hostname())
			found++
		}
	}
	require.Equal(t, len(names), found)
	for _, by := range []*partitionNames{two, three} {
		require.Greater(t, len(by.calls), 3)
		require.Equal(t, []string{"names", "identities", "finish"}, by.calls[len(by.calls)-3:])
	}
	require.Equal(t, len(second.Machines()), three.seen)
}

// TestErrorsOfLaterStagesNameTheContributor covers a bad name for a machine that was
// added for a partition, and networks that the built-in machines do not fit in.
func TestErrorsOfLaterStagesNameTheContributor(t *testing.T) {
	by := &partitionNames{}
	by.name = func(int, Machine) string {
		if len(by.calls) > 1 {
			return "a b"
		}
		return ""
	}
	_, err := GenerateEnvironment(sharedSeed(1), &EnvironmentOpts{SystemCount: 3, Partitions: instanceNames(3), Contributor: by})
	require.ErrorContains(t, err, `"a b" is not a hostname`)

	c := &contribution{by: by, replaced: map[Part]bool{PartNetworks: true}}
	require.EqualError(t, c.blame(PartNetworks, errors.New("full")), "networks: full")
	require.EqualError(t, c.blame(PartSystems, errors.New("full")), "full")
	require.NoError(t, c.blame(PartNetworks, nil))
}

// TestPartitionsAddNothingToAReplacedPart has a contributor decide on the network
// devices, which are too few for every instance.
func TestPartitionsAddNothingToAReplacedPart(t *testing.T) {
	env := partitioned(t, &partitionNames{replace: func(part Part, env *Environment) bool {
		if part != PartNetworkSystems {
			return false
		}
		n := NetworkSystemIdentityFor(rand.New(rand.NewSource(1)), VendorF5) // #nosec G404
		n.Hostname, n.ManagementInterface = "ward-lb", nil
		env.NetworkSystems = []*NetworkSystemIdentity{n}
		return true
	}}, 3)
	require.Len(t, env.NetworkSystems, 1)
	require.Len(t, env.Partitions, 3)
}

// TestAddedMachinesAvoidContributedNames has a contributor call machines like those that
// come next, or without the number that a built-in name ends in.
func TestAddedMachinesAvoidContributedNames(t *testing.T) {
	early := map[string]bool{}
	keep := &partitionNames{}
	keep.name = func(_ int, m Machine) string {
		if len(keep.calls) == 1 {
			early[*m.hostname()] = true
		}
		return ""
	}
	var next []string
	var device string // of the last instance
	for _, m := range partitioned(t, keep, 3).Machines() {
		if name := m.hostname(); name != nil && !early[*name] {
			if m.Kind == KindNetworkSystem {
				device = *name
				continue
			}
			next = append(next, strings.ToUpper(*name))
		}
	}
	require.NotEmpty(t, next)
	require.NotEmpty(t, device)
	by := &partitionNames{}
	by.name = func(at int, m Machine) string {
		switch {
		case m.Kind == KindEdgeGateway && len(by.calls) == 1:
			return "ward" + strings.Repeat("x", at)
		case len(by.calls) == 1 && at < len(next):
			return next[at]
		case len(by.calls) == 2 && at == len(early):
			return device // by one of another instance
		}
		return ""
	}
	env := partitioned(t, by, 3)
	taken := map[string]bool{}
	for _, m := range env.Machines() {
		if name := m.hostname(); name != nil {
			require.False(t, taken[strings.ToLower(*name)], *name)
			taken[strings.ToLower(*name)] = true
		}
	}
	require.Greater(t, len(by.calls), 4, "this needs two instances that lack something")
}

// TestReservedComponentNames pins that componentName knows every component that does not
// have its name from the machine, so that an interface with such a name is refused.
func TestReservedComponentNames(t *testing.T) {
	env, err := GenerateEnvironment(NewSeedConfig(), &EnvironmentOpts{
		SystemCount: 200, StorageSystemCount: 30, NetworkSystemCount: 30, ObjectStoreCount: 10, BackupApplianceCount: 10, HCINodeCount: 6, MainframeCount: 6,
	})
	require.NoError(t, err)
	for _, m := range env.Machines() {
		own := map[string]bool{unnamedPort: true}
		for _, port := range m.interfaces() {
			own[port.Name] = true
		}
		if s, ok := m.Identity.(*StorageSystemIdentity); ok {
			for _, c := range s.Controllers {
				own[c.ID] = true
			}
		}
		for _, h := range m.Hardware() {
			for _, c := range h.Components {
				id := c.ID
				if _, ok := m.Identity.(*ObjectStoreIdentity); ok {
					_, id, _ = strings.Cut(id, "/") // the node's name
				}
				require.NotEqual(t, own[id], componentName.MatchString(id), "%s of %s", c.ID, m.ID)
			}
		}
	}
}

// TestAddedSubnetsAvoidContributedOnes covers both kinds of ranges.
func TestAddedSubnetsAvoidContributedOnes(t *testing.T) {
	full := &NetworkIdentity{ID: "ward", Name: "Ward", CIDR: "10.77.0.0/29", IPv6CIDR: "fd00:77::/64"}
	env := &Environment{Networks: []*NetworkIdentity{
		full, {ID: "a", CIDR: "10.11.0.0/24"}, {ID: "b", CIDR: "10.78.0.0/24", IPv6CIDR: "fd00:10:11:1::/64"},
	}}
	book, err := newAddressBook(env)
	require.NoError(t, err)
	added, err := book.add(book.subnets["ward"])
	require.NoError(t, err)
	require.Equal(t, []string{"10.11.2.0/24", "fd00:10:11:2::/64"}, []string{added.network.CIDR, added.network.IPv6CIDR})
}
