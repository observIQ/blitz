package datagen

import (
	"fmt"
	"slices"
	"strings"
)

// partKinds has the kind of machine in each part that lists machines.
var partKinds = map[Part]MachineKind{
	PartSystems: KindSystem, PartStorageSystems: KindStorageSystem, PartNetworkSystems: KindNetworkSystem,
	PartObjectStores: KindObjectStore, PartBackupAppliances: KindBackupAppliance, PartHCINodes: KindHCINode,
	PartMainframes: KindMainframe, PartEdgeGateways: KindEdgeGateway,
}

func (m Machine) part() Part {
	for part, kind := range partKinds {
		if kind == m.Kind {
			return part
		}
	}
	return "" // Safety net for a new kind of machine without a part.
}

// length is how many entries a part has. The domain is one.
func (e *Environment) length(part Part) int {
	switch part {
	case PartNetworks:
		return len(e.Networks)
	case PartUsers:
		return len(e.Users)
	case PartGroups:
		return len(e.Groups)
	case PartSystems:
		return len(e.Systems)
	case PartStorageSystems:
		return len(e.StorageSystems)
	case PartNetworkSystems:
		return len(e.NetworkSystems)
	case PartObjectStores:
		return len(e.ObjectStores)
	case PartBackupAppliances:
		return len(e.BackupAppliances)
	case PartHCINodes:
		return len(e.HCINodes)
	case PartMainframes:
		return len(e.Mainframes)
	case PartEdgeGateways:
		return len(e.EdgeGateways)
	}
	return 1
}

// names returns where the machine holds its hostname and FQDN, or nil for a storage
// array, which has neither. A new kind of machine needs a case here and in
// managementInterface.
func (m Machine) names() (hostname, fqdn *string) {
	switch id := m.Identity.(type) {
	case *SystemIdentity:
		return &id.Hostname, &id.FQDN
	case *NetworkSystemIdentity:
		return &id.Hostname, &id.FQDN
	case *ObjectStoreIdentity:
		return &id.Hostname, &id.FQDN
	case *BackupApplianceIdentity:
		return &id.Hostname, &id.FQDN
	case *HCINodeIdentity:
		return &id.Hostname, &id.FQDN
	case *MainframeIdentity:
		return &id.Hostname, &id.FQDN
	case *EdgeGatewayIdentity:
		return &id.Hostname, &id.FQDN
	}
	return nil, nil
}

func (m Machine) hostname() *string {
	hostname, _ := m.names()
	return hostname
}

func (m Machine) fqdn() *string {
	_, fqdn := m.names()
	return fqdn
}

// managementInterface returns where an appliance holds its management interface.
func (m Machine) managementInterface() **NetworkInterface {
	switch id := m.Identity.(type) {
	case *StorageSystemIdentity:
		return &id.ManagementInterface
	case *NetworkSystemIdentity:
		return &id.ManagementInterface
	case *ObjectStoreIdentity:
		return &id.ManagementInterface
	case *BackupApplianceIdentity:
		return &id.ManagementInterface
	case *HCINodeIdentity:
		return &id.ManagementInterface
	case *MainframeIdentity:
		return &id.ManagementInterface
	case *EdgeGatewayIdentity:
		return &id.ManagementInterface
	}
	return new(*NetworkInterface) // a system has interfaces instead
}

// label names the machine in an error, such as `network_system "cisco-sw-01"`.
func (m Machine) label() string {
	if name := m.hostname(); name != nil {
		return fmt.Sprintf("%s %q", m.Kind, *name)
	}
	_, serial, _ := strings.Cut(m.ID, "/")
	return fmt.Sprintf("%s %q", m.Kind, serial)
}

// rename gives the machine another hostname, and changes everything that follows from
// it.
func (m Machine) rename(name, domain string) {
	if s, ok := m.Identity.(*SystemIdentity); ok {
		*s = *s.WithHostname(name)
		for _, v := range s.Services {
			v.SystemRef = name
		}
		for _, a := range s.Applications {
			a.SystemRef = name
		}
		return
	}
	hostname, fqdn := m.names()
	before := *fqdn
	*hostname, *fqdn = name, fqdnFor(name, domain)
	if o, ok := m.Identity.(*ObjectStoreIdentity); ok {
		o.S3Endpoint = strings.Replace(o.S3Endpoint, before, *fqdn, 1)
	}
}

// Take moves a part of from into e: in place of what is there, or behind it. References
// to a user become references to the user of e with that name.
func (e *Environment) Take(part Part, from *Environment, replace bool) {
	switch part {
	case PartDomain:
		e.Domain = from.Domain
	case PartNetworks:
		take(&e.Networks, from.Networks, replace)
	case PartUsers:
		take(&e.Users, from.Users, replace)
	case PartGroups:
		take(&e.Groups, from.Groups, replace)
	case PartSystems:
		take(&e.Systems, from.Systems, replace)
	case PartStorageSystems:
		for _, s := range from.StorageSystems {
			s.AdminUserRef = e.sameUser(s.AdminUserRef)
		}
		take(&e.StorageSystems, from.StorageSystems, replace)
	case PartNetworkSystems:
		for _, n := range from.NetworkSystems {
			n.AdminUserRef = e.sameUser(n.AdminUserRef)
		}
		take(&e.NetworkSystems, from.NetworkSystems, replace)
	case PartObjectStores:
		take(&e.ObjectStores, from.ObjectStores, replace)
	case PartBackupAppliances:
		take(&e.BackupAppliances, from.BackupAppliances, replace)
	case PartHCINodes:
		take(&e.HCINodes, from.HCINodes, replace)
	case PartMainframes:
		take(&e.Mainframes, from.Mainframes, replace)
	case PartEdgeGateways:
		take(&e.EdgeGateways, from.EdgeGateways, replace)
	}
}

// Describe returns an environment with only copies of some machines, without clocks and
// locations, and what they refer to. It can be encoded before e is complete.
func (e *Environment) Describe(machines []Machine) *Environment {
	out := &Environment{DNSSuffix: e.DNSSuffix, Domain: e.Domain, Networks: e.Networks, Users: e.Users, Groups: e.Groups}
	for _, m := range machines {
		switch id := m.Identity.(type) {
		case *SystemIdentity:
			out.Systems = append(out.Systems, undecided(id, KindSystem))
		case *StorageSystemIdentity:
			out.StorageSystems = append(out.StorageSystems, undecided(id, KindStorageSystem))
		case *NetworkSystemIdentity:
			out.NetworkSystems = append(out.NetworkSystems, undecided(id, KindNetworkSystem))
		case *ObjectStoreIdentity:
			store := undecided(id, KindObjectStore)
			store.Nodes = slices.Clone(id.Nodes)
			for i := range store.Nodes {
				store.Nodes[i].Location = nil
			}
			out.ObjectStores = append(out.ObjectStores, store)
		case *BackupApplianceIdentity:
			out.BackupAppliances = append(out.BackupAppliances, undecided(id, KindBackupAppliance))
		case *HCINodeIdentity:
			out.HCINodes = append(out.HCINodes, undecided(id, KindHCINode))
		case *MainframeIdentity:
			out.Mainframes = append(out.Mainframes, undecided(id, KindMainframe))
		case *EdgeGatewayIdentity:
			out.EdgeGateways = append(out.EdgeGateways, undecided(id, KindEdgeGateway))
		}
	}
	return out
}

// undecided copies a machine without its clock and location.
func undecided[T any](identity *T, kind MachineKind) *T {
	out := *identity
	m := Machine{Kind: kind, Identity: &out}
	*m.clock(), *m.location() = nil, nil
	return &out
}

func take[T any](to *[]*T, from []*T, replace bool) {
	if replace {
		*to = nil
	}
	*to = append(*to, from...)
}

func (e *Environment) sameUser(u *UserIdentity) *UserIdentity {
	if u != nil {
		for _, own := range e.Users {
			if own.Username == u.Username {
				return own
			}
		}
	}
	return nil
}
