// Package config contains the top level configuration structures and logic
package config

import (
	"fmt"

	"github.com/observiq/blitz/internal/datagen"
	"go.uber.org/zap"
)

// EnvironmentConfig configures the simulated datagen.Environment that
// generators draw their host identities from. The block is optional; an
// omitted environment yields a randomized default Environment.
type EnvironmentConfig struct {
	// DomainName is the AD/DNS domain for the environment. Empty = datagen default.
	DomainName string `yaml:"domain_name,omitempty" mapstructure:"domain_name,omitempty"`
	// SeedConfig controls per-identity-type determinism.
	SeedConfig EnvironmentSeedConfig `yaml:"seed_config,omitempty" mapstructure:"seed_config,omitempty"`
	// Counts controls how many of each identity type are generated.
	Counts EnvironmentCounts `yaml:"counts,omitempty" mapstructure:"counts,omitempty"`
}

// EnvironmentSeedConfig mirrors datagen.SeedConfig as optional YAML keys. An
// omitted (nil) or negative field takes the shared seed, which is random when it is itself
// omitted or negative. Any other value, 0 included, is a deterministic seed, per the
// datagen seed contract.
type EnvironmentSeedConfig struct {
	Shared         *int64 `yaml:"shared,omitempty" mapstructure:"shared,omitempty"`
	Systems        *int64 `yaml:"systems,omitempty" mapstructure:"systems,omitempty"`
	Users          *int64 `yaml:"users,omitempty" mapstructure:"users,omitempty"`
	Groups         *int64 `yaml:"groups,omitempty" mapstructure:"groups,omitempty"`
	Services       *int64 `yaml:"services,omitempty" mapstructure:"services,omitempty"`
	Applications   *int64 `yaml:"applications,omitempty" mapstructure:"applications,omitempty"`
	Networks       *int64 `yaml:"networks,omitempty" mapstructure:"networks,omitempty"`
	Domains        *int64 `yaml:"domains,omitempty" mapstructure:"domains,omitempty"`
	StorageSystems *int64 `yaml:"storage_systems,omitempty" mapstructure:"storage_systems,omitempty"`
	NetworkSystems *int64 `yaml:"network_systems,omitempty" mapstructure:"network_systems,omitempty"`
	MachineTypes   *int64 `yaml:"machine_types,omitempty" mapstructure:"machine_types,omitempty"`
	Time           *int64 `yaml:"time,omitempty" mapstructure:"time,omitempty"`

	PhysicalLocations *int64 `yaml:"physical_locations,omitempty" mapstructure:"physical_locations,omitempty"`
	Security          *int64 `yaml:"security,omitempty" mapstructure:"security,omitempty"`
	Relationships     *int64 `yaml:"relationships,omitempty" mapstructure:"relationships,omitempty"`
}

// EnvironmentCounts mirrors the count fields of datagen.EnvironmentOpts. A zero
// (omitted) count uses the datagen package default for that type.
type EnvironmentCounts struct {
	Systems          int `yaml:"systems,omitempty" mapstructure:"systems,omitempty"`
	Users            int `yaml:"users,omitempty" mapstructure:"users,omitempty"`
	Groups           int `yaml:"groups,omitempty" mapstructure:"groups,omitempty"`
	Networks         int `yaml:"networks,omitempty" mapstructure:"networks,omitempty"`
	StorageSystems   int `yaml:"storage_systems,omitempty" mapstructure:"storage_systems,omitempty"`
	NetworkSystems   int `yaml:"network_systems,omitempty" mapstructure:"network_systems,omitempty"`
	ObjectStores     int `yaml:"object_stores,omitempty" mapstructure:"object_stores,omitempty"`
	BackupAppliances int `yaml:"backup_appliances,omitempty" mapstructure:"backup_appliances,omitempty"`
	HCINodes         int `yaml:"hci_nodes,omitempty" mapstructure:"hci_nodes,omitempty"`
	Mainframes       int `yaml:"mainframes,omitempty" mapstructure:"mainframes,omitempty"`
	EdgeGateways     int `yaml:"edge_gateways,omitempty" mapstructure:"edge_gateways,omitempty"`
	DomainAdmins     int `yaml:"domain_admins,omitempty" mapstructure:"domain_admins,omitempty"`
}

// Validate checks the environment configuration: counts must not be negative,
// there must be SIDs for the users and addresses for the networks, and the hyperconverged
// nodes must be enough for a cluster.
func (e EnvironmentConfig) Validate() error {
	counts := map[string]int{
		"systems":           e.Counts.Systems,
		"users":             e.Counts.Users,
		"groups":            e.Counts.Groups,
		"networks":          e.Counts.Networks,
		"storage_systems":   e.Counts.StorageSystems,
		"network_systems":   e.Counts.NetworkSystems,
		"object_stores":     e.Counts.ObjectStores,
		"backup_appliances": e.Counts.BackupAppliances,
		"hci_nodes":         e.Counts.HCINodes,
		"mainframes":        e.Counts.Mainframes,
		"edge_gateways":     e.Counts.EdgeGateways,
		"domain_admins":     e.Counts.DomainAdmins,
	}
	for name, v := range counts {
		if v < 0 {
			return fmt.Errorf("environment count %q must not be negative, got %d", name, v)
		}
	}
	if n := e.Counts.Users; n > datagen.MaxUsers() {
		return fmt.Errorf("environment count %q must be at most %d, got %d", "users", datagen.MaxUsers(), n)
	}
	if n := e.Counts.Networks; n > datagen.MaxNetworks {
		return fmt.Errorf("environment count %q must be at most %d, got %d", "networks", datagen.MaxNetworks, n)
	}
	if n := e.Counts.HCINodes; n > 0 && n < datagen.MinHCICluster {
		return fmt.Errorf("environment count %q must be at least %d, the smallest cluster, got %d", "hci_nodes", datagen.MinHCICluster, n)
	}
	return nil
}

// Build resolves the configured Environment, hydrating a datagen.SeedConfig
// (an omitted seed is negative there), initializing it (which logs the effective seeds),
// and composing the Environment. A nil logger is treated as a no-op logger.
//
// vendors are appliance vendors and hosts are host requirements the
// configured generators describe; the environment always holds a device of
// each vendor and a system meeting each requirement (see
// dispatch.BuildEnvironment).
func (e EnvironmentConfig) Build(logger *zap.Logger, vendors []datagen.ApplianceVendor, hosts []datagen.HostRequirement, routers int) (*datagen.Environment, error) {
	if logger == nil {
		logger = zap.NewNop()
	}

	seeds := datagen.NewSeedConfig()
	sc := e.SeedConfig
	if sc.Shared != nil {
		seeds.Shared = *sc.Shared
	}
	if sc.Systems != nil {
		seeds.Systems = *sc.Systems
	}
	if sc.Users != nil {
		seeds.Users = *sc.Users
	}
	if sc.Groups != nil {
		seeds.Groups = *sc.Groups
	}
	if sc.Services != nil {
		seeds.Services = *sc.Services
	}
	if sc.Applications != nil {
		seeds.Applications = *sc.Applications
	}
	if sc.Networks != nil {
		seeds.Networks = *sc.Networks
	}
	if sc.Domains != nil {
		seeds.Domains = *sc.Domains
	}
	if sc.StorageSystems != nil {
		seeds.StorageSystems = *sc.StorageSystems
	}
	if sc.NetworkSystems != nil {
		seeds.NetworkSystems = *sc.NetworkSystems
	}
	if sc.MachineTypes != nil {
		seeds.MachineTypes = *sc.MachineTypes
	}
	if sc.Time != nil {
		seeds.Time = *sc.Time
	}
	if sc.PhysicalLocations != nil {
		seeds.PhysicalLocations = *sc.PhysicalLocations
	}
	if sc.Security != nil {
		seeds.Security = *sc.Security
	}
	if sc.Relationships != nil {
		seeds.Relationships = *sc.Relationships
	}
	seeds.Init(logger)

	opts := &datagen.EnvironmentOpts{
		DomainName:           e.DomainName,
		SystemCount:          e.Counts.Systems,
		UserCount:            e.Counts.Users,
		GroupCount:           e.Counts.Groups,
		NetworkCount:         e.Counts.Networks,
		StorageSystemCount:   e.Counts.StorageSystems,
		NetworkSystemCount:   e.Counts.NetworkSystems,
		ObjectStoreCount:     e.Counts.ObjectStores,
		BackupApplianceCount: e.Counts.BackupAppliances,
		HCINodeCount:         e.Counts.HCINodes,
		MainframeCount:       e.Counts.Mainframes,
		EdgeGatewayCount:     e.Counts.EdgeGateways,
		DomainAdminsCount:    e.Counts.DomainAdmins,
		RequiredVendors:      vendors,
		RequiredHosts:        hosts,
		RequiredRouters:      routers,
		Logger:               logger,
	}

	env, err := genEnvironment(seeds, opts)
	if err != nil {
		return nil, err
	}

	// Gate the resolved environment on the network CIDR contract: an invalid
	// CIDR fails the whole load rather than silently defaulting.
	// Generated networks are always valid today; this is the enforcement point
	// for when user-supplied CIDRs flow through.
	if err := validateNetworks(env.Networks); err != nil {
		return nil, fmt.Errorf("environment: %w", err)
	}
	return env, nil
}

// genEnvironment is the environment-composition seam. Build calls through it so
// tests can inject an environment (e.g. one carrying an invalid network CIDR)
// and assert Build's validation behavior; production always uses the real
// datagen.GenerateEnvironment.
var genEnvironment = datagen.GenerateEnvironment

// validateNetworks rejects any network whose CIDR fails datagen's blitz-network
// contract (see datagen.ValidateCIDR): unparseable, non-IPv4, or a prefix
// longer than /29. The first failure fails the entire environment load — the
// contract is "refuse to start", not "fall back to a default".
func validateNetworks(networks []*datagen.NetworkIdentity) error {
	for _, n := range networks {
		if err := n.Validate(); err != nil {
			return err
		}
	}
	return nil
}
