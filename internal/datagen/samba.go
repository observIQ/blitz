package datagen

import (
	"fmt"
	"math/bits"
	"math/rand"
	"slices"
	"strings"
	"time"
)

const (
	// sambaFunctionalLevel is that of a domain that Samba sets up. Since Samba 4.19, a
	// controller can have a higher one, but only on request.
	sambaFunctionalLevel = "2008 R2"
	// sambaCertificateDays is how long the certificate is valid that a controller makes
	// for itself at its first start.
	sambaCertificateDays = 700
)

// SambaRelease is the Samba that a Linux release has, as a domain controller of that
// release shows it.
type SambaRelease struct {
	OSName, OSVersion string // of OSInfo
	// RecordedOn is the release whose controller showed the values. It is another one when
	// that has the same packages.
	RecordedOn string
	Version    string // the number in what "samba --version" says
	Path       string // of the samba program
	Unit       string // the systemd unit of the controller

	Certificate SambaCertificate
}

// SambaCertificate is how a version of Samba makes the certificate of a controller.
type SambaCertificate struct {
	// OldName is set when it names the host in capitals, and has no alternative name.
	OldName bool
	// BigEndian is set when the serial number is the time in seconds with its highest byte
	// first. Otherwise, the lowest one is.
	BigEndian bool
}

var (
	debianSamba = SambaRelease{
		Path: "/usr/sbin/samba", Unit: "samba-ad-dc",
	}
	redHatSamba = SambaRelease{
		Path: "/usr/sbin/samba", Unit: "samba",
	}
)

// on returns what a controller has on a release where that version of Samba was recorded.
func (rel SambaRelease) on(osName, osVersion, version string, c SambaCertificate) SambaRelease {
	rel.OSName, rel.OSVersion, rel.RecordedOn = osName, osVersion, osName+" "+osVersion
	rel.Version, rel.Certificate = version, c
	return rel
}

// sharedWith returns the same for another release with the same packages.
func (rel SambaRelease) sharedWith(osName, osVersion string) SambaRelease {
	rel.OSName, rel.OSVersion = osName, osVersion
	return rel
}

// sambaReleases are the Linux releases that a Samba domain controller runs on, each with
// what a controller on it showed. The packages of Red Hat leave the role out, so there, the
// source package of Rocky Linux was built with it. A recording holds for its own minor
// release, since the next one can have another version of Samba.
var sambaReleases = func() []SambaRelease {
	const rhel, rocky, alma = "Red Hat Enterprise Linux", "Rocky Linux", "AlmaLinux"
	oldest, newest := SambaCertificate{OldName: true}, SambaCertificate{BigEndian: true}

	// Ubuntu 26.04 came out with the version that 26.04.1 has:
	// https://launchpad.net/ubuntu/resolute/+source/samba
	resolute := debianSamba.on("Ubuntu", "26.04.1", "4.23.6", SambaCertificate{})
	el94 := redHatSamba.on(rocky, "9.4", "4.19.4", oldest)
	el99 := redHatSamba.on(rocky, "9.9", "4.24.5", newest)
	el103 := redHatSamba.on(rocky, "10.3", "4.24.5", newest)
	fedora := redHatSamba.on("Fedora Linux", "45", "4.25.3", newest)
	fedora.Path = "/usr/bin/samba"

	return []SambaRelease{
		debianSamba.on("Debian GNU/Linux", "11", "4.13.13", oldest),
		debianSamba.on("Debian GNU/Linux", "12", "4.17.12", oldest),
		debianSamba.on("Debian GNU/Linux", "13", "4.22.11", oldest),
		debianSamba.on("Ubuntu", "22.04.5", "4.15.13", oldest),
		resolute.sharedWith("Ubuntu", "26.04"),
		resolute,
		el94.sharedWith(rhel, "9.4"), // no machine runs the 9.4 of the others
		el99.sharedWith(rhel, "9.9"), el99, el99.sharedWith(alma, "9.9"),
		el103.sharedWith(rhel, "10.3"), el103, el103.sharedWith(alma, "10.3"),
		fedora,
	}
}()

// SambaReleases returns the Linux releases that a Samba domain controller runs on.
func SambaReleases() []SambaRelease { return slices.Clone(sambaReleases) }

// SambaReleaseOf returns the Samba of a machine's release, or false when that has no
// domain controller.
func SambaReleaseOf(o OSInfo) (SambaRelease, bool) {
	i := slices.IndexFunc(sambaReleases, func(rel SambaRelease) bool {
		return o.Type == OSLinux && o.Name == rel.OSName && o.Version == rel.OSVersion
	})
	if i < 0 {
		return SambaRelease{}, false
	}
	return sambaReleases[i], true
}

// sambaDomain returns the domain as Samba controllers provide it. It has no certificate
// authority.
func sambaDomain(d DomainIdentity) DomainIdentity {
	d.FunctionalLevel, d.CA = sambaFunctionalLevel, nil
	return d
}

// sambaController turns a drawn Windows domain controller into a Linux one. It keeps its
// name, hardware and address.
func (b *systemBuilder) sambaController(s *SystemIdentity) {
	id := "samba controller/" + s.Hostname
	r := seededRNG(b.systemSeed, id)
	lag := otherLag
	if s.Tier == TierProd {
		lag = productionLag
	}
	s.OSInfo = b.releases.draw(r, osQuery{os: OSLinux, role: RoleDC, arch: s.Arch, listed: b.listed}, lag)
	s.HostID = GenerateHostID(r, OSLinux)
	for i := range s.Interfaces {
		s.Interfaces[i].Name = interfaceName(OSLinux)
	}
	b.installSamba(s, id)
}

// installSamba gives a controller its software in place of what it had.
func (b *systemBuilder) installSamba(s *SystemIdentity, id string) {
	rel, _ := SambaReleaseOf(s.OSInfo)
	s.Services = nil
	controller := serviceTemplate{rel.Unit, "Samba AD Daemon", rel.Path, StartAutomatic, "root"}
	for _, t := range append([]serviceTemplate{controller}, programServices(s.OSInfo, ProgramTime, ProgramSSH)...) {
		s.Services = append(s.Services, t.install(s.Hostname))
	}
	s.Applications = []*ApplicationIdentity{sambaApp(rel).install(seededRNG(b.applicationsSeed, id), s.OSInfo, s.Arch, s.Hostname)}
}

func sambaApp(rel SambaRelease) appTemplate {
	return appTemplate{AppSamba, rel.Version, "Samba Team", rel.Path}
}

// sambaControllerSPNs are the service principal names that Samba gives a controller
// besides those of any computer.
func sambaControllerSPNs(name, fqdn, guid string, domain *DomainIdentity) []string {
	return []string{
		"HOST/" + fqdn + "/" + fqdn,
		"HOST/" + fqdn + "/" + domain.NetBIOSName,
		"HOST/" + fqdn + "/" + domain.Name,
		"ldap/" + name,
		"ldap/" + fqdn,
		"ldap/" + fqdn + "/" + domain.NetBIOSName,
		"ldap/" + fqdn + "/" + domain.Name,
		"ldap/" + fqdn + "/DomainDnsZones." + domain.Name,
		"ldap/" + fqdn + "/ForestDnsZones." + domain.ForestName,
		"ldap/" + guid + "._msdcs." + domain.ForestName,
		"GC/" + fqdn + "/" + domain.ForestName,
		"RestrictedKrbHost/" + name,
		"RestrictedKrbHost/" + fqdn,
		replicationSPN(guid, domain),
	}
}

// sambaCertificate returns the certificate that a controller makes for itself. Nobody
// looks after it, and no other machine trusts it.
func sambaCertificate(r *rand.Rand, s *SystemIdentity, from time.Time) *ServerCertificate {
	rel, _ := SambaReleaseOf(s.OSInfo)
	host, domain, _ := strings.Cut(s.FQDN, ".")
	name, alternatives := strings.ToLower(host)+"."+domain, []string(nil)
	if rel.Certificate.OldName {
		name = strings.ToUpper(host) + "." + domain
	} else {
		alternatives = []string{name}
	}
	serial := uint32(from.Unix()) // #nosec G115 -- as in Samba
	if !rel.Certificate.BigEndian {
		serial = bits.ReverseBytes32(serial)
	}
	return &ServerCertificate{
		MachineID: systemID(s.Hostname), Service: rel.Unit,
		Cert: CertInfo{
			SubjectCN:    name,
			Issuer:       name,
			SerialNumber: fmt.Sprintf("%08x", serial),
			Thumbprint:   randomHex(r, 20),
			ValidFrom:    from,
			ValidTo:      from.Add(days(sambaCertificateDays)),
			SANs:         alternatives,
		},
	}
}
