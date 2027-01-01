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
	Version           string // what "samba --version" says
	Unit              string // the systemd unit of the controller
	TimeUnit          string // the systemd unit of chrony
	TimeAccount       string // which chrony runs as
}

// sambaReleases are the Linux releases that a Samba domain controller runs on. Each row
// is recorded from a controller on that release. Those of Red Hat come from Rocky Linux,
// where the source package was built with the role that the stock packages leave out.
var sambaReleases = []SambaRelease{
	{"Debian GNU/Linux", "12", "4.17.12", "samba-ad-dc", "chrony", "_chrony"},
	{"Debian GNU/Linux", "11", "4.13.13", "samba-ad-dc", "chrony", "_chrony"},
	{"Ubuntu", "22.04.5", "4.15.13", "samba-ad-dc", "chrony", "_chrony"},
	{"Red Hat Enterprise Linux", "9.3", "4.18.6", "samba", "chronyd", "chrony"},
	{"Red Hat Enterprise Linux", "9.4", "4.19.4", "samba", "chronyd", "chrony"},
	{"Fedora Linux", "39", "4.19.9", "samba", "chronyd", "chrony"},
}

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
	s.OSInfo = b.sambaOS(r, s.Tier)
	s.HostID = GenerateHostID(r, OSLinux)
	for i := range s.Interfaces {
		s.Interfaces[i].Name = interfaceName(OSLinux)
	}
	b.installSamba(s, id)
}

// sambaOS draws a release that has a controller. Those in production run the release of
// the other Linux hosts there, or when that has none, one that they have in common.
func (b *systemBuilder) sambaOS(r *rand.Rand, tier DeploymentTier) OSInfo {
	if tier == TierProd {
		prod := b.prodBaseline[OSLinux]
		if _, ok := SambaReleaseOf(prod); ok {
			return prod
		}
		r = seededRNG(b.systemSeed, "samba release")
	}
	var choices []OSInfo
	for _, l := range linuxReleases {
		o := buildLinuxOSInfo(l)
		if _, ok := SambaReleaseOf(o); ok {
			choices = append(choices, o)
		}
	}
	return oneOf(r, choices)
}

// installSamba gives a controller its software in place of what it had.
func (b *systemBuilder) installSamba(s *SystemIdentity, id string) {
	rel, _ := SambaReleaseOf(s.OSInfo)
	s.Services = nil
	for _, t := range []serviceTemplate{
		{rel.Unit, "Samba AD Daemon", "/usr/sbin/samba", StartAutomatic, "root"},
		{rel.TimeUnit, "chrony, an NTP client/server", "/usr/sbin/chronyd", StartAutomatic, rel.TimeAccount},
		{"sshd", "OpenSSH server daemon", "/usr/sbin/sshd", StartAutomatic, "root"},
	} {
		s.Services = append(s.Services, t.install(s.Hostname))
	}
	s.Applications = []*ApplicationIdentity{sambaApp(rel).install(seededRNG(b.applicationsSeed, id), s.Hostname)}
}

func sambaApp(rel SambaRelease) appTemplate {
	return appTemplate{AppSamba, rel.Version, "Samba Team", "/usr/sbin/samba"}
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
	name := strings.ToUpper(host) + "." + domain
	return &ServerCertificate{
		MachineID: systemID(s.Hostname), Service: rel.Unit,
		Cert: CertInfo{
			SubjectCN: name,
			Issuer:    name,
			// The time in seconds, lowest byte first.
			SerialNumber: fmt.Sprintf("%08x", bits.ReverseBytes32(uint32(from.Unix()))), // #nosec G115 -- as in Samba
			Thumbprint:   randomHex(r, 20),
			ValidFrom:    from,
			ValidTo:      from.Add(days(sambaCertificateDays)),
		},
	}
}
