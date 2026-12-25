package datagen

import (
	"fmt"
	"slices"
	"strings"
)

// DomainType is the software that a domain's controllers run. The zero value
// stands for no domain where one can be missing.
type DomainType string

const (
	// DomainWindows is Active Directory on Windows Server.
	DomainWindows DomainType = "windows"
	// DomainSamba is Active Directory as Samba on Linux provides it.
	DomainSamba DomainType = "samba"
)

// DomainTypes lists every domain type. The first one is what a domain gets when
// nobody names its type.
func DomainTypes() []DomainType { return []DomainType{DomainWindows, DomainSamba} }

// ParseDomainType returns the domain type that s names.
func ParseDomainType(s string) (DomainType, error) {
	d := DomainType(strings.ToLower(strings.TrimSpace(s)))
	if slices.Contains(DomainTypes(), d) {
		return d, nil
	}
	names := make([]string, len(DomainTypes()))
	for i, t := range DomainTypes() {
		names[i] = string(t)
	}
	return "", fmt.Errorf("domain type must be one of: %s; got %q", strings.Join(names, ", "), s)
}

// domainApps are the applications that need a domain, with the domain types that they can
// be in. Microsoft supports Exchange only with controllers that run Windows. We found nothing
// that it has published on SharePoint with Samba, for or against, so that is allowed.
var domainApps = map[string][]DomainType{
	appExchange:   {DomainWindows},
	appSharePoint: {DomainWindows, DomainSamba},
}

// notEverywhere has the Windows products that Microsoft does not support on every OS that
// machines of their kind can have, with the names of those that it does. A new OS stays
// without them until somebody has looked it up. No such rule holds for Linux, where a
// program can also be built from its source.
var notEverywhere = map[string][]string{
	// learn.microsoft.com, "Exchange Server supportability matrix".
	appExchange: {"Microsoft Windows Server 2019", "Microsoft Windows Server 2022", "Microsoft Windows Server 2025"},
	// learn.microsoft.com, "Software requirements for SharePoint Servers for SharePoint
	// Server Subscription Edition".
	appSharePoint: {"Microsoft Windows Server 2019", "Microsoft Windows Server 2022", "Microsoft Windows Server 2025"},
}

// notBeside are the products that Microsoft does not support on one machine:
// learn.microsoft.com, "Exchange Server 2019 and SE system requirements", under "Installing
// other software on Exchange Server".
var notBeside = map[string]string{appExchange: appSharePoint, appSharePoint: appExchange}

// domainType checks that the options which need a domain have one, and returns its type.
func (o *EnvironmentOpts) domainType() (DomainType, error) {
	if o.DomainType == "" {
		if slices.ContainsFunc(o.RequiredHosts, HostRequirement.NeedsController) {
			return "", fmt.Errorf("a domain controller is required, but no domain is requested")
		}
		return "", nil
	}
	kind, err := ParseDomainType(string(o.DomainType))
	if err != nil {
		return "", err
	}
	if kind == DomainSamba && slices.ContainsFunc(o.RequiredHosts, HostRequirement.NeedsWindowsController) {
		return "", fmt.Errorf("a windows domain controller is required, but the domain controllers run Samba on Linux")
	}
	return kind, nil
}

// settle makes a machine that was drawn or added fit the domain of the environment, and its
// applications its OS. The draws are the same for every domain type and OS, so
// what differs comes from RNGs of its own.
func (b *systemBuilder) settle(s *SystemIdentity) *SystemIdentity {
	switch b.kind {
	case "":
		if s.Role == RoleDC {
			s = b.demote(s)
		}
		// The DNS suffix stays, since a DNS record needs no directory.
		s.Domain, s.OUPath, s.Cert = "", "", nil
	case DomainSamba:
		if s.Role == RoleDC {
			b.sambaController(s)
		}
		s.Cert = nil
	}
	s.Applications = slices.DeleteFunc(s.Applications, func(a *ApplicationIdentity) bool {
		if types, limited := domainApps[a.Name]; limited && !slices.Contains(types, b.kind) {
			return true
		}
		systems, limited := notEverywhere[a.Name]
		return limited && !slices.Contains(systems, s.OSInfo.Name)
	})
	// Exchange stays, since it fits fewer domains than SharePoint.
	if s.runs(appExchange) {
		s.uninstall(appSharePoint)
	}
	return s
}

// demote turns a drawn domain controller into a Windows server. It keeps its hardware,
// address, host ID and release.
func (b *systemBuilder) demote(dc *SystemIdentity) *SystemIdentity {
	id := "standalone server/" + dc.Hostname
	r := seededRNG(b.systemSeed, id)
	s := dc.WithHostname(unusedHostname(GenerateHostname(r, StyleWindows, RomanNames), b.used))
	s.Role = RoleServer
	s.OUPath = generateOUPath(RoleServer, b.domain.Name)
	b.reinstall(s, id)
	return s
}

// reinstall gives a Windows Server machine what its new role runs.
func (b *systemBuilder) reinstall(s *SystemIdentity, id string) {
	s.Services = GenerateServicesForSystem(seededRNG(b.servicesSeed, id), s.OSInfo, s.Role, s.Hostname)
	s.Applications = GenerateApplicationsForSystem(seededRNG(b.applicationsSeed, id), s.OSInfo, s.Arch, s.Role, s.Hostname, b.logger)
}

// canPromote reports whether a machine is a server that can become a controller: one with
// Windows, or in a Samba domain, one with a Linux release that has a controller.
func (b *systemBuilder) canPromote(s *SystemIdentity) bool {
	if s.Role != RoleServer {
		return false
	}
	if b.kind == DomainSamba {
		_, ok := SambaReleaseOf(s.OSInfo)
		return ok
	}
	return s.OSInfo.Type == OSWindows
}

// ensureController makes the first server of a drawn fleet without a domain controller
// the controller, if it can be one. It keeps its hardware, address and host ID. What it
// gets comes from RNGs of its own, so every other host stays as it is. A fleet without
// such a server gets another machine.
func (b *systemBuilder) ensureController(systems []*SystemIdentity) ([]*SystemIdentity, error) {
	if slices.ContainsFunc(systems, func(s *SystemIdentity) bool { return s.Role == RoleDC }) {
		return systems, nil
	}
	const id = "domain controller"
	r := seededRNG(b.systemSeed, id)
	server := slices.IndexFunc(systems, b.canPromote)
	if server < 0 {
		apart := *b
		apart.r, apart.rServices, apart.rApplications = r, seededRNG(b.servicesSeed, id), seededRNG(b.applicationsSeed, id)
		dc, err := apart.build(osRoleSpec{OSWindows, RoleDC, GreekNames})
		if err != nil {
			return nil, err
		}
		return append(systems, b.settle(dc)), nil
	}
	s := systems[server].WithHostname(unusedHostname(GenerateHostname(r, StyleDC, GreekNames), b.used))
	s.Role = RoleDC
	s.OUPath = generateOUPath(RoleDC, b.domain.Name)
	if b.kind == DomainSamba {
		b.installSamba(s, id)
	} else {
		b.reinstall(s, id)
	}
	systems[server] = s
	return systems, nil
}
