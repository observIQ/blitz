package datagen

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Adding machine types must not move anything a seed already produced: this is
// the hash of 50 seeded environments. It changes only when a wrong value is corrected.
func TestEarlierIdentitiesKeepTheirSeededValues(t *testing.T) {
	t.Parallel()
	h := sha256.New()
	for seed := range int64(50) {
		seeds := NewSeedConfig()
		seeds.Shared = seed
		env, err := GenerateEnvironment(seeds, &EnvironmentOpts{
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
		dropClocks(env) // newer than the hash
		b, err := json.Marshal([]any{env.Domain, env.Networks, env.Users, env.Groups, env.Systems, env.StorageSystems, env.NetworkSystems})
		require.NoError(t, err)
		_, _ = h.Write(bytes.ReplaceAll(b, []byte(`,"Clock":null`), nil))
	}
	assert.Equal(t, "7f342096c0ba65f49390a51116c7ed0b7666583641805d35430eb46dceed408d", hex.EncodeToString(h.Sum(nil)))
}
