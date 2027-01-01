package datagen

import (
	"math/rand"
	"time"

	"go.uber.org/zap"
)

// IdentityType is a typed identifier for per-identity-type seed overrides.
// Use the exported constants below; callers passing an unrecognized value
// fall back to SeedConfig.Shared.
type IdentityType string

const (
	IdentitySystems      IdentityType = "systems"
	IdentityUsers        IdentityType = "users"
	IdentityGroups       IdentityType = "groups"
	IdentityServices     IdentityType = "services"
	IdentityApplications IdentityType = "applications"
	IdentityNetworks     IdentityType = "networks"
	IdentityDomains      IdentityType = "domains"

	IdentityStorageSystems IdentityType = "storage_systems"
	IdentityNetworkSystems IdentityType = "network_systems"
	IdentityMachineTypes   IdentityType = "machine_types"

	IdentityTime IdentityType = "time"

	IdentityPhysicalLocations IdentityType = "physical_locations"
	IdentitySecurity          IdentityType = "security"
	IdentityRelationships     IdentityType = "relationships"
	IdentityChangeEvents      IdentityType = "change_events"
	IdentityHardware          IdentityType = "hardware"
	IdentityFailures          IdentityType = "failures"
	IdentityTraffic           IdentityType = "traffic"
)

// SeedConfig controls deterministic generation across all identity types.
//
// Contract: a negative Shared (e.g. -1) means "randomize", and a negative seed of
// a type means "use Shared". 0 and positive values are used verbatim as
// deterministic seeds. Use NewSeedConfig to obtain a config whose fields default
// to -1, so that a run without any seed in its YAML/config is random. A bare
// &SeedConfig{} struct literal yields all zero values, which the contract
// interprets as deterministic seed 0 across the board.
type SeedConfig struct {
	// Shared seed for all identity types. <0 = randomize at Init.
	Shared int64

	// Per-identity-type overrides. <0 = fall back to Shared for that type.
	Systems      int64
	Users        int64
	Groups       int64
	Services     int64
	Applications int64
	Networks     int64
	Domains      int64

	// Appliance identity seeds. <0 = fall back to Shared.
	StorageSystems int64
	NetworkSystems int64

	// MachineTypes seeds object stores, backup appliances, hyperconverged
	// nodes, mainframes and edge gateways. <0 = fall back to Shared.
	MachineTypes int64
	// Time servers and machine clocks. <0 = fall back to Shared.
	Time int64
	// PhysicalLocations seeds where every machine sits. <0 = fall back to Shared.
	PhysicalLocations int64
	// Security seeds the accounts, credentials, certificates and access rights
	// that belong to users, machines and software. <0 = fall back to Shared.
	Security int64
	// Relationships seeds which machines depend on, talk to, replicate to and
	// back up to which. <0 = fall back to Shared.
	Relationships int64
	// ChangeEvents seeds what changes while Blitz runs, and when. <0 = fall back
	// to Shared.
	ChangeEvents int64
	// Hardware seeds what a machine of one model has and another has not, and which
	// power feed it is on. <0 = fall back to Shared.
	Hardware int64
	// Failures seeds what breaks while Blitz runs, and when. <0 = fall back to
	// Shared.
	Failures int64

	// Traffic seeds the connections between the machines. <0 = fall back to Shared.
	Traffic int64
}

// NewSeedConfig returns a SeedConfig with every field set to -1 so that an
// uninitialized configuration randomizes at Init. Callers that hydrate
// SeedConfig from YAML/viper should set the same -1 default per field.
func NewSeedConfig() *SeedConfig {
	return &SeedConfig{
		Shared:         -1,
		Systems:        -1,
		Users:          -1,
		Groups:         -1,
		Services:       -1,
		Applications:   -1,
		Networks:       -1,
		Domains:        -1,
		StorageSystems: -1,
		NetworkSystems: -1,
		MachineTypes:   -1,
		Time:           -1,

		PhysicalLocations: -1,
		Security:          -1,
		Relationships:     -1,
		ChangeEvents:      -1,
		Hardware:          -1,
		Failures:          -1,
		Traffic:           -1,
	}
}

// ResolveSeed returns the effective seed for a given identity type.
// A non-negative per-type override wins; negative overrides fall back to
// Shared. Init must be called first if Shared was negative, so callers always
// observe a non-negative Shared value.
func (s *SeedConfig) ResolveSeed(identityType IdentityType) int64 {
	var override int64 = -1
	switch identityType {
	case IdentitySystems:
		override = s.Systems
	case IdentityUsers:
		override = s.Users
	case IdentityGroups:
		override = s.Groups
	case IdentityServices:
		override = s.Services
	case IdentityApplications:
		override = s.Applications
	case IdentityNetworks:
		override = s.Networks
	case IdentityDomains:
		override = s.Domains
	case IdentityStorageSystems:
		override = s.StorageSystems
	case IdentityNetworkSystems:
		override = s.NetworkSystems
	case IdentityMachineTypes:
		override = s.MachineTypes
	case IdentityTime:
		override = s.Time
	case IdentityPhysicalLocations:
		override = s.PhysicalLocations
	case IdentitySecurity:
		override = s.Security
	case IdentityRelationships:
		override = s.Relationships
	case IdentityChangeEvents:
		override = s.ChangeEvents
	case IdentityHardware:
		override = s.Hardware
	case IdentityFailures:
		override = s.Failures
	case IdentityTraffic:
		override = s.Traffic
	}
	if override >= 0 {
		return override
	}
	return s.Shared
}

// Init generates a random Shared seed if Shared is negative and logs all
// effective seeds.
func (s *SeedConfig) Init(logger *zap.Logger) {
	if s.Shared < 0 {
		s.Shared = rand.New(rand.NewSource(time.Now().UnixNano())).Int63() // #nosec G404
	}

	logger.Info("datagen seeds initialized",
		zap.Int64("shared", s.Shared),
		zap.Int64("systems", s.ResolveSeed(IdentitySystems)),
		zap.Int64("users", s.ResolveSeed(IdentityUsers)),
		zap.Int64("groups", s.ResolveSeed(IdentityGroups)),
		zap.Int64("services", s.ResolveSeed(IdentityServices)),
		zap.Int64("applications", s.ResolveSeed(IdentityApplications)),
		zap.Int64("networks", s.ResolveSeed(IdentityNetworks)),
		zap.Int64("domains", s.ResolveSeed(IdentityDomains)),
		zap.Int64("storage_systems", s.ResolveSeed(IdentityStorageSystems)),
		zap.Int64("network_systems", s.ResolveSeed(IdentityNetworkSystems)),
		zap.Int64("machine_types", s.ResolveSeed(IdentityMachineTypes)),
		zap.Int64("time", s.ResolveSeed(IdentityTime)),
		zap.Int64("physical_locations", s.ResolveSeed(IdentityPhysicalLocations)),
		zap.Int64("security", s.ResolveSeed(IdentitySecurity)),
		zap.Int64("relationships", s.ResolveSeed(IdentityRelationships)),
		zap.Int64("change_events", s.ResolveSeed(IdentityChangeEvents)),
		zap.Int64("hardware", s.ResolveSeed(IdentityHardware)),
		zap.Int64("failures", s.ResolveSeed(IdentityFailures)),
		zap.Int64("traffic", s.ResolveSeed(IdentityTraffic)),
	)
}
