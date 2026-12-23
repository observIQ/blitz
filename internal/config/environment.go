// Package config contains the top level configuration structures and logic
package config

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/observiq/blitz/internal/datagen"
	"go.uber.org/zap"
)

// EnvironmentConfig configures the simulated datagen.Environment that
// generators draw their host identities from. The block is optional; an
// omitted environment yields a randomized default Environment.
type EnvironmentConfig struct {
	// DomainName is the name of the domain. It asks for one.
	DomainName string `yaml:"domain_name,omitempty" mapstructure:"domain_name,omitempty"`
	// DomainType is what the domain's controllers run, one of datagen.DomainTypes.
	// It asks for a domain. Empty = Windows Active Directory, when something else
	// asks for one.
	DomainType string `yaml:"domain_type,omitempty" mapstructure:"domain_type,omitempty"`
	// OSMix lists the operating systems of the machines. Empty = Blitz decides. Like the
	// other lists of the configuration, it has no flag or environment variable.
	OSMix []EnvironmentOSShare `yaml:"os_mix,omitempty" mapstructure:"os_mix,omitempty"`
	// SeedConfig controls per-identity-type determinism.
	SeedConfig EnvironmentSeedConfig `yaml:"seed_config,omitempty" mapstructure:"seed_config,omitempty"`
	// Counts controls how many of each identity type are generated.
	Counts EnvironmentCounts `yaml:"counts,omitempty" mapstructure:"counts,omitempty"`
	// ChangeEvents makes the environment change during the run.
	ChangeEvents EnvironmentChangeEvents `yaml:"change_events,omitempty" mapstructure:"change_events,omitempty"`
	// Failures makes machines and programs fail during the run.
	Failures EnvironmentFailures `yaml:"failures,omitempty" mapstructure:"failures,omitempty"`
	// Traffic lets the generators show the traffic between the machines.
	Traffic EnvironmentTraffic `yaml:"traffic,omitempty" mapstructure:"traffic,omitempty"`

	// drawnSeed is the random shared seed that ResolveSharedSeed drew.
	drawnSeed *int64
}

// EnvironmentOSShare is an operating system that machines of the environment run.
type EnvironmentOSShare struct {
	// OS is the ID of a system in docs/os-releases.md.
	OS string `yaml:"os" mapstructure:"os"`
	// Version is a release or a major version. Empty = the newest release. It keeps the type
	// that YAML gives it, since 9.10 without quotes is the number 9.1.
	Version any `yaml:"version,omitempty" mapstructure:"version,omitempty"`
	// Percent is the share of counts.systems. Omitted in every entry = equal shares.
	Percent *float64 `yaml:"percent,omitempty" mapstructure:"percent,omitempty"`
	// Unknown has all other keys, which are mistakes.
	Unknown map[string]any `yaml:",inline" mapstructure:",remain"`
}

// osMix returns the OS mix for datagen.
func (e EnvironmentConfig) osMix() ([]datagen.OSShare, error) {
	if e.OSMix != nil && len(e.OSMix) == 0 {
		return nil, errors.New("environment.os_mix is empty: list the systems, or leave it out")
	}
	out := make([]datagen.OSShare, len(e.OSMix))
	for i, s := range e.OSMix {
		name := fmt.Sprintf("environment.os_mix[%d] (%s)", i, s.OS)
		if len(s.Unknown) > 0 {
			return nil, fmt.Errorf("%s: unknown key %q, want os, version and percent", name, slices.Min(slices.Collect(maps.Keys(s.Unknown))))
		}
		out[i] = datagen.OSShare{OS: s.OS, Percent: s.Percent}
		switch v := s.Version.(type) {
		case nil:
		case string:
			out[i].Version = v
		case int, int64, uint64:
			out[i].Version = fmt.Sprint(v)
		default:
			return nil, fmt.Errorf(`%s: version %v is not text: put it in quotes, such as version: "9.10"`, name, v)
		}
	}
	return out, nil
}

// EnvironmentSeedConfig mirrors datagen.SeedConfig as optional YAML keys. An
// omitted (nil) field randomizes that identity type; an explicit value —
// including 0 — is a deterministic seed, per the datagen seed contract.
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
	ChangeEvents      *int64 `yaml:"change_events,omitempty" mapstructure:"change_events,omitempty"`
	Hardware          *int64 `yaml:"hardware,omitempty" mapstructure:"hardware,omitempty"`
	Failures          *int64 `yaml:"failures,omitempty" mapstructure:"failures,omitempty"`
	Traffic           *int64 `yaml:"traffic,omitempty" mapstructure:"traffic,omitempty"`
}

// EnvironmentTraffic configures the traffic between the machines. The zero value
// turns it off.
type EnvironmentTraffic struct {
	Enabled bool `yaml:"enabled,omitempty" mapstructure:"enabled,omitempty"`
}

// EnvironmentChangeEvents configures the deploys, patches, incidents and other
// changes that happen to the environment. The zero value turns them off.
type EnvironmentChangeEvents struct {
	Enabled bool `yaml:"enabled,omitempty" mapstructure:"enabled,omitempty"`
	// Duration is the time in which all of them happen, from the start on. 0 =
	// DefaultChangeEventsDuration.
	Duration time.Duration `yaml:"duration,omitempty" mapstructure:"duration,omitempty"`
	// Period is the time they would take in a real fleet, which Duration stands
	// for. 0 = DefaultChangeEventsPeriod, or Duration when that is longer.
	Period time.Duration `yaml:"period,omitempty" mapstructure:"period,omitempty"`
}

const (
	// DefaultChangeEventsDuration is long enough for a short test run.
	DefaultChangeEventsDuration = 10 * time.Minute
	// DefaultChangeEventsPeriod holds each kind of change that a fleet sees in a
	// month.
	DefaultChangeEventsPeriod = 30 * 24 * time.Hour
)

// EnvironmentFailures configures the failures of machines, programs, the network
// and the power. The zero value turns them off. They happen in the duration of
// the change events, on the same time line, also when those are off.
type EnvironmentFailures struct {
	Enabled bool `yaml:"enabled,omitempty" mapstructure:"enabled,omitempty"`
	// Count is how many there are, without what fails in turn. 0 =
	// DefaultFailureCount.
	Count int `yaml:"count,omitempty" mapstructure:"count,omitempty"`
}

const (
	// DefaultFailureCount is one failure of each class.
	DefaultFailureCount = 4
	// maxFailureCount is far more than fit in a run.
	maxFailureCount = 1000
)

// opts returns the options for datagen, with the defaults filled in.
func (f EnvironmentFailures) opts(c EnvironmentChangeEvents) datagen.FailureOpts {
	if !f.Enabled {
		return datagen.FailureOpts{}
	}
	d, period := c.times()
	return datagen.FailureOpts{Count: cmp.Or(f.Count, DefaultFailureCount), Duration: d, Period: period}
}

// validate checks the count.
func (f EnvironmentFailures) validate() error {
	if f.Count < 0 || f.Count > maxFailureCount {
		return fmt.Errorf("environment failures count must be between 0 and %d, got %d", maxFailureCount, f.Count)
	}
	if f.Count > 0 && !f.Enabled {
		return errors.New("environment failures count is set but failures are not enabled")
	}
	return nil
}

// opts returns the options for datagen, with the defaults filled in.
func (c EnvironmentChangeEvents) opts() datagen.ChangeOpts {
	if !c.Enabled {
		return datagen.ChangeOpts{}
	}
	d, period := c.times()
	return datagen.ChangeOpts{Duration: d, Period: period}
}

// times returns the duration and the period, with the defaults filled in.
func (c EnvironmentChangeEvents) times() (duration, period time.Duration) {
	duration = cmp.Or(c.Duration, DefaultChangeEventsDuration)
	return duration, cmp.Or(c.Period, max(DefaultChangeEventsPeriod, duration))
}

// validate checks the durations. used is whether anything happens in them: the change
// events or the failures.
func (c EnvironmentChangeEvents) validate(used bool) error {
	d := cmp.Or(c.Duration, DefaultChangeEventsDuration)
	switch {
	case c.Duration < 0:
		return fmt.Errorf("environment change_events duration must not be negative, got %s", c.Duration)
	case c.Period < 0:
		return fmt.Errorf("environment change_events period must not be negative, got %s", c.Period)
	case d < time.Second:
		return fmt.Errorf("environment change_events duration must be at least 1s, got %s", d)
	case c.Period > 0 && c.Period < d:
		return fmt.Errorf("environment change_events period %s must not be shorter than duration %s", c.Period, d)
	case !used && c.Duration > 0:
		return errors.New("environment change_events duration is set but neither change_events nor failures are enabled")
	case !used && c.Period > 0:
		return errors.New("environment change_events period is set but neither change_events nor failures are enabled")
	}
	return nil
}

// SeedKeys returns the keys of environment.seed_config.
func SeedKeys() []string {
	t := reflect.TypeFor[EnvironmentSeedConfig]()
	keys := make([]string, t.NumField())
	for i := range keys {
		keys[i], _, _ = strings.Cut(t.Field(i).Tag.Get("mapstructure"), ",")
	}
	return keys
}

// set gives the seed with a key of environment.seed_config a value.
func (s *EnvironmentSeedConfig) set(key string, seed int64) error {
	i := slices.Index(SeedKeys(), key)
	if i < 0 {
		return fmt.Errorf("environment seed_config has no key %q", key) // Safety net: plugins are checked before.
	}
	reflect.ValueOf(s).Elem().Field(i).Set(reflect.ValueOf(&seed))
	return nil
}

// Settled lists the surfaces that a plugin could override and that the configuration
// has a value for, each with the name of its setting.
func (e EnvironmentConfig) Settled() map[string]string {
	out := map[string]string{}
	seeds := reflect.ValueOf(e.SeedConfig)
	for i, key := range SeedKeys() {
		// A negative seed says that there is none.
		if seed := seeds.Field(i).Interface().(*int64); seed != nil && *seed >= 0 {
			out["seed."+key] = "environment.seed_config." + key
		}
	}
	switch {
	case e.DomainName != "":
		out["environment.domain"] = "environment.domain_name"
	case e.DomainType != "":
		out["environment.domain"] = "environment.domain_type"
	}
	return out
}

// ResolveSharedSeed returns the shared seed for what needs it before the environment exists. If
// it is omitted or negative, it draws a random one. BuildWith then tries that one first, and
// others when it gives an impossible environment.
func (e *EnvironmentConfig) ResolveSharedSeed() int64 {
	if shared := e.SeedConfig.Shared; shared != nil && *shared >= 0 {
		return *shared
	}
	if e.drawnSeed == nil {
		seed := rand.Int64() // #nosec G404 -- a seed for simulated data
		e.drawnSeed = &seed
	}
	return *e.drawnSeed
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

// Validate checks the environment configuration: counts must not be negative or too
// high, the hyperconverged nodes must be enough for a cluster, the domain type must
// exist, there must not be too many failures, the change events must fit in their time,
// and the OS mix must come to machines of each system.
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
	if _, err := e.RequestedDomain(nil); err != nil {
		return fmt.Errorf("environment domain_type: %w", err)
	}
	mix, err := e.osMix()
	if err == nil && len(mix) > 0 {
		err = datagen.CheckOSMix(mix, e.Counts.Systems)
	}
	return errors.Join(err, e.ChangeEvents.validate(e.ChangeEvents.Enabled || e.Failures.Enabled), e.Failures.validate())
}

// RequestedDomain returns the type of the domain that the configuration asks for, or ""
// when nothing in it does. hosts are the requirements of its generators, one of which
// can be a domain controller. This is the only place that decides what a request is.
func (e EnvironmentConfig) RequestedDomain(hosts []datagen.HostRequirement) (datagen.DomainType, error) {
	switch {
	case e.DomainType != "":
		kind, err := datagen.ParseDomainType(e.DomainType)
		if err != nil {
			return "", err
		}
		if kind == datagen.DomainSamba && slices.ContainsFunc(hosts, datagen.HostRequirement.NeedsController) {
			return "", errors.New("a wel generator with the role dc describes a Windows domain controller, and those of a samba domain run Linux")
		}
		return kind, nil
	case e.DomainName != "", e.Counts.DomainAdmins > 0, slices.ContainsFunc(hosts, datagen.HostRequirement.NeedsController):
		return datagen.DomainTypes()[0], nil
	}
	return "", nil
}

// Build resolves the configured Environment, hydrating a datagen.SeedConfig
// (omitted seeds randomize) and composing the Environment. It logs the effective
// seeds. A nil logger is treated as a no-op logger.
//
// vendors are appliance vendors and hosts are host requirements the
// configured generators describe; the environment always holds a device of
// each vendor and a system meeting each requirement (see
// dispatch.BuildEnvironment).
func (e EnvironmentConfig) Build(logger *zap.Logger, vendors []datagen.ApplianceVendor, hosts []datagen.HostRequirement, routers int) (*datagen.Environment, error) {
	return e.BuildWith(context.Background(), logger, Needs{Vendors: vendors, Hosts: hosts, Routers: routers}, nil)
}

// Needs is what the generators and the instances need of an environment. The fields are
// those of datagen.EnvironmentOpts.
type Needs struct {
	Vendors              []datagen.ApplianceVendor
	Hosts                []datagen.HostRequirement
	Routers              int
	VendorsFor, HostsFor []string // what needs them, for errors
	OwnRouters           int      // those of Routers that this instance needs itself
	// Partitions are the instances that divide the environment, if any do. Each then has
	// such machines of its own.
	Partitions []string
	// Bind binds generators that are known already to their machines, and one of the
	// failures then reaches what they describe. It may be nil.
	Bind func(*datagen.Environment) error
}

// BuildWith is Build with a contributor, which may be nil. Its errors come back as they
// are. When a random shared seed gives an impossible environment, it tries others until
// ctx is done (see datagen.TrySeeds), and calls needs.Bind for each.
func (e EnvironmentConfig) BuildWith(ctx context.Context, logger *zap.Logger, needs Needs, contributor datagen.Contributor) (*datagen.Environment, error) {
	if logger == nil {
		logger = zap.NewNop()
	}

	domainType, err := e.RequestedDomain(needs.Hosts)
	if err != nil {
		return nil, fmt.Errorf("environment domain_type: %w", err)
	}
	mix, err := e.osMix()
	if err != nil {
		return nil, err
	}

	now := time.Now()
	seeds := datagen.NewSeedConfig()
	sc := e.SeedConfig
	if contributor != nil {
		contributed, err := contributor.Seeds(now)
		if err != nil {
			return nil, err
		}
		for key, seed := range contributed {
			if err := sc.set(key, seed); err != nil {
				return nil, err // Safety net, see set.
			}
		}
	}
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
	if sc.ChangeEvents != nil {
		seeds.ChangeEvents = *sc.ChangeEvents
	}
	if sc.Hardware != nil {
		seeds.Hardware = *sc.Hardware
	}
	if sc.Failures != nil {
		seeds.Failures = *sc.Failures
	}
	if sc.Traffic != nil {
		seeds.Traffic = *sc.Traffic
	}

	opts := datagen.EnvironmentOpts{
		DomainType:           domainType,
		DomainName:           e.DomainName,
		SystemCount:          e.Counts.Systems,
		OSMix:                mix,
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
		RequiredVendors:      needs.Vendors,
		RequiredHosts:        needs.Hosts,
		RequiredRouters:      needs.Routers,
		VendorsNeededBy:      needs.VendorsFor,
		HostsNeededBy:        needs.HostsFor,
		NeededRouters:        needs.OwnRouters,
		Contributor:          contributor,
		Now:                  now,
		Changes:              e.ChangeEvents.opts(),
		Failures:             e.Failures.opts(e.ChangeEvents),
		Traffic:              e.Traffic.Enabled,
		Partitions:           needs.Partitions,
		Logger:               logger,
		Bind:                 needs.Bind,
	}

	var first []int64
	if e.drawnSeed != nil {
		first = []int64{*e.drawnSeed} // the plugins have theirs from it
	}
	return datagen.TrySeeds(ctx, logger, seeds, func(seeds *datagen.SeedConfig) (*datagen.Environment, error) {
		if contributor != nil {
			contributor.Begin()
		}
		opts := opts // generating fills in defaults
		env, err := genEnvironment(seeds, &opts)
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
	}, first...)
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
