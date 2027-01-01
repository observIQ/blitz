package datagen

import (
	"fmt"
	"math/rand"
	"strconv"
	"strings"
	"time"
)

// OSType represents an operating system type.
type OSType string

const (
	OSLinux   OSType = "linux"
	OSWindows OSType = "windows"
	OSMacOS   OSType = "macos"

	// ESXi is a real OS: closed, but it installs on hardware you choose, so it
	// belongs here rather than in ApplianceOS.
	OSESXi OSType = "esxi"

	// Hypervisor-host Linux flavors. Each renders os.type=linux (its distro is
	// carried in os.name/os.version) but is a distinct simulate-as selector.
	OSXenDom0      OSType = "xen-dom0"      // Xen dom0 (XCP-ng / Citrix Hypervisor)
	OSNutanixAHV   OSType = "nutanix-ahv"   // Nutanix AHV host
	OSOpenStackKVM OSType = "openstack-kvm" // OpenStack/KVM compute host

	// Unix families.
	OSAIX     OSType = "aix"
	OSSolaris OSType = "solaris"
	OSFreeBSD OSType = "freebsd"
	OSOpenBSD OSType = "openbsd"
)

// hypervisorHostLinux is the set of OSType values that are Linux under the hood
// (os.type=linux) but present a distinct hypervisor-host identity.
var hypervisorHostLinux = map[OSType]bool{
	OSXenDom0:      true,
	OSNutanixAHV:   true,
	OSOpenStackKVM: true,
}

// Arch represents a CPU architecture.
type Arch string

// Arch values are the OpenTelemetry semconv host.arch value set. Random system
// generation uses amd64 and arm64 (ppc64 for AIX); the rest are selectable via
// explicit configuration (e.g. an s390x mainframe or ppc64 host).
const (
	ArchAMD64 Arch = "amd64"
	ArchARM32 Arch = "arm32"
	ArchARM64 Arch = "arm64"
	ArchIA64  Arch = "ia64"
	ArchPPC32 Arch = "ppc32"
	ArchPPC64 Arch = "ppc64"
	ArchS390X Arch = "s390x"
	ArchX86   Arch = "x86"
)

// fixedArch is the one architecture an OS ships on: AIX runs only on POWER,
// and Solaris (as blitz models it), ESXi, Nutanix AHV and XCP-ng on x86-64.
var fixedArch = map[OSType]Arch{
	OSAIX:        ArchPPC64,
	OSSolaris:    ArchAMD64,
	OSESXi:       ArchAMD64,
	OSNutanixAHV: ArchAMD64,
	OSXenDom0:    ArchAMD64,
}

// pickArch draws a host's architecture: the OS's only one, or amd64 with a
// 10% share of arm64.
func pickArch(r *rand.Rand, os OSType) Arch {
	if a, ok := fixedArch[os]; ok {
		return a
	}
	if r.Float64() < 0.1 { // #nosec G404
		return ArchARM64
	}
	return ArchAMD64
}

// ParseArch maps a user-supplied CPU architecture string to an Arch, accepting
// the OpenTelemetry semconv host.arch value set. Unknown values return an error.
func ParseArch(s string) (Arch, error) {
	switch a := Arch(strings.ToLower(strings.TrimSpace(s))); a {
	case ArchAMD64, ArchARM32, ArchARM64, ArchIA64, ArchPPC32, ArchPPC64, ArchS390X, ArchX86:
		return a, nil
	default:
		return "", fmt.Errorf("datagen: unsupported architecture %q", s)
	}
}

// SystemRole represents a machine's role in the environment.
type SystemRole string

const (
	RoleServer      SystemRole = "server"
	RoleWorkstation SystemRole = "workstation"
	RoleDC          SystemRole = "dc"
	RoleRouter      SystemRole = "router"
)

// SystemIdentity represents a machine in the simulated environment.
type SystemIdentity struct {
	Hostname string
	FQDN     string // hostname + DNS suffix
	OSInfo   OSInfo // os.type / os.name / os.version / os.build_id / os.description
	HostID   string // host.id (OS-appropriate machine identifier)
	Arch     Arch
	Role     SystemRole
	Tier     DeploymentTier // deployment.environment.name
	Domain   string         // back-reference to DomainIdentity.Name, empty in no domain
	OUPath   string         // "OU=Servers,DC=contoso,DC=com"

	// Hardware
	CPUCores int
	MemoryMB int
	DiskGB   int

	// Network interfaces (populated by environment generation)
	Interfaces []NetworkInterface

	// TLS cert issued by the domain CA, nil without one, as in a Samba domain
	Cert *CertInfo

	// Image is the host's OS/VM image provenance (host.image.*). It is a
	// framework hook for a future CloudIdentity source and is nil today; core
	// system generation never populates it. A nil Image means the resource
	// projection emits no host.image.* attributes.
	Image *HostImage

	// Sub-identities (populated by environment generation)
	Services     []*ServiceIdentity
	Applications []*ApplicationIdentity

	// BuiltForApps marks a host the environment added to run an application a
	// generator requires (see Environment.SystemFor).
	BuiltForApps bool

	// Clock is how the machine keeps time (populated by environment generation).
	Clock *MachineClock
	// Location is where the machine is (populated by environment generation).
	Location *PhysicalLocation
	// Hardware is what the machine is built from (populated by environment
	// generation).
	Hardware *Hardware
}

// WithHostname returns the identity with its hostname replaced, for an explicit
// hostname setting that wins over the resolved identity. Only the host name
// changes, plus what derives from it: FQDN and the TLS cert's subject and SANs.
// OS, arch, tier and the rest stay. The receiver is never mutated, since
// environment identities are shared across generators: a non-empty hostname
// yields a copy. An empty hostname returns the receiver as-is, and a nil
// receiver with a hostname yields a minimal identity carrying only that name.
func (s *SystemIdentity) WithHostname(hostname string) *SystemIdentity {
	if hostname == "" {
		return s
	}
	if s == nil {
		return &SystemIdentity{Hostname: hostname}
	}
	c := *s
	c.Hostname = hostname
	suffix := c.Domain
	if after, ok := strings.CutPrefix(s.FQDN, s.Hostname+"."); ok && suffix == "" {
		suffix = after // in a workgroup, where the FQDN can also be the bare name
	}
	c.FQDN = hostname
	if suffix != "" {
		c.FQDN = fqdnFor(hostname, suffix)
	}
	if s.Cert != nil {
		cert := *s.Cert
		cert.SubjectCN = c.FQDN
		cert.SANs = make([]string, len(s.Cert.SANs))
		for i, san := range s.Cert.SANs {
			switch san {
			case s.FQDN:
				san = c.FQDN
			case s.Hostname:
				san = hostname
			}
			cert.SANs[i] = san
		}
		c.Cert = &cert
	}
	return &c
}

// fqdnFor joins hostname and DNS domain. The host part keeps its case, as
// Windows does in its DNS name (Microsoft's event samples show
// WIN-GG82ULGC9GO.contoso.local and DC01.contoso.local).
func fqdnFor(hostname, domain string) string {
	return hostname + "." + domain
}

// HostImage is the OpenTelemetry host.image.* projection source: the VM image
// or OS install a host was instantiated from. It is not populated by core
// system generation — a future CloudIdentity source will set it on cloud hosts.
type HostImage struct {
	ID      string // host.image.id
	Name    string // host.image.name
	Version string // host.image.version
}

// NetworkInterface represents a NIC bound to a network subnet.
type NetworkInterface struct {
	Name       string // "eth0", "Ethernet0"
	IPv4       string
	IPv6       string
	MACAddress string
	SubnetID   string // references NetworkIdentity.ID
	VLAN       int
}

// CertInfo represents a TLS certificate. The domain CA issued it, or in a Samba domain,
// which has none, the domain controller that it is for.
type CertInfo struct {
	SubjectCN    string // = FQDN, with the host in capitals when Samba made it
	Issuer       string // = DomainIdentity.CA.CommonName, or SubjectCN when Samba made it
	SerialNumber string // hex serial
	Thumbprint   string // SHA1 hex (40 chars)
	ValidFrom    time.Time
	ValidTo      time.Time
	SANs         []string // FQDN and sometimes hostname, never an address, none when Samba made it
}

// GenerateSystemIdentity creates a system with the given OS, role, and domain context.
//
// domain must be non-nil and have a populated CA — those fields are used
// unconditionally to construct the system's FQDN, OU path, and TLS cert.
// Passing a nil domain or a domain with a nil CA returns an error rather than
// panicking, so an embedding host handles bad input without crashing.
// The cert's validity window is centered on the current time.
func GenerateSystemIdentity(r *rand.Rand, os OSType, role SystemRole, domain *DomainIdentity, names *Pool[string]) (*SystemIdentity, error) {
	return generateSystemIdentity(r, os, role, domain, names, nil, time.Now())
}

// generateSystemIdentity is GenerateSystemIdentity with a fleet's used
// hostnames: a drawn hostname already in used gets the next free number
// instead, and the result is added to used. A nil used skips the check.
// now anchors the TLS cert's validity window.
func generateSystemIdentity(r *rand.Rand, os OSType, role SystemRole, domain *DomainIdentity, names *Pool[string], used map[string]bool, now time.Time) (*SystemIdentity, error) {
	if domain == nil {
		return nil, fmt.Errorf("datagen: GenerateSystemIdentity: domain must not be nil")
	}
	if domain.CA == nil {
		return nil, fmt.Errorf("datagen: GenerateSystemIdentity: domain.CA must not be nil")
	}

	// Pick hostname style based on OS
	var style HostnameStyle
	switch {
	case role == RoleDC:
		style = StyleDC
	case os == OSWindows:
		style = StyleWindows
	default:
		style = StyleLinux
	}

	hostname := GenerateHostname(r, style, names)
	if used != nil {
		hostname = unusedHostname(hostname, used)
	}
	fqdn := fqdnFor(hostname, domain.Name)

	// Coherent OS release + machine id, from authentic release data.
	osInfo := GenerateOSInfo(r, os, role)
	hostID := GenerateHostID(r, os)

	arch := pickArch(r, os)

	// Generate resource specs based on role
	cpu, mem, disk := generateResourceSpecs(r, role)

	// Generate OU path
	ouPath := generateOUPath(role, domain.Name)

	// Generate TLS cert
	cert := generateCertInfo(r, fqdn, hostname, domain.CA, now)

	return &SystemIdentity{
		Hostname: hostname,
		FQDN:     fqdn,
		OSInfo:   osInfo,
		HostID:   hostID,
		Arch:     arch,
		Role:     role,
		Domain:   domain.Name,
		OUPath:   ouPath,
		CPUCores: cpu,
		MemoryMB: mem,
		DiskGB:   disk,
		Cert:     cert,
	}, nil
}

// generateResourceSpecs returns CPU, memory, disk based on role.
func generateResourceSpecs(r *rand.Rand, role SystemRole) (cpu, mem, disk int) {
	switch role {
	case RoleWorkstation:
		cpu = randRange(r, 4, 16)
		mem = randRange(r, 8192, 32768)
		disk = randRange(r, 256, 1024)
	case RoleServer:
		cpu = randRange(r, 4, 64)
		mem = randRange(r, 16384, 131072)
		disk = randRange(r, 500, 4096)
	case RoleDC:
		cpu = randRange(r, 4, 16)
		mem = randRange(r, 16384, 65536)
		disk = randRange(r, 500, 2048)
	case RoleRouter:
		cpu = randRange(r, 2, 4)
		mem = randRange(r, 2048, 8192)
		disk = randRange(r, 64, 256)
	default:
		cpu = randRange(r, 4, 16)
		mem = randRange(r, 8192, 32768)
		disk = randRange(r, 256, 1024)
	}
	return
}

// randRange returns a random int in [min, max] inclusive.
func randRange(r *rand.Rand, min, max int) int {
	return min + r.Intn(max-min+1) // #nosec G404
}

// generateOUPath creates an AD OU path based on role.
func generateOUPath(role SystemRole, domainName string) string {
	parts := strings.Split(domainName, ".")
	dcParts := make([]string, len(parts))
	for i, p := range parts {
		dcParts[i] = "DC=" + p
	}
	dcSuffix := strings.Join(dcParts, ",")

	var ou string
	switch role {
	case RoleDC:
		ou = "OU=Domain Controllers"
	case RoleServer:
		ou = "OU=Servers"
	case RoleWorkstation:
		ou = "OU=Workstations"
	case RoleRouter:
		ou = "OU=Network Devices"
	default:
		ou = "OU=Computers"
	}
	return fmt.Sprintf("%s,%s", ou, dcSuffix)
}

// generateCertInfo creates a TLS cert for a system, valid from a year before
// now to a year after it.
func generateCertInfo(r *rand.Rand, fqdn, hostname string, ca *CertAuthority, now time.Time) *CertInfo {
	return &CertInfo{
		SubjectCN:    fqdn,
		Issuer:       ca.CommonName,
		SerialNumber: randomHex(r, 8),
		Thumbprint:   randomHex(r, 20),
		ValidFrom:    now.AddDate(-1, 0, 0),
		ValidTo:      now.AddDate(1, 0, 0),
		SANs:         []string{fqdn, hostname},
	}
}

// unusedHostname returns hostname, or the next number of it that is free, and adds it
// to used. It draws nothing, so a fleet without a collision is unchanged.
func unusedHostname(hostname string, used map[string]bool) string {
	for used[hostname] {
		hostname = nextHostnameNumber(hostname)
	}
	used[hostname] = true
	return hostname
}

// nextHostnameNumber increments a hostname's trailing number, keeping at
// least two digits: PAX-CI13 becomes PAX-CI14, and web-20 becomes web-21.
// Every GenerateHostname style ends in a number.
func nextHostnameNumber(hostname string) string {
	i := len(hostname)
	for i > 0 && hostname[i-1] >= '0' && hostname[i-1] <= '9' {
		i--
	}
	n, _ := strconv.Atoi(hostname[i:])
	return fmt.Sprintf("%s%02d", hostname[:i], n+1)
}
