package datagen

import (
	"fmt"
	"math/rand"
	"strings"
)

// DeploymentTier is a host's deployment environment, emitted as the OTel
// deployment.environment.name resource attribute. The set is hardcoded for now;
// making the tier vocabulary and fleet distribution user-configurable is a
// future project (see stub-dynamic-deployment-tiers / round 16).
type DeploymentTier string

const (
	TierProd    DeploymentTier = "production"
	TierStaging DeploymentTier = "staging"
	TierTest    DeploymentTier = "test"
	TierDev     DeploymentTier = "development"
)

// DeploymentTiers is the hardcoded tier set; deploymentTierWeights is the
// default prod-heavy fleet distribution (prod 55%, the rest 15% each).
var (
	DeploymentTiers       = []DeploymentTier{TierProd, TierStaging, TierTest, TierDev}
	deploymentTierWeights = []float64{0.55, 0.15, 0.15, 0.15}
)

// OSInfo is the OpenTelemetry os.* projection source for a system: the fields
// map 1:1 to os.type / os.name / os.version / os.build_id / os.description. The
// values within one OSInfo are internally consistent (a real name/version/
// build/description that actually go together), sourced from authentic release
// data (see the pools below), not synthesized piecemeal.
type OSInfo struct {
	Type        OSType // os.type
	Name        string // os.name        e.g. "Ubuntu", "Microsoft Windows Server 2022", "macOS"
	Version     string // os.version     e.g. "22.04.5", "10.0.20348.2762", "14.6.1"
	BuildID     string // os.build_id    e.g. "5.15.0-119-generic", "20348", "23G80"
	Description string // os.description e.g. "Ubuntu 22.04.5 LTS"
}

// linuxRelease is one authentic Linux distro release. kernel becomes
// os.build_id; pretty is the os-release PRETTY_NAME (os.description).
type linuxRelease struct{ name, version, kernel, pretty string }

// windowsRelease is one Windows product. build is the CurrentBuildNumber
// (os.build_id); ubrs are real Update Build Revisions from the product's update
// history — one is chosen per generation to form the full version + ver-string.
type windowsRelease struct {
	name, build string
	ubrs        []int
}

// macRelease is one authentic macOS point release (version + ProductBuildVersion).
type macRelease struct{ version, build string }

// Authentic release data. Linux: os-release NAME / VERSION_ID / kernel /
// PRETTY_NAME. Windows: product name / build number / real UBRs from MS update
// history. macOS: verified version→build pairs (Apple/Wikipedia).
var (
	linuxReleases = []linuxRelease{
		{"Ubuntu", "22.04.5", "5.15.0-119-generic", "Ubuntu 22.04.5 LTS"},
		{"Debian GNU/Linux", "12", "6.1.0-18-amd64", "Debian GNU/Linux 12 (bookworm)"},
		{"Debian GNU/Linux", "11", "5.10.0-27-amd64", "Debian GNU/Linux 11 (bullseye)"},
		{"Red Hat Enterprise Linux", "9.3", "5.14.0-362.8.1.el9_3.x86_64", "Red Hat Enterprise Linux 9.3 (Plow)"},
		{"Fedora Linux", "39", "6.6.9-200.fc39.x86_64", "Fedora Linux 39 (Server Edition)"},
	}

	windowsReleases = []windowsRelease{
		{"Microsoft Windows Server 2022", "20348", []int{2227, 2322, 2340, 2762, 4405, 4529, 4893, 5020, 5139, 5386}},
		{"Microsoft Windows Server 2019", "17763", []int{8276, 8389, 8511, 8647, 8755, 8880, 9020}},
		{"Microsoft Windows Server 2016", "14393", []int{2724, 8330, 8783, 8868, 8957, 9062, 9140}},
		{"Microsoft Windows 11 Pro", "22631", []int{6199, 6276, 6345, 6491, 6649, 6783, 6936, 7079, 7219, 7376}},
		{"Microsoft Windows 10 Pro", "19045", []int{6575, 6691, 6809, 6937, 7058, 7184, 7291, 7417, 7548}},
	}

	macReleases = []macRelease{
		{"14.2.1", "23C71"}, {"14.3.1", "23D60"}, {"14.4", "23E214"}, {"14.4.1", "23E224"},
		{"14.5", "23F79"}, {"14.6", "23G80"}, {"14.6.1", "23G93"}, {"14.7", "23H124"},
		{"14.7.1", "23H222"}, {"14.7.2", "23H311"},
	}
)

// osRelease is one authentic release for an added OS: os.name / os.version /
// os.build_id / os.description, each an internally-consistent real value.
type osRelease struct{ name, version, buildID, description string }

// extendedReleases holds the authentic release pools for the OSType values added
// to the base set, each oldest-first for osInfoForTier. The hypervisor-host Linux flavors carry their real distro in
// os.name and emit os.type=linux via SemconvOSType. Values are real product
// versions and build strings.
var extendedReleases = map[OSType][]osRelease{
	OSESXi: {
		{"VMware ESXi", "7.0.3", "19193900", "VMware ESXi 7.0 Update 3c (build 19193900)"},
		{"VMware ESXi", "8.0.0", "20513097", "VMware ESXi 8.0 GA (build 20513097)"},
		{"VMware ESXi", "8.0.1", "21495797", "VMware ESXi 8.0 Update 1 (build 21495797)"},
		{"VMware ESXi", "8.0.2", "22380479", "VMware ESXi 8.0 Update 2 (build 22380479)"},
	},
	// AIX build IDs are oslevel -s strings.
	OSAIX: {
		{"AIX", "7.2", "7200-05-07-2346", "AIX 7.2 TL5 SP7"},
		{"AIX", "7.3", "7300-01-03-2346", "AIX 7.3 TL1 SP3"},
		{"AIX", "7.3", "7300-02-02-2420", "AIX 7.3 TL2 SP2"},
	},
	// Solaris build IDs are the entire package's branch:
	// 11.4.<SRU>.0.1.<build>.<nightly>.
	OSSolaris: {
		{"Oracle Solaris", "11.4", "11.4.42.0.1.113.1", "Oracle Solaris 11.4 SRU42"},
		{"Oracle Solaris", "11.4", "11.4.54.0.1.138.1", "Oracle Solaris 11.4 SRU54"},
		{"Oracle Solaris", "11.4", "11.4.66.0.1.164.1", "Oracle Solaris 11.4 SRU66"},
	},
	OSFreeBSD: {
		{"FreeBSD", "13.3-RELEASE", "13.3-RELEASE-p5", "FreeBSD 13.3-RELEASE-p5"},
		{"FreeBSD", "14.0-RELEASE", "14.0-RELEASE-p8", "FreeBSD 14.0-RELEASE-p8"},
		{"FreeBSD", "14.1-RELEASE", "14.1-RELEASE-p6", "FreeBSD 14.1-RELEASE-p6"},
	},
	OSOpenBSD: {
		{"OpenBSD", "7.3", "GENERIC.MP#1125", "OpenBSD 7.3"},
		{"OpenBSD", "7.4", "GENERIC.MP#1397", "OpenBSD 7.4"},
		{"OpenBSD", "7.5", "GENERIC.MP#82", "OpenBSD 7.5"},
	},
	OSXenDom0: {
		{"XCP-ng", "8.2.1", "4.19.0+1", "XCP-ng 8.2.1 LTS"},
		{"XCP-ng", "8.3", "4.19.0+1", "XCP-ng 8.3"},
	},
	OSNutanixAHV: {
		{"Nutanix AHV", "20220304.480", "5.10.149-1.nutanix.el7", "Nutanix AHV 20220304.480"},
		{"Nutanix AHV", "20230302.103003", "5.10.149-2.nutanix.el8", "Nutanix AHV 20230302.103003"},
	},
	// OpenStack KVM hosts run either distro, with no shared age order.
	OSOpenStackKVM: {
		{"Red Hat Enterprise Linux", "9.4", "5.14.0-427.13.1.el9_4.x86_64", "Red Hat Enterprise Linux 9.4 (Plow)"},
		{"Ubuntu", "22.04.4", "5.15.0-105-generic", "Ubuntu 22.04.4 LTS"},
	},
}

// buildExtendedOSInfo projects an osRelease into an OSInfo carrying os as the
// os.type source. SemconvOSType handles the linux mapping for hypervisor hosts.
func buildExtendedOSInfo(os OSType, rel osRelease) OSInfo {
	return OSInfo{
		Type:        os,
		Name:        rel.name,
		Version:     rel.version,
		BuildID:     rel.buildID,
		Description: rel.description,
	}
}

// windowsServerReleases are the Windows Server releases: a domain controller
// runs only these. Any other role may run any release (a server OS on a
// workstation is rare but real).
var windowsServerReleases = func() []windowsRelease {
	var out []windowsRelease
	for _, rel := range windowsReleases {
		if strings.Contains(rel.name, "Windows Server") {
			out = append(out, rel)
		}
	}
	return out
}()

// windowsReleasesFor is the Windows release pool for a role.
func windowsReleasesFor(role SystemRole) []windowsRelease {
	if role == RoleDC {
		return windowsServerReleases
	}
	return windowsReleases
}

// GenerateOSInfo returns a coherent OSInfo for the given OS type and role,
// drawn from the authentic release pools. Windows picks one real UBR per
// selection. Deterministic for a given (r, os, role).
func GenerateOSInfo(r *rand.Rand, os OSType, role SystemRole) OSInfo {
	switch os {
	case OSWindows:
		pool := windowsReleasesFor(role)
		rel := pool[r.Intn(len(pool))]                                  // #nosec G404
		return buildWindowsOSInfo(rel, rel.ubrs[r.Intn(len(rel.ubrs))]) // #nosec G404
	case OSMacOS:
		return buildMacOSInfo(macReleases[r.Intn(len(macReleases))]) // #nosec G404
	default:
		if pool, ok := extendedReleases[os]; ok {
			return buildExtendedOSInfo(os, pool[r.Intn(len(pool))]) // #nosec G404
		}
		return buildLinuxOSInfo(linuxReleases[r.Intn(len(linuxReleases))]) // #nosec G404
	}
}

// osInfoForTier picks a release biased by patch currency: the pinned baseline
// (older=true) draws from the conservative/older end of an ordered patch
// timeline, non-prod (older=false) from the newer end. Linux and OpenStack
// KVM have no cross-distro age ordering, so they draw any release regardless.
func osInfoForTier(r *rand.Rand, os OSType, role SystemRole, older bool) OSInfo {
	switch os {
	case OSWindows:
		pool := windowsReleasesFor(role)
		rel := pool[r.Intn(len(pool))] // #nosec G404
		return buildWindowsOSInfo(rel, rel.ubrs[pickHalfIndex(r, len(rel.ubrs), older)])
	case OSMacOS:
		return buildMacOSInfo(macReleases[pickHalfIndex(r, len(macReleases), older)])
	default:
		if pool, ok := extendedReleases[os]; ok {
			if os == OSOpenStackKVM {
				return buildExtendedOSInfo(os, pool[r.Intn(len(pool))]) // #nosec G404
			}
			return buildExtendedOSInfo(os, pool[pickHalfIndex(r, len(pool), older)])
		}
		return buildLinuxOSInfo(linuxReleases[r.Intn(len(linuxReleases))]) // #nosec G404
	}
}

// pickHalfIndex returns an index into an n-element, oldest-first pool: the older
// half [0, n/2) when older is true, else the newer half [n/2, n).
func pickHalfIndex(r *rand.Rand, n int, older bool) int {
	half := n / 2
	if older {
		if half == 0 {
			return 0
		}
		return r.Intn(half) // #nosec G404
	}
	return half + r.Intn(n-half) // #nosec G404
}

func buildWindowsOSInfo(rel windowsRelease, ubr int) OSInfo {
	version := fmt.Sprintf("10.0.%s.%d", rel.build, ubr)
	return OSInfo{
		Type:        OSWindows,
		Name:        rel.name,
		Version:     version,
		BuildID:     rel.build,
		Description: fmt.Sprintf("Microsoft Windows [Version %s]", version),
	}
}

func buildMacOSInfo(rel macRelease) OSInfo {
	return OSInfo{
		Type:        OSMacOS,
		Name:        "macOS",
		Version:     rel.version,
		BuildID:     rel.build,
		Description: fmt.Sprintf("macOS %s (%s)", rel.version, rel.build),
	}
}

func buildLinuxOSInfo(rel linuxRelease) OSInfo {
	return OSInfo{
		Type:        OSLinux,
		Name:        rel.name,
		Version:     rel.version,
		BuildID:     rel.kernel,
		Description: rel.pretty,
	}
}

// GenerateHostID returns an OS-appropriate host.id: a /etc/machine-id-style
// 32-char lowercase hex string on Linux (and the hypervisor-host Linux flavors),
// a registry MachineGuid-style GUID on Windows, an uppercase IOPlatformUUID on
// macOS, a lowercase SMBIOS/system UUID on ESXi and the BSDs, an AIX
// uname-m-style machine id, and an 8-hex-digit hostid on Solaris.
func GenerateHostID(r *rand.Rand, os OSType) string {
	h := randomHex(r, 16) // 32 lowercase hex chars
	switch os {
	case OSWindows, OSESXi, OSFreeBSD, OSOpenBSD:
		return formatUUID(h)
	case OSMacOS:
		return strings.ToUpper(formatUUID(h))
	case OSAIX:
		// uname -m form: "00" + 6-hex serial + "4C00" model suffix.
		return "00" + strings.ToUpper(h[:6]) + "4C00"
	case OSSolaris:
		// hostid: 8 lowercase hex digits.
		return h[:8]
	default:
		return h
	}
}

// formatUUID inserts UUID dashes (8-4-4-4-12) into a 32-char hex string.
func formatUUID(hex32 string) string {
	return hex32[0:8] + "-" + hex32[8:12] + "-" + hex32[12:16] + "-" + hex32[16:20] + "-" + hex32[20:32]
}
