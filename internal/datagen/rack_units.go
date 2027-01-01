package datagen

import "math"

// mount is how a model is installed.
type mount int

const (
	inRack    mount = iota // in any rack of its pool
	topOfRack              // a switch above the servers it connects
	inCloset               // an access switch, near the desks it connects
)

// modelMounts is the height of each model that goes in a rack, in rack units,
// and how it is installed. A model that comes as several enclosures counts all
// of them. Mainframes are not here, because they are frames of their own, nor
// are edge gateways, which go on a DIN rail or a wall. A new model needs an
// entry.
var modelMounts = map[string]struct {
	units int
	mount mount
}{
	// Storage arrays: without their shelves. See arrayUnits for those.
	"Nimble HF20":       {4, inRack},
	"Nimble HF40":       {4, inRack},
	"Nimble AF40":       {4, inRack},
	"Nimble AF80":       {4, inRack},
	"3PAR 8200":         {2, inRack},
	"3PAR 8440":         {2, inRack}, // two controllers
	"3PAR 9450":         {8, inRack},
	"Alletra 6010":      {4, inRack},
	"Alletra 6030":      {4, inRack},
	"Alletra MP B10000": {2, inRack},
	"Alletra MP X10000": {4, inRack}, // two chassis for its three controllers
	"StoreOnce 3660":    {2, inRack},
	"StoreOnce 5260":    {2, inRack},

	"Catalyst 9300-48P":    {1, inCloset},
	"Catalyst 9500-48Y4C":  {1, inRack},
	"Nexus 9336C-FX2":      {1, inRack},
	"Catalyst 9800-40 WLC": {1, inRack},
	"DCS-7050SX3-48YC8":    {1, topOfRack},
	"DCS-7280SR3-48YC8":    {1, topOfRack},
	"EX4300-48T":           {1, topOfRack},
	"SRX1500":              {1, inRack},
	"MX240":                {5, inRack},
	"BIG-IP i5800":         {1, inRack},
	"PA-3220":              {2, inRack},
	"FortiGate 100F":       {1, inRack},

	"Slicestor 2212A": {2, inRack}, // one node

	// Hyperconverged nodes.
	"HX220C-M5SX":   {1, inRack},
	"HX240C-M5SX":   {2, inRack},
	"HXAF240C-M5SX": {2, inRack},

	// Backup appliances: the server. See backupUnits for the drives.
	"DXi4800":     {2, inRack},
	"DXi9000":     {2, inRack},
	"DXi T10-60":  {1, inRack},
	"DXi T10-120": {1, inRack},
	"DXi T10-240": {1, inRack},
	"DXi T10-480": {1, inRack},
}

// shelfUnits is the height of each drive shelf that an array can have.
var shelfUnits = map[string]int{
	"Nimble ES3":   4,
	"Nimble AFS3":  4,
	"Alletra 2140": 4,
	"3PAR StoreServ 8000 SFF SAS Drive Enclosure":   2,
	"3PAR 9000 SFF SAS Drive Enclosure":             2,
	"Alletra Storage MP 10001 NVMe Expansion Shelf": 2,
	"Alletra MP X10000 JBOF Storage Shelf":          2,
	"Primera 600 LFF Storage Enclosure":             2,
}

// arrayUnits returns the height of a storage array with its shelves. The one that is the
// array itself has the array's model, so it is not in shelfUnits.
func arrayUnits(s *StorageSystemIdentity) int {
	units := modelMounts[s.Model].units
	for _, shelf := range s.Shelves {
		units += shelfUnits[shelf.Model]
	}
	return units
}

// backupUnits returns the height of a backup appliance with the drives its
// capacity needs. The DXi4800 server holds the first 27 TB, and each expansion
// module 72 TB more. The DXi9000 keeps its drives in modules of 102 TB. Both
// kinds of module are 2 units high.
func backupUnits(model string, usableTB float64) int {
	units := modelMounts[model].units
	switch model {
	case "DXi4800":
		units += 2 * int(math.Ceil(max(0, usableTB-27)/72))
	case "DXi9000":
		units += 2 * int(math.Ceil(usableTB/102))
	}
	return units
}

// serverUnits is the height of the servers of each architecture. A system does
// not name its hardware, so these are the heights of current rack servers: the
// PowerEdge R660 and R760, the ProLiant RL300 Gen11 and the Power S1022.
var serverUnits = map[Arch][]int{
	ArchAMD64: {1, 2},
	ArchARM64: {1},
	ArchPPC64: {2},
}
