package config

import (
	"context"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/observiq/blitz/internal/datagen"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

func i64(v int64) *int64 { return &v }

// TestValidateNetworks covers the config-load CIDR gate directly: valid IPv4
// networks pass, while a network whose CIDR is unparseable, non-IPv4, or has a
// prefix longer than /29 fails and the error names the offending CIDR.
func TestValidateNetworks(t *testing.T) {
	valid := []*datagen.NetworkIdentity{
		{ID: "n1", CIDR: "10.10.1.0/24"},
		{ID: "n2", CIDR: "192.168.0.0/29"},
		{ID: "n3", CIDR: "10.0.0.0/8"},
	}
	if err := validateNetworks(valid); err != nil {
		t.Errorf("validateNetworks(valid) = %v, want nil", err)
	}

	for _, bad := range []string{"10.10.1.0/30", "10.10.1.0/31", "10.10.1.0/32", "not-a-cidr", "2001:db8::/64"} {
		nets := []*datagen.NetworkIdentity{
			{ID: "ok", CIDR: "10.10.1.0/24"},
			{ID: "bad", CIDR: bad},
		}
		err := validateNetworks(nets)
		if err == nil {
			t.Errorf("validateNetworks with CIDR %q = nil, want error", bad)
			continue
		}
		if !strings.Contains(err.Error(), bad) {
			t.Errorf("error for CIDR %q = %q, want it to name the offending CIDR", bad, err.Error())
		}
	}
}

// TestEnvironmentConfig_Build_RejectsInvalidNetworkCIDR confirms the gate is
// wired into the config-load path: when the environment resolves a network with
// an invalid CIDR, Build fails (rather than silently defaulting) and surfaces
// the offending CIDR. The genEnvironment seam injects the invalid network,
// since normal generation only ever produces valid CIDRs.
func TestEnvironmentConfig_Build_RejectsInvalidNetworkCIDR(t *testing.T) {
	orig := genEnvironment
	defer func() { genEnvironment = orig }()
	genEnvironment = func(_ *datagen.SeedConfig, _ *datagen.EnvironmentOpts) (*datagen.Environment, error) {
		return &datagen.Environment{
			Networks: []*datagen.NetworkIdentity{{ID: "bad", Name: "Bad", CIDR: "10.10.1.0/30"}},
		}, nil
	}

	_, err := EnvironmentConfig{}.Build(zap.NewNop(), nil, nil, 0)
	if err == nil {
		t.Fatal("Build with an invalid network CIDR should fail, got nil")
	}
	if !strings.Contains(err.Error(), "10.10.1.0/30") {
		t.Errorf("Build error = %q, want it to name the offending CIDR", err.Error())
	}
}

// TestEnvironmentConfig_Build_PropagatesGenerateError confirms Build forwards an
// environment-composition error unchanged (before it reaches the network gate).
func TestEnvironmentConfig_Build_PropagatesGenerateError(t *testing.T) {
	orig := genEnvironment
	defer func() { genEnvironment = orig }()
	sentinel := errors.New("boom")
	genEnvironment = func(_ *datagen.SeedConfig, _ *datagen.EnvironmentOpts) (*datagen.Environment, error) {
		return nil, sentinel
	}

	_, err := EnvironmentConfig{}.Build(zap.NewNop(), nil, nil, 0)
	if !errors.Is(err, sentinel) {
		t.Errorf("Build error = %v, want the sentinel generation error", err)
	}
}

func TestEnvironmentConfig_Build_Counts(t *testing.T) {
	cfg := EnvironmentConfig{
		SeedConfig: EnvironmentSeedConfig{Shared: i64(42)},
		Counts:     EnvironmentCounts{Systems: 3, StorageSystems: 2, NetworkSystems: 4},
	}
	env, err := cfg.Build(zap.NewNop(), nil, nil, 0)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if env == nil {
		t.Fatal("Build returned nil environment")
	}
	if len(env.Systems) != 3 {
		t.Errorf("systems = %d, want 3", len(env.Systems))
	}
	if len(env.StorageSystems) != 2 {
		t.Errorf("storage systems = %d, want 2", len(env.StorageSystems))
	}
	if len(env.NetworkSystems) != 4 {
		t.Errorf("network systems = %d, want 4", len(env.NetworkSystems))
	}
}

// Each machine type's count reaches datagen, and a negative one is refused.
func TestEnvironmentConfig_MachineTypeCounts(t *testing.T) {
	v := viper.New()
	v.SetConfigType("yaml")
	require.NoError(t, v.ReadConfig(strings.NewReader(`
seed_config: {shared: 42, machine_types: 3}
counts: {object_stores: 2, backup_appliances: 4, hci_nodes: 5, mainframes: 6, edge_gateways: 7}
`)))
	var cfg EnvironmentConfig
	require.NoError(t, v.Unmarshal(&cfg))
	require.NoError(t, cfg.Validate())
	require.Equal(t, i64(3), cfg.SeedConfig.MachineTypes)
	env, err := cfg.Build(zap.NewNop(), nil, nil, 0)
	require.NoError(t, err)
	require.Len(t, env.ObjectStores, 2)
	require.Len(t, env.BackupAppliances, 4)
	require.Len(t, env.HCINodes, 5)
	require.Len(t, env.Mainframes, 6)
	require.Len(t, env.EdgeGateways, 7)

	for name, counts := range map[string]EnvironmentCounts{
		"object_stores":     {ObjectStores: -1},
		"backup_appliances": {BackupAppliances: -1},
		"hci_nodes":         {HCINodes: -1},
		"mainframes":        {Mainframes: -1},
		"edge_gateways":     {EdgeGateways: -1},
	} {
		require.ErrorContains(t, EnvironmentConfig{Counts: counts}.Validate(), name)
	}
}

// A hyperconverged cluster has 3 nodes or more, and 0 is the default.
func TestEnvironmentConfig_SmallestHCICluster(t *testing.T) {
	for count, ok := range map[int]bool{0: true, 1: false, 2: false, 3: true, 4: true} {
		err := EnvironmentConfig{Counts: EnvironmentCounts{HCINodes: count}}.Validate()
		if ok {
			require.NoError(t, err, count)
			continue
		}
		require.ErrorContains(t, err, fmt.Sprintf(`environment count "hci_nodes" must be at least 3, the smallest cluster, got %d`, count))
	}
}

func TestEnvironmentConfig_Build_DeterministicIncludingSeedZero(t *testing.T) {
	// Every per-type seed set (covers all hydration branches), and shared:0
	// must be deterministic rather than randomized.
	cfg := EnvironmentConfig{
		SeedConfig: EnvironmentSeedConfig{
			Shared: i64(0), Systems: i64(1), Users: i64(2), Groups: i64(3),
			Services: i64(4), Applications: i64(5), Networks: i64(6),
			Domains: i64(7), StorageSystems: i64(8), NetworkSystems: i64(9),
		},
		Counts: EnvironmentCounts{Systems: 2, StorageSystems: 1, NetworkSystems: 1},
	}
	a, err := cfg.Build(zap.NewNop(), nil, nil, 0)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	b, err := cfg.Build(zap.NewNop(), nil, nil, 0)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if a.Systems[0].Hostname != b.Systems[0].Hostname {
		t.Error("shared:0 with fixed per-type seeds should be deterministic")
	}
	if a.StorageSystems[0].Serial != b.StorageSystems[0].Serial {
		t.Error("storage systems should be deterministic")
	}
}

func TestEnvironmentConfig_Build_NilLoggerNoPanic(t *testing.T) {
	env, err := EnvironmentConfig{Counts: EnvironmentCounts{Systems: 1}}.Build(nil, nil, nil, 0)
	if err != nil {
		t.Fatalf("Build(nil logger): %v", err)
	}
	if env == nil {
		t.Fatal("Build(nil logger) returned nil environment")
	}
}

func TestEnvironmentConfig_Validate(t *testing.T) {
	if err := (EnvironmentConfig{Counts: EnvironmentCounts{Systems: 5, Users: 10}}).Validate(); err != nil {
		t.Errorf("valid config should pass: %v", err)
	}
	if err := (EnvironmentConfig{Counts: EnvironmentCounts{Systems: -1}}).Validate(); err == nil {
		t.Error("negative count should fail validation")
	}
	if err := (EnvironmentConfig{Counts: EnvironmentCounts{StorageSystems: -3}}).Validate(); err == nil {
		t.Error("negative storage-systems count should fail validation")
	}
}

// There is an environment with as many networks as the setting allows, and one more is
// refused by the name of the setting. The document gives the same number.
func TestEnvironmentConfig_MostNetworks(t *testing.T) {
	most := EnvironmentConfig{Counts: EnvironmentCounts{Networks: 57860}}
	require.NoError(t, most.Validate())
	env, err := most.Build(zap.NewNop(), nil, nil, 0)
	require.NoError(t, err)
	subnets := map[string]bool{}
	for _, n := range env.Networks {
		subnets[n.CIDR] = true
	}
	require.GreaterOrEqual(t, len(subnets), 57860)
	require.True(t, subnets["10.255.255.0/24"])

	most.Counts.Networks++
	require.EqualError(t, most.Validate(), `environment count "networks" must be at most 57860, got 57861`)
	doc, err := os.ReadFile("../../docs/environment.md")
	require.NoError(t, err)
	require.Contains(t, string(doc), "at most 57860")
}

// The same for the users, with a domain and without.
func TestEnvironmentConfig_MostUsers(t *testing.T) {
	for _, domain := range []string{"", "contoso.com"} {
		most := EnvironmentConfig{DomainName: domain, Counts: EnvironmentCounts{Users: 98990}}
		require.NoError(t, most.Validate())
		env, err := most.Build(zap.NewNop(), nil, nil, 0)
		require.NoError(t, err)
		require.GreaterOrEqual(t, len(env.Users), 98990)

		most.Counts.Users++
		require.EqualError(t, most.Validate(), `environment count "users" must be at most 98990, got 98991`)
	}
	doc, err := os.ReadFile("../../docs/environment.md")
	require.NoError(t, err)
	require.Contains(t, string(doc), "at most 98990")
}

// TestEnvironmentConfig_Build_UsesEverySeedKey pins that each seed_config key
// reaches the datagen seed of the same name, including keys added later.
func TestEnvironmentConfig_Build_UsesEverySeedKey(t *testing.T) {
	var cfg EnvironmentConfig
	seeds := reflect.ValueOf(&cfg.SeedConfig).Elem()
	want := map[string]int64{}
	for i := range seeds.NumField() {
		key, _, _ := strings.Cut(seeds.Type().Field(i).Tag.Get("yaml"), ",")
		want[key] = int64(100 + i)
		seeds.Field(i).Set(reflect.ValueOf(i64(want[key])))
	}

	core, logs := observer.New(zap.InfoLevel)
	_, err := cfg.Build(zap.New(core), nil, nil, 0)
	require.NoError(t, err)

	got := logs.FilterMessage("datagen seeds initialized").All()
	require.Len(t, got, 1)
	for key, seed := range want {
		require.Equal(t, seed, got[0].ContextMap()[key], key)
	}
}

func TestEnvironmentConfig_ChangeEvents(t *testing.T) {
	month := 30 * 24 * time.Hour
	for name, tc := range map[string]struct {
		cfg  EnvironmentChangeEvents
		want datagen.ChangeOpts
		err  string
	}{
		"off":                   {EnvironmentChangeEvents{}, datagen.ChangeOpts{}, ""},
		"off, with a duration":  {EnvironmentChangeEvents{Duration: time.Minute}, datagen.ChangeOpts{}, "duration is set but neither change_events nor failures are enabled"},
		"off, with a period":    {EnvironmentChangeEvents{Period: month}, datagen.ChangeOpts{}, "period is set but neither change_events nor failures are enabled"},
		"defaults":              {EnvironmentChangeEvents{Enabled: true}, datagen.ChangeOpts{Duration: 10 * time.Minute, Period: month}, ""},
		"set":                   {EnvironmentChangeEvents{Enabled: true, Duration: time.Hour, Period: 2 * time.Hour}, datagen.ChangeOpts{Duration: time.Hour, Period: 2 * time.Hour}, ""},
		"real time":             {EnvironmentChangeEvents{Enabled: true, Duration: time.Hour, Period: time.Hour}, datagen.ChangeOpts{Duration: time.Hour, Period: time.Hour}, ""},
		"longer than a month":   {EnvironmentChangeEvents{Enabled: true, Duration: 2 * month}, datagen.ChangeOpts{Duration: 2 * month, Period: 2 * month}, ""},
		"negative duration":     {EnvironmentChangeEvents{Duration: -1}, datagen.ChangeOpts{}, "duration must not be negative"},
		"negative period":       {EnvironmentChangeEvents{Period: -1}, datagen.ChangeOpts{}, "period must not be negative"},
		"period under duration": {EnvironmentChangeEvents{Enabled: true, Period: time.Minute}, datagen.ChangeOpts{}, "period 1m0s must not be shorter than duration 10m0s"},
		"too short":             {EnvironmentChangeEvents{Enabled: true, Duration: time.Millisecond}, datagen.ChangeOpts{}, "duration must be at least 1s"},
	} {
		t.Run(name, func(t *testing.T) {
			err := EnvironmentConfig{ChangeEvents: tc.cfg}.Validate()
			if tc.err != "" {
				require.ErrorContains(t, err, "environment change_events "+tc.err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.want, tc.cfg.opts())
		})
	}
	env, err := EnvironmentConfig{SeedConfig: EnvironmentSeedConfig{Shared: i64(3)}, ChangeEvents: EnvironmentChangeEvents{Enabled: true}}.Build(nil, nil, nil, 0)
	require.NoError(t, err)
	require.NotEmpty(t, env.ChangeEvents)
}

// The failures share the time of the change events, which need not be on.
func TestEnvironmentConfig_Failures(t *testing.T) {
	month := 30 * 24 * time.Hour
	for name, tc := range map[string]struct {
		cfg     EnvironmentFailures
		changes EnvironmentChangeEvents
		want    datagen.FailureOpts
		err     string
	}{
		"off":            {EnvironmentFailures{}, EnvironmentChangeEvents{Enabled: true}, datagen.FailureOpts{}, ""},
		"off, count":     {EnvironmentFailures{Count: 3}, EnvironmentChangeEvents{Enabled: true}, datagen.FailureOpts{}, "failures count is set but failures are not enabled"},
		"defaults":       {EnvironmentFailures{Enabled: true}, EnvironmentChangeEvents{}, datagen.FailureOpts{Count: 4, Duration: 10 * time.Minute, Period: month}, ""},
		"set":            {EnvironmentFailures{Enabled: true, Count: 9}, EnvironmentChangeEvents{Duration: time.Hour, Period: 2 * time.Hour}, datagen.FailureOpts{Count: 9, Duration: time.Hour, Period: 2 * time.Hour}, ""},
		"with changes":   {EnvironmentFailures{Enabled: true}, EnvironmentChangeEvents{Enabled: true, Duration: 2 * month}, datagen.FailureOpts{Count: 4, Duration: 2 * month, Period: 2 * month}, ""},
		"negative count": {EnvironmentFailures{Count: -1}, EnvironmentChangeEvents{}, datagen.FailureOpts{}, "failures count must be between 0 and 1000, got -1"},
		"huge count":     {EnvironmentFailures{Count: 1001}, EnvironmentChangeEvents{}, datagen.FailureOpts{}, "failures count must be between 0 and 1000, got 1001"},
		"bad duration":   {EnvironmentFailures{Enabled: true}, EnvironmentChangeEvents{Duration: -1}, datagen.FailureOpts{}, "change_events duration must not be negative"},
	} {
		t.Run(name, func(t *testing.T) {
			err := EnvironmentConfig{ChangeEvents: tc.changes, Failures: tc.cfg}.Validate()
			if tc.err != "" {
				require.ErrorContains(t, err, "environment "+tc.err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.want, tc.cfg.opts(tc.changes))
		})
	}
	env, err := EnvironmentConfig{SeedConfig: EnvironmentSeedConfig{Shared: i64(3)}, Failures: EnvironmentFailures{Enabled: true}}.Build(nil, nil, nil, 0)
	require.NoError(t, err)
	require.NotEmpty(t, env.Failures)
	require.Empty(t, env.ChangeEvents)
}

func TestEnvironmentConfig_Traffic(t *testing.T) {
	seeds := EnvironmentSeedConfig{Shared: i64(3), Traffic: i64(4)}
	off, err := EnvironmentConfig{SeedConfig: seeds}.Build(nil, nil, nil, 0)
	require.NoError(t, err)
	require.Nil(t, off.Traffic)
	on, err := EnvironmentConfig{SeedConfig: seeds, Traffic: EnvironmentTraffic{Enabled: true}}.Build(nil, nil, nil, 0)
	require.NoError(t, err)
	require.NotNil(t, on.Traffic)
	require.Equal(t, int64(4), on.Traffic.Seed)
	require.WithinDuration(t, time.Now(), on.Traffic.Start, time.Minute)
	for i := range on.Systems {
		require.Equal(t, off.Systems[i].Hostname, on.Systems[i].Hostname)
	}
}

func TestSeedKeys(t *testing.T) {
	require.Equal(t, []string{
		"shared", "systems", "users", "groups", "services", "applications", "networks", "domains",
		"storage_systems", "network_systems", "machine_types", "time", "physical_locations", "security", "relationships",
		"change_events", "hardware", "failures", "traffic",
	}, SeedKeys())
}

func TestEnvironmentConfig_Settled(t *testing.T) {
	require.Empty(t, EnvironmentConfig{}.Settled())
	users, none := int64(0), int64(-1)
	require.Equal(t, map[string]string{
		"seed.users": "environment.seed_config.users", "environment.domain": "environment.domain_name",
	}, EnvironmentConfig{DomainName: "x.example", SeedConfig: EnvironmentSeedConfig{Users: &users, Groups: &none}}.Settled())
	require.Equal(t, map[string]string{"environment.domain": "environment.domain_type"}, EnvironmentConfig{DomainType: "samba"}.Settled())
}

// seeder contributes seeds and nothing else.
type seeder struct {
	datagen.Contributor
	seeds map[string]int64
	err   error
}

func (s seeder) Begin() {}

func (s seeder) Seeds(time.Time) (map[string]int64, error) { return s.seeds, s.err }

func TestEnvironmentConfig_BuildWith_Seeds(t *testing.T) {
	_, err := EnvironmentConfig{}.BuildWith(context.Background(), nil, Needs{}, seeder{err: errors.New("no licence")})
	require.EqualError(t, err, "no licence", "it says itself who it is from")
	_, err = EnvironmentConfig{}.BuildWith(context.Background(), nil, Needs{}, seeder{seeds: map[string]int64{"dogs": 1}})
	require.EqualError(t, err, `environment seed_config has no key "dogs"`)
}
