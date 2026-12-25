package datagen

import (
	"slices"
	"strconv"
)

// osPolicy answers which releases and which Linux distribution the machines of one
// environment may run. Whatever gives a machine its OS asks it. It allows the newest
// release of each system, and a single distribution.
type osPolicy struct {
	// linux is the family that every Linux machine runs.
	linux string
}

// newOSPolicy lets the seed choose the Linux distribution. Nothing else does: whatever an
// environment needs, it runs on the chosen one.
func newOSPolicy(seed int64) osPolicy {
	var ids []string
	for _, f := range osReleases().Families {
		if f.OS == OSLinux {
			ids = append(ids, f.ID)
		}
	}
	// Each has the same chance. One that is new in the data takes over some of the seeds,
	// and the others keep theirs.
	return osPolicy{ids[highest(len(ids), func(i int) string { return ids[i] }, "linux distribution/"+strconv.FormatInt(seed, 10))]}
}

// osQuery is what the OS of a machine has to fit.
type osQuery struct {
	os   OSType
	role SystemRole
	arch Arch
	apps []string // the applications that the machine has to run
}

// osCandidate is a release that a machine can have, with the builds that fit it.
type osCandidate struct {
	family *osFamily
	row    *osReleaseRow
	builds []*osBuild
}

// newest returns the newest release of f for the architecture of q, or false if it does
// not fit q. An older one never takes its place.
func (q osQuery) newest(f *osFamily) (osCandidate, bool) {
	asOf := osReleases().AsOf
	for _, rel := range slices.Backward(f.Releases) {
		if rel.Interim || rel.Released.After(asOf.Time) {
			continue
		}
		builds := slices.DeleteFunc(f.buildsFor(rel, q.arch), func(b *osBuild) bool { return b.Date.After(asOf.Time) })
		if len(builds) == 0 {
			continue
		}
		return osCandidate{f, rel, builds}, true
	}
	return osCandidate{}, false
}

// familyWindowsClient has the releases of Windows for workstations. The other families of
// Windows are for servers.
const familyWindowsClient = "windows_client"

// allows reports whether a machine that q describes runs a release of f.
func (p osPolicy) allows(q osQuery, f *osFamily) bool {
	switch q.os {
	case OSLinux, OSOpenStackKVM:
		return f.ID == p.linux
	case OSWindows:
		return f.OS == OSWindows && (f.ID == familyWindowsClient) == (q.role == RoleWorkstation)
	}
	return f.OS == q.os
}

// release returns the release that a machine runs, or false when its OS has none for its
// architecture.
func (p osPolicy) release(q osQuery) (osCandidate, bool) {
	for _, f := range osReleases().Families {
		if p.allows(q, f) {
			if c, ok := q.newest(f); ok {
				return c, true
			}
		}
	}
	return osCandidate{}, false
}

// archs is the order in which a machine gets an architecture that its OS runs on.
var archs = []Arch{ArchAMD64, ArchARM64, ArchPPC64}

// fitArch returns arch if there is a release for it that can run the applications of q, and
// else an architecture that has one.
func (p osPolicy) fitArch(q osQuery, arch Arch) Arch {
	for _, a := range slices.Concat([]Arch{arch}, archs) {
		q.arch = a
		if c, ok := p.release(q); ok && (len(q.apps) == 0 || runOn(c.family.info(c.row, c.builds[0], a), a, q.role, q.apps)) {
			return a
		}
	}
	return arch // Safety net: every OS has a release.
}
