package datagen

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math/rand"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// deviceOf returns the device a seed builds for a model.
func deviceOf(t *testing.T, model string, seed int64) *NetworkSystemIdentity {
	t.Helper()
	i := slices.IndexFunc(networkModels, func(s networkModelSpec) bool { return s.model == model })
	require.GreaterOrEqual(t, i, 0, "no model %q", model)
	return generateNetworkSystem(rand.New(rand.NewSource(seed)), networkModels[i]) // #nosec G404 -- test
}

// presence says how often a model's devices have a facet.
type presence int

const (
	never presence = iota
	sometimes
	always
)

func TestDeferredFacetsPerModel(t *testing.T) {
	type want struct{ vpn, wan, proxy, dpi presence }
	models := map[string]want{
		"Catalyst 9300-48P":    {dpi: sometimes},
		"Catalyst 9500-48Y4C":  {},
		"Nexus 9336C-FX2":      {},
		"Catalyst 9800-40 WLC": {dpi: always},
		"DCS-7050SX3-48YC8":    {},
		"DCS-7280SR3-48YC8":    {},
		"EX4300-48T":           {},
		"SRX1500":              {vpn: sometimes, proxy: always, dpi: always},
		"MX240":                {vpn: sometimes, dpi: sometimes},
		"BIG-IP i5800":         {vpn: sometimes, wan: sometimes, proxy: always, dpi: sometimes},
		"PA-3220":              {vpn: sometimes, proxy: always, dpi: always},
		"FortiGate 100F":       {vpn: sometimes, proxy: always, dpi: always},
	}
	require.Len(t, models, len(networkModels), "every model needs an expectation")
	const devices = 200
	for model, w := range models {
		t.Run(model, func(t *testing.T) {
			var vpn, wan, proxy, dpi int
			for seed := range int64(devices) {
				n := deviceOf(t, model, seed)
				require.NoError(t, n.Validate())
				for _, c := range []struct {
					n   *int
					has bool
				}{{&vpn, n.VPNTermination != nil}, {&wan, n.WANOptimization != nil}, {&proxy, n.Proxy != nil}, {&dpi, n.DPI != nil}} {
					if c.has {
						*c.n++
					}
				}
			}
			seen := func(count int) presence {
				switch count {
				case 0:
					return never
				case devices:
					return always
				default:
					return sometimes
				}
			}
			assert.Equal(t, w, want{seen(vpn), seen(wan), seen(proxy), seen(dpi)})
		})
	}
}

// The optional facets of one model come and go independently of each other.
func TestOptionalFacetsAreIndependent(t *testing.T) {
	for _, model := range []string{"BIG-IP i5800", "MX240"} {
		seen := map[[2]bool]bool{}
		for seed := range int64(200) {
			n := deviceOf(t, model, seed)
			seen[[2]bool{n.VPNTermination != nil, n.DPI != nil}] = true
		}
		assert.Len(t, seen, 4, "%s: VPN and DPI should occur in every combination", model)
	}
}

func TestVPNFacetValues(t *testing.T) {
	// A limit of 0 is one the vendor does not publish.
	for model, limit := range map[string]struct {
		protocols      []string
		tunnels, users int
	}{
		"PA-3220":        {[]string{"ipsec", "ssl"}, 4000, 1024},
		"FortiGate 100F": {[]string{"ipsec", "ssl"}, 2500, 500},
		"SRX1500":        {[]string{"ipsec", "ssl"}, 2000, 1000},
		"BIG-IP i5800":   {[]string{"ipsec", "ssl"}, 0, 0},
		"MX240":          {[]string{"ipsec"}, 0, 0},
	} {
		found, maxTunnels, maxUsers := 0, 0, 0
		for seed := range int64(200) {
			v := deviceOf(t, model, seed).VPNTermination
			if v == nil {
				continue
			}
			found++
			maxTunnels, maxUsers = max(maxTunnels, v.SiteToSiteTunnels), max(maxUsers, v.RemoteAccessUsers)
			assert.Equal(t, limit.protocols, v.Protocols, model)
			assert.LessOrEqual(t, v.SiteToSiteTunnels, limit.tunnels, model)
			assert.LessOrEqual(t, v.RemoteAccessUsers, limit.users, model)
			assert.Equal(t, limit.tunnels > 0, v.SiteToSiteTunnels > 0, model)
			assert.Equal(t, limit.users > 0, v.RemoteAccessUsers > 0, model)
		}
		assert.NotZero(t, found, model)
		assert.GreaterOrEqual(t, maxTunnels, limit.tunnels*9/10, "%s should use its whole range", model)
		assert.GreaterOrEqual(t, maxUsers, limit.users*9/10, "%s should use its whole range", model)
	}
}

// BIG-IP lost its WAN optimization module in version 16.
func TestWANOptimizationNeedsBIGIP15(t *testing.T) {
	found, dedup := 0, 0
	for seed := range int64(400) {
		n := deviceOf(t, "BIG-IP i5800", seed)
		w := n.WANOptimization
		if w == nil {
			continue
		}
		found++
		assert.True(t, strings.HasPrefix(n.OS.Version, "15."), "WAN optimization on BIG-IP %s", n.OS.Version)
		assert.True(t, w.Compression)
		if w.Deduplication {
			dedup++
		}
	}
	assert.NotZero(t, found)
	assert.NotZero(t, dedup)
	assert.Less(t, dedup, found)
}

func TestProxyDirections(t *testing.T) {
	forward := map[string]int{}
	for seed := range int64(100) {
		for _, model := range []string{"PA-3220", "FortiGate 100F", "SRX1500", "BIG-IP i5800"} {
			p := deviceOf(t, model, seed).Proxy
			require.NotNil(t, p, model)
			assert.Equal(t, model != "PA-3220", p.Reverse, model)
			if p.Forward {
				forward[model]++
			}
		}
	}
	assert.Equal(t, 100, forward["PA-3220"])
	assert.Equal(t, 100, forward["FortiGate 100F"])
	assert.Equal(t, 100, forward["SRX1500"])
	assert.NotZero(t, forward["BIG-IP i5800"])
	assert.Less(t, forward["BIG-IP i5800"], 100, "forward proxying is a separate BIG-IP module")
}

func TestDPIEngineMatchesModel(t *testing.T) {
	want := map[string]string{
		"PA-3220":              "App-ID",
		"FortiGate 100F":       "Application Control",
		"SRX1500":              "AppID",
		"MX240":                "Application Identification",
		"BIG-IP i5800":         "PEM",
		"Catalyst 9300-48P":    "NBAR2",
		"Catalyst 9800-40 WLC": "NBAR2",
	}
	seen := map[string]bool{}
	for seed := range int64(50) {
		for _, spec := range networkModels {
			if n := deviceOf(t, spec.model, seed); n.DPI != nil {
				assert.Equal(t, want[n.Model], n.DPI.Engine, n.Model)
				seen[n.Model] = true
			}
		}
	}
	assert.Len(t, seen, len(want))
}

// Adding facets must not move anything a seed already produced: this is the
// hash of 50 seeded fleets, without the later fields. It changed once since, when
// the ports and the largest number of access points became those of the products.
// TestFleetsWithoutConflictsKeepTheirAddresses covers the addresses.
func TestEarlierDeviceFieldsKeepTheirSeededValues(t *testing.T) {
	t.Parallel()
	h := sha256.New()
	for seed := range int64(50) {
		seeds := NewSeedConfig()
		seeds.Shared = seed
		env, err := GenerateEnvironment(seeds, &EnvironmentOpts{
			NetworkSystemCount: 10,
			RequiredVendors:    []ApplianceVendor{VendorF5, VendorPaloAlto},
			RequiredRouters:    12,
		})
		require.NoError(t, err)
		dropAddresses(env)
		b, err := json.Marshal(env.NetworkSystems)
		require.NoError(t, err)
		var devices []map[string]any
		require.NoError(t, json.Unmarshal(b, &devices))
		for _, d := range devices {
			for _, later := range []string{"VPNTermination", "WANOptimization", "Proxy", "DPI", "Clock", "Location", "Hardware"} {
				delete(d, later)
			}
		}
		b, err = json.Marshal(devices)
		require.NoError(t, err)
		_, _ = h.Write(b)
	}
	assert.Equal(t, "2c8680e8745d627aba6cb4cf2815793c99c364ece5b5b753e78e2e1c448dae68", hex.EncodeToString(h.Sum(nil)))
}
