package datagen

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"regexp"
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
		env.Domain.Type = ""
		b, err := json.Marshal([]any{env.Domain, env.Networks, env.Users, env.Groups, env.Systems, env.StorageSystems, env.NetworkSystems})
		require.NoError(t, err)
		_, _ = h.Write(laterFields.ReplaceAll(b, nil))
	}
	assert.Equal(t, "5dc6597c7bb5367015c2366f0e1c8dd25c7a729189ed892cd6d14521a563ec12", hex.EncodeToString(h.Sum(nil)))
}
