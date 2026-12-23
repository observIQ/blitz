package datagen

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math"
	"math/rand"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGenerateStorageSystem_AllHPEModels(t *testing.T) {
	r := rand.New(rand.NewSource(42))
	for _, spec := range hpeStorageModels {
		s := generateStorageSystem(r, spec)

		if err := s.Validate(); err != nil {
			t.Errorf("%s: Validate() = %v, want nil", spec.model, err)
		}
		if s.Vendor != StorageVendorHPE {
			t.Errorf("%s: vendor = %q, want hpe", spec.model, s.Vendor)
		}
		if s.Model != spec.model {
			t.Errorf("model = %q, want %q", s.Model, spec.model)
		}
		if s.OS == nil || s.OS.Vendor != VendorHPE || s.OS.Family != spec.osFamily {
			t.Errorf("%s: OS = %v, want vendor hpe family %q", spec.model, s.OS, spec.osFamily)
		}
		// Capacity coherence.
		c := s.Capacity
		if !(c.RawCapacityTB >= c.UsableCapacityTB && c.UsableCapacityTB > 0) {
			t.Errorf("%s: raw %.1f must be >= usable %.1f > 0", spec.model, c.RawCapacityTB, c.UsableCapacityTB)
		}
		if c.EffectiveCapacityTB < c.UsableCapacityTB {
			t.Errorf("%s: effective %.1f < usable %.1f", spec.model, c.EffectiveCapacityTB, c.UsableCapacityTB)
		}
		if c.DataReductionRatio < 1 {
			t.Errorf("%s: data reduction ratio %.2f < 1", spec.model, c.DataReductionRatio)
		}
		if len(s.Drives) == 0 {
			t.Errorf("%s: no drives", spec.model)
		}
		if s.ManagementInterface == nil {
			t.Errorf("%s: nil management interface", spec.model)
		}
	}
}

func TestStorageSystemIdentity_Validate(t *testing.T) {
	good := generateStorageSystem(rand.New(rand.NewSource(1)), hpeStorageModels[0])

	// mutate returns a copy of good with fn applied, for negative cases.
	mutate := func(fn func(s *StorageSystemIdentity)) *StorageSystemIdentity {
		cp := *good
		fn(&cp)
		return &cp
	}

	tests := []struct {
		name    string
		s       *StorageSystemIdentity
		wantErr bool
	}{
		{"valid", good, false},
		{"OS vendor incoherent with family", mutate(func(s *StorageSystemIdentity) {
			s.OS = &ApplianceOS{Vendor: VendorFortinet, Family: FamilyNimbleOS, Version: "6.1.2.0"}
		}), true},
		{"empty vendor", mutate(func(s *StorageSystemIdentity) { s.Vendor = "" }), true},
		{"nil OS", mutate(func(s *StorageSystemIdentity) { s.OS = nil }), true},
		{"no names at all", mutate(func(s *StorageSystemIdentity) { s.WWN, s.IQN, s.NAA, s.WWPN = "", "", "", nil }), false},
		{"bad WWN", mutate(func(s *StorageSystemIdentity) { s.WWN = "zz:zz" }), true},
		{"bad NAA", mutate(func(s *StorageSystemIdentity) { s.NAA = "naa.5deadbeef" }), true},
		{"bad IQN", mutate(func(s *StorageSystemIdentity) { s.IQN = "not-an-iqn" }), true},
		{"usable exceeds raw", mutate(func(s *StorageSystemIdentity) { s.Capacity.UsableCapacityTB = s.Capacity.RawCapacityTB + 1 }), true},
		{"effective below usable", mutate(func(s *StorageSystemIdentity) { s.Capacity.EffectiveCapacityTB = s.Capacity.UsableCapacityTB - 1 }), true},
		{"implausible reduction", mutate(func(s *StorageSystemIdentity) { s.Capacity.EffectiveCapacityTB = s.Capacity.UsableCapacityTB * 100 }), true},
		{"empty model", mutate(func(s *StorageSystemIdentity) { s.Model = "" }), true},
		{"empty serial", mutate(func(s *StorageSystemIdentity) { s.Serial = "" }), true},
		{"invalid OS", mutate(func(s *StorageSystemIdentity) { s.OS = &ApplianceOS{} }), true},
		{"malformed WWPN", mutate(func(s *StorageSystemIdentity) { s.WWPN = []string{"zz:zz"} }), true},
		{"non-positive capacity", mutate(func(s *StorageSystemIdentity) { s.Capacity.RawCapacityTB = 0 }), true},
		{"reduction below one", mutate(func(s *StorageSystemIdentity) { s.Capacity.DataReductionRatio = 0.5 }), true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := tt.s.Validate(); (err != nil) != tt.wantErr {
				t.Errorf("Validate() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

func TestRandomStorageSystemIdentity_Deterministic(t *testing.T) {
	a := RandomStorageSystemIdentity(rand.New(rand.NewSource(99)))
	b := RandomStorageSystemIdentity(rand.New(rand.NewSource(99)))
	if !reflect.DeepEqual(a, b) {
		t.Error("same seed produced different storage systems")
	}
	if err := a.Validate(); err != nil {
		t.Errorf("RandomStorageSystemIdentity produced invalid system: %v", err)
	}
}

// arrays returns what some seeds build for a model.
func arrays(t *testing.T, model string) []*StorageSystemIdentity {
	t.Helper()
	i := slices.IndexFunc(hpeStorageModels, func(s storageModelSpec) bool { return s.model == model })
	require.GreaterOrEqual(t, i, 0, "no model %q", model)
	var out []*StorageSystemIdentity
	for seed := range int64(200) {
		s := generateStorageSystem(rand.New(rand.NewSource(seed)), hpeStorageModels[i]) // #nosec G404 -- test
		require.NoError(t, s.Validate())
		out = append(out, s)
	}
	return out
}

// An array has the drives that its raw capacity takes. Their number, and how many are in each
// enclosure, follow the rules for the model in HPE's QuickSpecs.
func TestArraysHaveTheDrivesTheirCapacityTakes(t *testing.T) {
	const (
		es3      = "Nimble ES3"
		afs3     = "Nimble AFS3"
		sas8000  = "3PAR StoreServ 8000 SFF SAS Drive Enclosure"
		sas9000  = "3PAR 9000 SFF SAS Drive Enclosure"
		ps2140   = "Alletra 2140"
		jbof     = "Alletra Storage MP 10001 NVMe Expansion Shelf"
		x10000   = "Alletra MP X10000 JBOF Storage Shelf"
		lff      = "Primera 600 LFF Storage Enclosure"
		anyEven8 = "8, 10, ... 24"
	)
	// What one enclosure can hold.
	holds := func(rule any, n int) bool {
		switch rule := rule.(type) {
		case []int:
			return slices.Contains(rule, n)
		case string: // the 8 to 24 drives, in steps of two, of a B10000 chassis
			return n >= 8 && n <= 24 && n%2 == 0
		default: // pairs, as in every enclosure of a 3PAR
			return n >= 2 && n <= 24 && n%2 == 0
		}
	}
	type rules struct {
		smallest, largest float64 // raw
		own               int     // bays for such drives in the array itself
		inArray           any     // how many drives those take
		shelfModel        string
		bays              int
		inShelf           any
		fewest, most      int // enclosures, the array itself included if it has bays
		drive             string
		sizes             []float64
	}
	for model, want := range map[string]rules{
		"Nimble HF20":  {21, 210, 21, []int{21}, es3, 21, []int{21}, 1, 7, "hdd", []float64{1, 2, 4, 6, 10}},
		"Nimble HF40":  {21, 504, 21, []int{21}, es3, 21, []int{21}, 1, 7, "hdd", []float64{1, 2, 4, 6, 10, 14}},
		"Nimble AF40":  {11.52, 184.32, 48, []int{24, 48}, afs3, 48, []int{24, 48}, 1, 2, "ssd", []float64{0.48, 0.96, 1.92, 3.84, 7.68}},
		"Nimble AF80":  {23.04, 1105.92, 48, []int{24, 48}, afs3, 48, []int{24, 48}, 1, 3, "ssd", []float64{0.96, 1.92, 3.84, 7.68}},
		"3PAR 8200":    {9.6, 432, 24, nil, sas8000, 24, nil, 1, 10, "hdd", []float64{1.2, 1.8}},
		"3PAR 8440":    {15.36, 1842.2, 24, nil, sas8000, 24, nil, 1, 10, "ssd", []float64{1.92, 3.84, 7.68, 15.36}},
		"3PAR 9450":    {15.36, 3298.5, 0, nil, sas9000, 24, nil, 2, 12, "ssd", []float64{1.92, 3.84, 7.68, 15.36}},
		"Alletra 6010": {23.04, 92.16, 24, []int{12, 24}, ps2140, 24, []int{24}, 1, 2, "nvme-ssd", []float64{1.92, 3.84}},
		"Alletra 6030": {23.04, 184.32, 24, []int{12, 24}, ps2140, 24, []int{24}, 1, 3, "nvme-ssd", []float64{1.92, 3.84, 7.68}},
		"Alletra MP B10000": {15.36, 2211.84, 24, anyEven8, jbof, 24, anyEven8, 1, 3, "nvme-ssd",
			[]float64{1.92, 3.84, 7.68, 15.36, 30.72}},
		"Alletra MP X10000": {92.16, 11796.48, 0, nil, x10000, 24, []int{24}, 1, 8, "nvme-ssd", []float64{3.84, 7.68, 15.36, 30.72, 61.44}},
		"StoreOnce 3660":    {80, 272, 10, []int{10}, lff, 12, []int{12}, 1, 3, "hdd", []float64{8}},
		"StoreOnce 5260":    {192, 768, 0, nil, lff, 12, []int{12}, 1, 4, "hdd", []float64{16}},
	} {
		t.Run(model, func(t *testing.T) {
			smallest, largest, fewest, most := math.Inf(1), 0.0, math.MaxInt, 0
			sizes := map[float64]bool{}
			for _, s := range arrays(t, model) {
				raw := s.Capacity.RawCapacityTB
				smallest, largest = min(smallest, raw), max(largest, raw)
				fewest, most = min(fewest, len(s.Shelves)), max(most, len(s.Shelves))

				var inShelves []StorageDrive
				serials := map[string]bool{}
				for i, shelf := range s.Shelves {
					bays, shelfModel, rule := want.bays, want.shelfModel, want.inShelf
					if want.own > 0 && i == 0 {
						bays, shelfModel, rule = want.own, model, want.inArray
					}
					require.Equal(t, fmt.Sprintf("shelf-%02d", i+1), shelf.ID)
					require.Equal(t, bays, shelf.DriveBays)
					require.Equal(t, shelfModel, shelf.Model)
					require.True(t, holds(rule, len(shelf.Drives)), "%d drives in %s of %d", len(shelf.Drives), shelf.ID, len(s.Drives))
					if i > 0 && shelfModel == ps2140 {
						require.Len(t, s.Shelves[0].Drives, 24, "an Alletra 6000 is full before it gets a shelf")
					}
					for bay, d := range shelf.Drives {
						require.Equal(t, fmt.Sprintf("shelf%d-bay%02d", i+1, bay+1), d.Slot)
						require.False(t, serials[d.Serial], "%s is there twice", d.Serial)
						serials[d.Serial] = true
						require.Equal(t, want.drive, d.Type)
						require.Contains(t, want.sizes, d.CapacityTB)
						require.Equal(t, s.Drives[0].CapacityTB, d.CapacityTB)
						sizes[d.CapacityTB] = true
					}
					inShelves = append(inShelves, shelf.Drives...)
				}
				require.Equal(t, s.Drives, inShelves)
				require.InDelta(t, raw, float64(len(s.Drives))*s.Drives[0].CapacityTB, 1e-9)
				if model == "Alletra 6010" && len(s.Shelves) > 1 {
					require.Equal(t, 1.92, s.Drives[0].CapacityTB, "the only size of a shelf for the 6010")
				}
			}
			assert.Less(t, smallest, want.smallest+want.largest*0.05, "should use its whole range")
			assert.GreaterOrEqual(t, smallest, want.smallest-1e-9)
			assert.Greater(t, largest, want.largest*0.8, "should use its whole range")
			assert.LessOrEqual(t, largest, want.largest+1e-9)
			assert.Equal(t, want.fewest, fewest)
			assert.Equal(t, want.most, most)
			assert.Len(t, sizes, len(want.sizes), "uses every size")
		})
	}
}

// Usable capacity is what HPE publishes for the raw capacity. For a 3PAR it publishes none, and
// the size is that of RAID 6 in sets of 6+2 after the spares.
func TestArraysHaveTheUsableCapacityOfTheModel(t *testing.T) {
	type published struct{ raw, usable, within float64 }
	for model, want := range map[string][]published{
		// HPE cuts these to whole TB.
		"Nimble HF20":  {{21, 16, 1}, {210, 169, 1}},
		"Nimble HF40":  {{21, 16, 1}, {504, 406, 1}},
		"Nimble AF40":  {{11.52, 8, 1}, {184.32, 136, 1}},
		"Nimble AF80":  {{23.04, 17, 1}, {1105.92, 815, 1}},
		"Alletra 6010": {{23.04, 12, 0}, {92.16, 66, 0}},
		"Alletra 6030": {{23.04, 12, 0}, {184.32, 135, 0}},
		// From the effective capacity at the reduction that HPE assumes, 4:1 and 2:1.
		"Alletra MP B10000": {{737.28, 1993.5 / 4, 0.1}, {2211.84, 6165.6 / 4, 0.1}},
		"Alletra MP X10000": {{1474.56, 2194.14 / 2, 0.1}, {11796.48, 35106.32 / 4, 0.1}},
		"StoreOnce 3660":    {{80, 56, 0}, {176, 128, 0}, {272, 200, 0}},
		"StoreOnce 5260":    {{192, 144, 0}, {384, 288, 0}, {576, 432, 0}, {768, 576, 0}},
		"3PAR 8200":         {{9.6, 6.3, 1e-9}, {28.8, 20.7, 1e-9}, {432, 315.9, 1e-9}},
		"3PAR 8440":         {{15.36, 10.08, 1e-9}},
		"3PAR 9450":         {{15.36, 10.08, 1e-9}},
	} {
		t.Run(model, func(t *testing.T) {
			i := slices.IndexFunc(hpeStorageModels, func(s storageModelSpec) bool { return s.model == model })
			d := hpeStorageModels[i].drives
			for _, p := range want {
				assert.InDelta(t, p.usable, d.usable(p.raw, d.sizes[0]), p.within, "%v TB raw", p.raw)
			}
			bySize := arrays(t, model)
			slices.SortFunc(bySize, func(a, b *StorageSystemIdentity) int {
				return cmp.Compare(a.Capacity.RawCapacityTB, b.Capacity.RawCapacityTB)
			})
			seen := map[float64]float64{}
			for _, s := range bySize {
				c := s.Capacity
				require.InDelta(t, d.usable(c.RawCapacityTB, s.Drives[0].CapacityTB), c.UsableCapacityTB, 0)
				if was, ok := seen[c.RawCapacityTB]; ok && !strings.HasPrefix(model, "3PAR") { // its spare is a drive
					require.InDelta(t, was, c.UsableCapacityTB, 0, "%v TB raw", c.RawCapacityTB)
				}
				seen[c.RawCapacityTB] = c.UsableCapacityTB
				require.Greater(t, c.UsableCapacityTB, c.RawCapacityTB*0.5)
				require.Less(t, c.UsableCapacityTB, c.RawCapacityTB*0.81)
			}
		})
	}
}

// The names have the form that HPE's documentation shows for the family. An X10000 has only
// Ethernet and serves objects and files, so it has none. A Nimble or an Alletra 6000 names its
// volumes with an EUI, and a StoreOnce has no volumes, so those have no NAA.
func TestArraysHaveTheNamesOfTheModel(t *testing.T) {
	type names struct{ wwn, wwpn, iqn, naa string }
	nimble := names{
		`^56:c9:ce:90:(..:..:..):00$`, `^56:c9:ce:90:(..:..:..):0[1-4]$`,
		`^iqn\.2007-11\.com\.nimblestorage:group-hpe-[0-9a-f]{10}-g[0-9a-f]{16}$`, `^$`,
	}
	par := func(fc, iscsi string) names {
		return names{
			`^2f:f7:00:02:ac:(..:..:..)$`, `^2[01]:` + fc + `[12]:00:02:ac:(..:..:..)$`,
			`^iqn\.2000-05\.com\.3pardata:20` + iscsi + `10002ac([0-9a-f]{6})$`, `^naa\.60002ac0{16}100([0-9a-f]{6})$`,
		}
	}
	storeOnce := names{
		`^50:01:10:a[0-9a-f](:..){4}$`, `^50:01:10:a[0-9a-f](:..){4}$`,
		`^iqn\.1986-03\.com\.hp:storage\.d2d\.cr[0-9a-f]{8}\.500110a[0-9a-f]{9}\.library1$`, `^$`,
	}
	want := map[string]names{
		"Nimble HF20": nimble, "Nimble HF40": nimble, "Nimble AF40": nimble, "Nimble AF80": nimble,
		"Alletra 6010": nimble, "Alletra 6030": nimble,
		"3PAR 8200": par("1", "2"), "3PAR 8440": par("1", "2"), "3PAR 9450": par("3", "4"),
		"Alletra MP B10000": par("3", "4"), "Alletra MP X10000": {`^$`, "", `^$`, `^$`},
		"StoreOnce 3660": storeOnce, "StoreOnce 5260": storeOnce,
	}
	require.Len(t, want, len(hpeStorageModels))
	for model, form := range want {
		t.Run(model, func(t *testing.T) {
			nodes := map[string]bool{}
			for _, s := range arrays(t, model) {
				require.Regexp(t, form.wwn, s.WWN)
				require.Regexp(t, form.iqn, s.IQN)
				require.Regexp(t, form.naa, s.NAA)
				if form.wwpn == "" {
					require.Empty(t, s.WWPN)
					continue
				}
				require.Contains(t, []int{2, 4}, len(s.WWPN))
				nodes[s.WWN] = true
				ports := map[string]bool{}
				for _, p := range s.WWPN {
					require.Regexp(t, form.wwpn, p)
					require.False(t, ports[p], "%s is there twice", p)
					ports[p] = true
					if m := regexp.MustCompile(form.wwn).FindStringSubmatch(s.WWN); !strings.HasPrefix(model, "StoreOnce") {
						require.Contains(t, p, m[1], "the ports are of the node")
					}
				}
			}
			if form.wwpn != "" {
				assert.Len(t, nodes, 200, "each array has a name of its own")
			}
		})
	}
}

// The name that HPE's documentation has for the port, or else the label beside it.
func TestArrayManagementPorts(t *testing.T) {
	want := map[string]string{
		"Nimble HF20": "eth0a", "Nimble HF40": "eth0a", "Nimble AF40": "eth0a", "Nimble AF80": "eth0a",
		"Alletra 6010": "eth0a", "Alletra 6030": "eth0a",
		"3PAR 8200": "eth0", "3PAR 8440": "eth0", "3PAR 9450": "MGMT",
		"Alletra MP B10000": "Admin", "Alletra MP X10000": "Admin",
		"StoreOnce 3660": "eno1", "StoreOnce 5260": "eno1",
	}
	require.Len(t, want, len(hpeStorageModels))
	for model, port := range want {
		assert.Equal(t, port, arrays(t, model)[0].ManagementInterface.Name, model)
	}
}

// In a Nimble and an Alletra 6000 one controller stands by. In a 3PAR and a B10000 both are
// active. An X10000 has at least three nodes, which share all drives, and a StoreOnce is one server.
func TestArraysHaveTheControllersOfTheModel(t *testing.T) {
	for _, spec := range hpeStorageModels {
		want := []string{"ctrl-A active", "ctrl-B standby"}
		switch spec.model {
		case "3PAR 8200", "3PAR 8440", "3PAR 9450", "Alletra MP B10000":
			want = []string{"ctrl-A active", "ctrl-B active"}
		case "Alletra MP X10000":
			want = []string{"ctrl-A active", "ctrl-B active", "ctrl-C active"}
		case "StoreOnce 3660", "StoreOnce 5260":
			want = []string{"ctrl-A active"}
		}
		for _, s := range arrays(t, spec.model) {
			var got []string
			serials := map[string]bool{s.Serial: true}
			for _, c := range s.Controllers {
				got = append(got, c.ID+" "+c.Role)
				require.Regexp(t, "^HPE-[0-9A-F]{10}$", c.Serial)
				require.False(t, serials[c.Serial], "%s is there twice", c.Serial)
				serials[c.Serial] = true
			}
			require.Equal(t, want, got, spec.model)
		}
	}
}

// A seed gives the arrays that it gave before they had the drives their capacity takes.
// The hash is from then. It leaves out the addresses, since a machine gets another one when
// one before it has the same. It also leaves out what HPE's documentation has corrected since: the
// capacities, the drives beyond the first, the roles of the controllers, and the WWN, WWPN, IQN and NAA.
func TestArraysKeepTheirSeededIdentity(t *testing.T) {
	h := sha256.New()
	for seed := range int64(50) {
		seeds := NewSeedConfig()
		seeds.Shared = seed
		env, err := GenerateEnvironment(seeds, &EnvironmentOpts{StorageSystemCount: 10})
		require.NoError(t, err)
		require.Len(t, env.StorageSystems, 10)
		for _, s := range env.StorageSystems {
			m := s.ManagementInterface
			_, _ = fmt.Fprintln(h, s.Vendor, s.Model, s.Serial, m.SubnetID)
			_, _ = fmt.Fprintf(h, "%.6f %s\n", s.Capacity.DataReductionRatio, s.Controllers[0].Serial)
			if !strings.HasPrefix(s.Model, "StoreOnce") { // it had two controllers
				_, _ = fmt.Fprintln(h, s.Controllers[1].Serial)
			}
			for _, d := range s.Drives[:8] { // the smallest array has no more
				_, _ = fmt.Fprintln(h, d.Serial)
			}
		}
	}
	require.Equal(t, "ffbce6c2f349fcef4c862338653589256788e2a3fc8944f985b4a4193eb499e5", hex.EncodeToString(h.Sum(nil)))
}

// The two Alletra MP run systems of their own, not that of the Alletra 6000.
func TestAlletraMPRunsItsOwnSystem(t *testing.T) {
	for model, want := range map[string][]string{
		"Alletra 6010":      {"Array OS 6.0.0.900", "Array OS 6.1.2.400", "Array OS 6.1.2.502"},
		"Alletra MP B10000": {"ArcusOS 10.4.8", "ArcusOS 10.5.0", "ArcusOS 10.6.0"},
		"Alletra MP X10000": {"X10000 OS 1.2.0.0"},
	} {
		var got []string
		for _, s := range arrays(t, model) {
			got = append(got, s.OS.String())
			for _, c := range s.Controllers {
				require.Equal(t, s.OS.Version, c.FirmwareVersion)
			}
		}
		slices.Sort(got)
		assert.Equal(t, want, slices.Compact(got), model)
	}
}

// A seed gives the same capacities on every processor. This fails where the compiler
// fuses a multiplication and an addition, such as on arm64.
func TestCapacitiesAreTheSameEverywhere(t *testing.T) {
	r, h := rand.New(rand.NewSource(1)), sha256.New()
	for range 300 {
		_, _ = fmt.Fprintf(h, "%x\n", RandomStorageSystemIdentity(r).Capacity)
	}
	require.Equal(t, "e36e476ebdbbdcf223f74dfd97ec546c8d4d8d04bf44a521fd4476fa57dbe4e3", hex.EncodeToString(h.Sum(nil)))
}
