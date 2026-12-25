package datagen

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// laterFields matches the empty fields that are newer than the hash.
var laterFields = regexp.MustCompile(`,"BuiltForApps":false|,"Clock":null|,"Location":null|,"Hardware":null|"Type":"",`)

// Adding machine types must not move anything a seed already produced: this is
// the hash of 50 seeded environments. It changes only when a wrong value is corrected.
// TestFleetsWithoutConflictsKeepTheirAddresses covers the addresses.
func TestEarlierIdentitiesKeepTheirSeededValues(t *testing.T) {
	t.Parallel()
	h := sha256.New()
	for seed := range int64(50) {
		seeds := NewSeedConfig()
		seeds.Shared = seed
		env, err := GenerateEnvironment(seeds, &EnvironmentOpts{
			DomainType:      DomainWindows,
			Now:             time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC),
			NetworkCount:    6,
			RequiredVendors: []ApplianceVendor{VendorF5},
			RequiredHosts:   []HostRequirement{{OS: OSMacOS}},
		})
		require.NoError(t, err)
		for _, s := range env.StorageSystems {
			// Computed floats, which TestCapacitiesAreTheSameEverywhere covers.
			s.Capacity = StorageCapacity{}
		}
		// Newer than the hash.
		dropAddresses(env)
		dropClocks(env)
		dropLocations(env)
		dropHardware(env)
		dropReleases(env)
		env.Domain.Type = ""
		b, err := json.Marshal([]any{env.Domain, env.Networks, env.Users, env.Groups, env.Systems, env.StorageSystems, env.NetworkSystems})
		require.NoError(t, err)
		_, _ = h.Write(laterFields.ReplaceAll(b, nil))
	}
	assert.Equal(t, "6c376141cd5161a6ec9c4175feeffe48d945a0a42a321495587ba637819c05d2", hex.EncodeToString(h.Sum(nil)))
}

// onEverySystem returns the applications of s without those that only some systems can have.
func onEverySystem(s *SystemIdentity) []*ApplicationIdentity {
	return slices.DeleteFunc(slices.Clone(s.Applications), func(a *ApplicationIdentity) bool {
		return notEverywhere[a.Name] != nil
	})
}

// dropReleases removes what changes with every update of the OS releases and of the programs
// that they have. TestLinuxProgramsFitTheDistribution covers those.
func dropReleases(env *Environment) {
	for _, s := range env.Systems {
		s.OSInfo = OSInfo{Type: s.OSInfo.Type}
		s.Applications = onEverySystem(s)
		for _, v := range s.Services {
			if s.OSInfo.Type == OSLinux {
				*v = ServiceIdentity{Name: v.Name, SystemRef: v.SystemRef}
			}
		}
		for _, a := range s.Applications {
			a.InstallDate = ""
			if s.OSInfo.Type == OSLinux {
				a.Version, a.InstallPath = "", ""
			}
			if strings.HasPrefix(a.Version, windowsBuild) {
				a.Version = windowsBuild
			}
		}
	}
}
