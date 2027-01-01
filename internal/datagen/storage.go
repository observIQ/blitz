package datagen

import (
	"fmt"
	"math"
	"math/rand"
	"regexp"
	"strings"
)

// StorageVendor identifies a storage-array manufacturer.
type StorageVendor string

const (
	StorageVendorHPE     StorageVendor = "hpe"
	StorageVendorNetApp  StorageVendor = "netapp"
	StorageVendorPure    StorageVendor = "pure"
	StorageVendorDellEMC StorageVendor = "dell-emc"
)

// StorageDrive is a physical drive in a storage array.
type StorageDrive struct {
	Slot       string // "shelf1-bay14"
	Type       string // "ssd", "nvme-ssd", "hdd"
	CapacityTB float64
	Model      string
	Serial     string
}

// StorageShelf is a drive shelf/enclosure holding a set of drives.
type StorageShelf struct {
	ID        string // "shelf-01"
	Model     string
	DriveBays int
	Drives    []StorageDrive
}

// StorageController is an array controller node.
type StorageController struct {
	ID              string // "ctrl-A"
	Serial          string
	Role            string // "active", "standby"
	FirmwareVersion string
}

// StorageCapacity models an array's capacity accounting. Effective capacity is
// usable capacity multiplied by the data-reduction ratio (dedup + compression).
type StorageCapacity struct {
	RawCapacityTB       float64
	UsableCapacityTB    float64
	EffectiveCapacityTB float64
	DataReductionRatio  float64
}

// StorageSystemIdentity is a first-class storage-array machine in the simulated
// environment: a vendor/model/serial box running an embedded ApplianceOS, with
// storage-fabric identifiers, a capacity model, and hardware inventory.
type StorageSystemIdentity struct {
	Vendor StorageVendor
	Model  string
	Serial string
	OS     *ApplianceOS

	// Storage-fabric identifiers. Each is empty if the model has none.
	WWN  string   // node World Wide Name (8-byte colon hex)
	IQN  string   // iSCSI Qualified Name
	WWPN []string // per-port Fibre Channel World Wide Port Names
	NAA  string   // NAA type-6 identifier for the array's volume namespace

	Capacity StorageCapacity

	Controllers []StorageController
	Shelves     []StorageShelf
	Drives      []StorageDrive

	AdminUserRef        *UserIdentity
	ManagementInterface *NetworkInterface

	// Clock is how the array keeps time (populated by environment generation).
	Clock *MachineClock
	// Location is where the array is (populated by environment generation).
	Location *PhysicalLocation
	// Hardware is what the array is built from (populated by environment
	// generation).
	Hardware *Hardware
}

// storageModelSpec describes a concrete storage model: its vendor, the OS
// family it runs, its management port, its controllers, its names on the storage network, and
// the drives it is sold with.
type storageModelSpec struct {
	vendor     StorageVendor
	model      string
	osFamily   ApplianceOSFamily
	management string
	nodes      storageNodes
	names      func(*StorageSystemIdentity)
	drives     storageDrives
}

// storageNodes is which controllers an array has.
type storageNodes int

const (
	standbyPair storageNodes = iota // an active and a standby one
	activePair                      // both serve every volume
	oneNode                         // the appliance is a single server
	threeNodes                      // all active, the fewest that an X10000 is sold with
)

// storageDrives are the drives that count as raw capacity. An array has one size of them.
type storageDrives struct {
	kind  string
	sizes []float64 // TB
	// least is the smallest number of drives, and the array grows by pack at a time.
	least, pack int
	// own is how many fit into the array itself, and shelf how many into each shelfModel.
	// The most enclosures, the array itself included if own is not 0, are maxEnclosures.
	own, shelf, maxEnclosures int
	shelfModel                string
	minEnclosures             int              // 0 for one
	shelfPack                 int              // by which a shelf grows, 0 for the same as the array
	maxRawTB                  float64          // 0 for what the bays hold
	published                 []usableCapacity // smallest first, empty if HPE publishes none
}

// usableCapacity is a usable capacity that HPE publishes, with the raw one it is for.
type usableCapacity struct{ rawTB, usableTB float64 }

// hpeStorageModels is the first vendor pool: HPE Nimble, 3PAR, Alletra, and StoreOnce
// models. The drives are from HPE's QuickSpecs, documents a00008274enw (HF), a00008273enw
// (AF), c04607918 (3PAR 8000), a00005876enw (3PAR 9000), a50002567enw (Alletra 6000),
// a50006985enw (B10000), a50009215enw (X10000) and c04328820 (StoreOnce). Where HPE gives a
// limit for four controller nodes, this has half of it, since such an array here has two.
//
// The usable capacities are from there too. For the two Alletra MP, HPE publishes effective ones
// with the reduction it assumes, 4:1 for the B10000 and 2:1 for the X10000.
//
// That one controller of a Nimble and of an Alletra 6000 stands by is in HPE's hardware guides
// sd00006088en_us and sd00006089en_us. The QuickSpecs call the B10000 all-active. HPE's 3PAR
// brochure says that each volume is "active on every controller in the system".
//
// The management ports have the name that HPE's documentation uses. For the 3PAR 9450 and
// the Alletra MP, it has only the label beside the port.
var hpeStorageModels = []storageModelSpec{
	{StorageVendorHPE, "Nimble HF20", FamilyNimbleOS, "eth0a", standbyPair, nimbleNames, storageDrives{kind: "hdd", sizes: []float64{1, 2, 4, 6, 10},
		least: 21, pack: 21, own: 21, shelf: 21, maxEnclosures: 7, shelfModel: "Nimble ES3", maxRawTB: 210, published: []usableCapacity{{210, 169}}}},
	{StorageVendorHPE, "Nimble HF40", FamilyNimbleOS, "eth0a", standbyPair, nimbleNames, storageDrives{kind: "hdd", sizes: []float64{1, 2, 4, 6, 10, 14},
		least: 21, pack: 21, own: 21, shelf: 21, maxEnclosures: 7, shelfModel: "Nimble ES3", maxRawTB: 504, published: []usableCapacity{{504, 406}}}},
	{StorageVendorHPE, "Nimble AF40", FamilyNimbleOS, "eth0a", standbyPair, nimbleNames, storageDrives{kind: "ssd", sizes: []float64{0.48, 0.96, 1.92, 3.84, 7.68},
		least: 24, pack: 24, own: 48, shelf: 48, maxEnclosures: 2, shelfModel: "Nimble AFS3", maxRawTB: 184.32, published: []usableCapacity{{184.32, 136}}}},
	{StorageVendorHPE, "Nimble AF80", FamilyNimbleOS, "eth0a", standbyPair, nimbleNames, storageDrives{kind: "ssd", sizes: []float64{0.96, 1.92, 3.84, 7.68},
		least: 24, pack: 24, own: 48, shelf: 48, maxEnclosures: 3, shelfModel: "Nimble AFS3", published: []usableCapacity{{1105.92, 815}}}},
	{StorageVendorHPE, "3PAR 8200", Family3PAROS, "eth0", activePair, namesOf3PAR(1, 2), storageDrives{kind: "hdd", sizes: []float64{1.2, 1.8},
		least: 8, pack: 2, own: 24, shelf: 24, maxEnclosures: 10, shelfModel: "3PAR StoreServ 8000 SFF SAS Drive Enclosure"}},
	{StorageVendorHPE, "3PAR 8440", Family3PAROS, "eth0", activePair, namesOf3PAR(1, 2), storageDrives{kind: "ssd", sizes: []float64{1.92, 3.84, 7.68, 15.36},
		least: 8, pack: 2, own: 24, shelf: 24, maxEnclosures: 10, shelfModel: "3PAR StoreServ 8000 SFF SAS Drive Enclosure", maxRawTB: 1842.2}},
	{StorageVendorHPE, "3PAR 9450", Family3PAROS, "MGMT", activePair, namesOf3PAR(3, 4), storageDrives{kind: "ssd", sizes: []float64{1.92, 3.84, 7.68, 15.36},
		least: 8, pack: 2, shelf: 24, minEnclosures: 2, maxEnclosures: 12, shelfModel: "3PAR 9000 SFF SAS Drive Enclosure", maxRawTB: 3298.5}},
	{StorageVendorHPE, "Alletra 6010", FamilyAlletraOS, "eth0a", standbyPair, nimbleNames, storageDrives{kind: "nvme-ssd", sizes: []float64{1.92, 3.84},
		least: 12, pack: 12, own: 24, shelf: 24, shelfPack: 24, maxEnclosures: 2, shelfModel: "Alletra 2140", maxRawTB: 92.16, published: []usableCapacity{{23.04, 12}, {92.16, 66}}}},
	{StorageVendorHPE, "Alletra 6030", FamilyAlletraOS, "eth0a", standbyPair, nimbleNames, storageDrives{kind: "nvme-ssd", sizes: []float64{1.92, 3.84, 7.68},
		least: 12, pack: 12, own: 24, shelf: 24, shelfPack: 24, maxEnclosures: 3, shelfModel: "Alletra 2140", maxRawTB: 184.32, published: []usableCapacity{{23.04, 12}, {184.32, 135}}}},
	{StorageVendorHPE, "Alletra MP B10000", FamilyArcusOS, "Admin", activePair, namesOf3PAR(3, 4), storageDrives{kind: "nvme-ssd", sizes: []float64{1.92, 3.84, 7.68, 15.36, 30.72},
		least: 8, pack: 2, own: 24, shelf: 24, maxEnclosures: 3, shelfModel: "Alletra Storage MP 10001 NVMe Expansion Shelf",
		published: []usableCapacity{{737.28, 1993.5 / 4}, {2211.84, 6165.6 / 4}}}},
	// The QuickSpecs name both 8 and 16 as the most shelves.
	{StorageVendorHPE, "Alletra MP X10000", FamilyX10000OS, "Admin", threeNodes, noNames, storageDrives{kind: "nvme-ssd", sizes: []float64{3.84, 7.68, 15.36, 30.72, 61.44},
		least: 24, pack: 24, shelf: 24, maxEnclosures: 8, shelfModel: "Alletra MP X10000 JBOF Storage Shelf",
		published: []usableCapacity{{1474.56, 2194.14 / 2}}}},
	{StorageVendorHPE, "StoreOnce 3660", FamilyStoreOnceOS, "eno1", oneNode, storeOnceNames, storageDrives{kind: "hdd", sizes: []float64{8},
		least: 10, pack: 12, own: 10, shelf: 12, maxEnclosures: 3, shelfModel: "Primera 600 LFF Storage Enclosure",
		published: []usableCapacity{{80, 56}, {176, 128}, {272, 200}}}},
	{StorageVendorHPE, "StoreOnce 5260", FamilyStoreOnceOS, "eno1", oneNode, storeOnceNames, storageDrives{kind: "hdd", sizes: []float64{16},
		least: 12, pack: 12, shelf: 12, maxEnclosures: 4, shelfModel: "Primera 600 LFF Storage Enclosure",
		published: []usableCapacity{{192, 144}, {384, 288}, {576, 432}, {768, 576}}}},
}

// Storage-fabric identifier formats. WWN/WWPN are 8-byte colon-separated hex;
// NAA is a type-6 (32-hex) name; IQN follows RFC 3720's iqn.YYYY-MM.domain:id.
var (
	storageWWNRE = regexp.MustCompile(`^([0-9a-f]{2}:){7}[0-9a-f]{2}$`)
	storageNAARE = regexp.MustCompile(`^naa\.6[0-9a-f]{31}$`)
	storageIQNRE = regexp.MustCompile(`^iqn\.\d{4}-\d{2}\.[a-z0-9.-]+:.+$`)
)

// maxDataReduction caps the plausible effective/usable capacity multiplier used
// by Validate; real dedup+compression rarely exceeds this.
const maxDataReduction = 10.0

// randomWWNLike returns an 8-byte colon-hex name with a fixed leading byte
// (0x50 for a node WWN, 0x20 for an FC port WWPN). The model then gives it its own form.
func randomWWNLike(r *rand.Rand, first byte) string {
	b := make([]byte, 8)
	for i := range b {
		b[i] = byte(r.Intn(256)) // #nosec G404,G115 -- bounded to 0..255
	}
	b[0] = first
	return fmt.Sprintf("%02x:%02x:%02x:%02x:%02x:%02x:%02x:%02x",
		b[0], b[1], b[2], b[3], b[4], b[5], b[6], b[7])
}

// randomNAA returns an NAA type-6 identifier: "naa.6" + 31 hex nibbles.
func randomNAA(r *rand.Rand) string {
	const hexch = "0123456789abcdef"
	var sb strings.Builder
	sb.WriteString("naa.6")
	for i := 0; i < 31; i++ {
		sb.WriteByte(hexch[r.Intn(16)]) // #nosec G404
	}
	return sb.String()
}

// storageSerial returns a vendor-prefixed uppercase serial, e.g. "HPE-1A2B3C4D5E".
func storageSerial(r *rand.Rand, vendor StorageVendor) string {
	return fmt.Sprintf("%s-%s", strings.ToUpper(string(vendor)), strings.ToUpper(randomHex(r, 5)))
}

// The functions below give an array the names that its family has on the storage network, made
// from the random ones that it has before.

// nimbleNames is for the Nimble and the Alletra 6000. The WWN and WWPN are as in HPE's Array OS
// command reference sd00005322en_us, under fc --regenerate_wwn, and the target of a group is as
// in HPE's nimble-python-sdk. A volume has an EUI-64 and no NAA: HPE's common-host-libs shows its
// SCSI ID with the type 2.
func nimbleNames(s *StorageSystemIdentity) {
	node := "56:c9:ce:90:" + s.WWN[15:]
	s.WWN = node + ":00"
	for i := range s.WWPN {
		s.WWPN[i] = fmt.Sprintf("%s:%02x", node, i+1)
	}
	s.IQN = fmt.Sprintf("iqn.2007-11.com.nimblestorage:group-%s-g%s", strings.ToLower(s.Serial), s.NAA[len("naa.6"):][:16])
	s.NAA = ""
}

// namesOf3PAR is for the 3PAR and for the B10000, which has kept its names. A port has its node,
// slot and port number in its name, and the system ID is at the end of every name. See showport
// in the command references sd00005325en_us (3PAR) and sd00002409en_us (B10000), c04204251 for
// the IQN, and sd00002428en_us for a volume. The NAA here is that of volume 1.
//
// The slots are those of the Fibre Channel and the iSCSI ports. For the 9450 and the B10000 they
// are as in those references. For the 8000 no document of HPE was found: they are those of its
// predecessor, the 7000.
func namesOf3PAR(fcSlot, iscsiSlot int) func(*StorageSystemIdentity) {
	return func(s *StorageSystemIdentity) {
		system := s.WWN[15:]
		s.WWN = "2f:f7:00:02:ac:" + system
		for i := range s.WWPN {
			s.WWPN[i] = fmt.Sprintf("2%d:%d%d:00:02:ac:%s", i%2, fcSlot, i/2+1, system)
		}
		system = strings.ReplaceAll(system, ":", "")
		s.IQN = fmt.Sprintf("iqn.2000-05.com.3pardata:20%d10002ac%s", iscsiSlot, system)
		s.NAA = fmt.Sprintf("naa.60002ac%017x00%s", 1, system)
	}
}

// storeOnceNames is for the StoreOnce, whose virtual tape libraries have these names. They are
// as in HPE's guide sd00003761en_us. It has no volumes, and so no NAA.
func storeOnceNames(s *StorageSystemIdentity) {
	device := func(wwn string) string { return "50:01:10:a" + wwn[10:] }
	s.WWN = device(s.WWN)
	for i, p := range s.WWPN {
		s.WWPN[i] = device(p)
	}
	s.IQN = fmt.Sprintf("iqn.1986-03.com.hp:storage.d2d.cr%s.%s.library1",
		s.NAA[len("naa.6"):][:8], strings.ReplaceAll(s.WWN, ":", ""))
	s.NAA = ""
}

// noNames is for the X10000, which has only Ethernet and serves objects and files.
func noNames(s *StorageSystemIdentity) {
	s.WWN, s.IQN, s.WWPN, s.NAA = "", "", nil, ""
}

// Validate reports whether the StorageSystemIdentity is well-formed: a
// family-coherent OS vendor, WWN/IQN/NAA/WWPN that are well-formed if it has them,
// and a sane capacity model. Returns an error rather than panicking, per the datagen error-return
// convention.
func (s *StorageSystemIdentity) Validate() error {
	if s.Vendor == "" {
		return fmt.Errorf("storage system vendor must not be empty")
	}
	if s.Model == "" {
		return fmt.Errorf("storage system model must not be empty")
	}
	if s.Serial == "" {
		return fmt.Errorf("storage system serial must not be empty")
	}
	if s.OS == nil {
		return fmt.Errorf("storage system %q has nil OS", s.Model)
	}
	if err := s.OS.Validate(); err != nil {
		return fmt.Errorf("storage system %q OS: %w", s.Model, err)
	}
	if s.WWN != "" && !storageWWNRE.MatchString(s.WWN) {
		return fmt.Errorf("storage system %q has malformed WWN %q", s.Model, s.WWN)
	}
	if s.NAA != "" && !storageNAARE.MatchString(s.NAA) {
		return fmt.Errorf("storage system %q has malformed NAA %q", s.Model, s.NAA)
	}
	if s.IQN != "" && !storageIQNRE.MatchString(s.IQN) {
		return fmt.Errorf("storage system %q has malformed IQN %q", s.Model, s.IQN)
	}
	for _, p := range s.WWPN {
		if !storageWWNRE.MatchString(p) {
			return fmt.Errorf("storage system %q has malformed WWPN %q", s.Model, p)
		}
	}
	c := s.Capacity
	if c.RawCapacityTB <= 0 || c.UsableCapacityTB <= 0 {
		return fmt.Errorf("storage system %q has non-positive capacity", s.Model)
	}
	if c.UsableCapacityTB > c.RawCapacityTB {
		return fmt.Errorf("storage system %q usable %.1fTB exceeds raw %.1fTB", s.Model, c.UsableCapacityTB, c.RawCapacityTB)
	}
	if c.EffectiveCapacityTB < c.UsableCapacityTB {
		return fmt.Errorf("storage system %q effective %.1fTB below usable %.1fTB", s.Model, c.EffectiveCapacityTB, c.UsableCapacityTB)
	}
	if c.DataReductionRatio < 1 {
		return fmt.Errorf("storage system %q data reduction ratio %.2f is below 1", s.Model, c.DataReductionRatio)
	}
	if c.EffectiveCapacityTB > c.UsableCapacityTB*maxDataReduction {
		return fmt.Errorf("storage system %q effective %.1fTB implies reduction above %.0fx", s.Model, c.EffectiveCapacityTB, maxDataReduction)
	}
	return nil
}

// enclosures returns how many drives are in each enclosure of an array with n of them, or
// nil if HPE does not sell that. They are spread as evenly as the packs allow over as few
// enclosures as hold them. HPE advises to spread them for the 3PAR and the B10000.
func (d storageDrives) enclosures(n int) []int {
	bays := func(i int) int {
		if i == 0 && d.own > 0 {
			return d.own
		}
		return d.shelf
	}
	count, room := 0, 0
	for room < n || count < d.minEnclosures {
		room += bays(count)
		count++
	}
	if count > d.maxEnclosures {
		return nil
	}
	out := make([]int, count)
	for i := range out {
		left := count - i
		packs := (n + left*d.pack - 1) / (left * d.pack) // the even share, rounded up
		out[i] = min(packs*d.pack, bays(i))
		if i > 0 && d.shelfPack > 0 && out[i]%d.shelfPack != 0 {
			return nil
		}
		n -= out[i]
	}
	return out
}

// draw picks a size of drive, and how many of them are in each enclosure.
func (d storageDrives) draw(r *rand.Rand) (driveTB float64, enclosures []int) {
	driveTB = d.sizes[r.Intn(len(d.sizes))] // #nosec G404
	var sold [][]int
	for n := d.least; n <= d.own+d.maxEnclosures*d.shelf; n += d.pack {
		if d.maxRawTB > 0 && float64(n)*driveTB > d.maxRawTB+1e-9 { // a product can be just above
			break
		}
		if e := d.enclosures(n); e != nil {
			sold = append(sold, e)
		}
	}
	return driveTB, sold[r.Intn(len(sold))] // #nosec G404
}

// usable returns what is left of a raw capacity after redundancy and spares.
//
// Products are converted before they are added to something: fused, which some architectures
// do, they would round in another way.
func (d storageDrives) usable(raw, driveTB float64) float64 {
	// For the 3PAR, HPE only has rules. The default is RAID 6 in sets of 6+2, and the spares are
	// "roughly 2.5% with minimums", see createcpg and setsys in HPE's sd00005325en_us. How much
	// the least is depends on the drive magazine, see c04204225, and is at least a drive.
	if len(d.published) == 0 {
		spare := max(driveTB, float64(raw*0.025))
		return (raw - spare) * 0.75
	}
	// Below the first published capacity and above the last, the share is the same as there.
	// In between they are joined by straight lines, since HPE publishes nothing for that.
	from := usableCapacity{}
	for _, to := range d.published {
		if math.Abs(raw-to.rawTB) < 1e-9 {
			return to.usableTB
		}
		if raw < to.rawTB {
			part := float64((raw-from.rawTB)*(to.usableTB-from.usableTB)) / (to.rawTB - from.rawTB)
			return from.usableTB + part
		}
		from = to
	}
	return raw * from.usableTB / from.rawTB
}

// generateStorageSystem builds a StorageSystemIdentity for a specific model
// spec with deterministic output for a given RNG state.
func generateStorageSystem(r *rand.Rand, spec storageModelSpec) *StorageSystemIdentity {
	os := GenerateApplianceOS(r, spec.osFamily)
	serial := storageSerial(r, spec.vendor)

	// The drives are drawn from serialRNG. r still draws what it did when every array had 12
	// to 24 drives and two controllers, used or not, so a seed keeps giving the same arrays.
	d := spec.drives
	own := serialRNG("drives/" + serial)
	driveTB, enclosures := d.draw(own)
	nDrives := 0
	for _, n := range enclosures {
		nDrives += n
	}

	_, _ = r.Float64(), r.Float64() // #nosec G404 -- the capacities were drawn here
	raw := float64(nDrives) * driveTB
	usable := d.usable(raw, driveTB)
	reduction := 2.0 + float64(r.Float64()*6.0) // #nosec G404
	effective := usable * reduction

	controllers := []StorageController{
		{ID: "ctrl-A", Serial: storageSerial(r, spec.vendor), Role: "active", FirmwareVersion: os.Version},
		{ID: "ctrl-B", Serial: storageSerial(r, spec.vendor), Role: "standby", FirmwareVersion: os.Version},
	}
	switch spec.nodes {
	case activePair:
		controllers[1].Role = "active"
	case oneNode:
		controllers = controllers[:1:1]
	case threeNodes:
		controllers[1].Role = "active"
		third := storageSerial(serialRNG("controllers/"+serial), spec.vendor)
		controllers = append(controllers, StorageController{ID: "ctrl-C", Serial: third, Role: "active", FirmwareVersion: os.Version})
	}

	// The first drives have the serials from r, which also draws the size and number of old.
	oldSizes := 3
	if d.kind == "hdd" {
		oldSizes = 4
	}
	_ = r.Intn(oldSizes) // #nosec G404
	serials := make([]string, randRange(r, 12, 24), max(24, nDrives))
	for i := range serials {
		serials[i] = storageSerial(r, spec.vendor)
	}
	for len(serials) < nDrives {
		serials = append(serials, storageSerial(own, spec.vendor))
	}

	// The first shelf is the array itself, if it has bays of its own.
	drives := make([]StorageDrive, 0, nDrives)
	shelves := make([]StorageShelf, len(enclosures))
	for i, n := range enclosures {
		first := len(drives)
		for bay := range n {
			drives = append(drives, StorageDrive{
				Slot:       fmt.Sprintf("shelf%d-bay%02d", i+1, bay+1),
				Type:       d.kind,
				CapacityTB: driveTB,
				Model:      fmt.Sprintf("%s %.2fTB %s", strings.ToUpper(string(spec.vendor)), driveTB, strings.ToUpper(d.kind)),
				Serial:     serials[len(drives)],
			})
		}
		shelves[i] = StorageShelf{ID: fmt.Sprintf("shelf-%02d", i+1), Model: d.shelfModel, DriveBays: d.shelf, Drives: drives[first:len(drives):len(drives)]}
		if i == 0 && d.own > 0 {
			shelves[i].Model, shelves[i].DriveBays = spec.model, d.own
		}
	}

	// FC ports: 2 or 4 WWPNs.
	nPorts := 2 * randRange(r, 1, 2)
	wwpn := make([]string, nPorts)
	for i := range wwpn {
		wwpn[i] = randomWWNLike(r, 0x20)
	}

	s := &StorageSystemIdentity{
		Vendor: spec.vendor,
		Model:  spec.model,
		Serial: serial,
		OS:     &os,
		WWN:    randomWWNLike(r, 0x50),
		WWPN:   wwpn,
		NAA:    randomNAA(r),
		Capacity: StorageCapacity{
			RawCapacityTB:       raw,
			UsableCapacityTB:    usable,
			EffectiveCapacityTB: effective,
			DataReductionRatio:  reduction,
		},
		Controllers: controllers,
		Shelves:     shelves,
		Drives:      drives,
		ManagementInterface: &NetworkInterface{
			Name:       spec.management,
			IPv4:       RandomPrivateIPv4(r),
			MACAddress: RandomMAC(r),
		},
	}
	spec.names(s)
	return s
}

// RandomStorageSystemIdentity returns a storage array drawn at random from the
// built-in vendor pools (currently HPE).
func RandomStorageSystemIdentity(r *rand.Rand) *StorageSystemIdentity {
	spec := hpeStorageModels[r.Intn(len(hpeStorageModels))] // #nosec G404
	return generateStorageSystem(r, spec)
}
