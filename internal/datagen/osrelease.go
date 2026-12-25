package datagen

import (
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
// data (see os_releases.json), not synthesized piecemeal.
type OSInfo struct {
	Type        OSType // os.type
	Name        string // os.name        e.g. "Ubuntu", "Microsoft Windows Server 2025", "macOS"
	Version     string // os.version     e.g. "26.04.1", "10.0.26100.34034", "26.7.4"
	BuildID     string // os.build_id    e.g. "7.0.0-56-generic", "26100", "25G429"
	Description string // os.description e.g. "Ubuntu 26.04.1 LTS"
}

// GenerateOSInfo returns the OS of a machine outside production that belongs to no
// environment: the newest release in os_releases.json, for the architecture that most
// machines with that OS have. r chooses the distribution of a Linux machine. It is the same
// for a given r, os and role.
func GenerateOSInfo(r *rand.Rand, os OSType, role SystemRole) OSInfo {
	p := newOSPolicy(r.Int63()) // #nosec G404
	q := osQuery{os: os, role: role}
	q.arch = p.fitArch(q, ArchAMD64)
	return p.draw(r, q, otherLag)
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
