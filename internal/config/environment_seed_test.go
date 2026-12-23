package config

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/observiq/blitz/internal/datagen"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

// TestBuildTriesAnotherRandomSeed pins that what the generators cannot be bound to is
// built again, and that nothing of it is left in the environment that is used.
func TestBuildTriesAnotherRandomSeed(t *testing.T) {
	var cfg EnvironmentConfig
	cfg.SeedConfig.Users = i64(5)
	cfg.Failures.Enabled = true
	vendors := []datagen.ApplianceVendor{datagen.VendorF5}
	hosts := []datagen.HostRequirement{{OS: datagen.OSLinux, Applications: []string{datagen.AppNginx}}}
	askedVendors, askedHosts := slices.Clone(vendors), slices.Clone(hosts)

	var now time.Time
	generateWith(t, func(seeds *datagen.SeedConfig, opts *datagen.EnvironmentOpts) (*datagen.Environment, error) {
		require.NotZero(t, opts.Now)
		require.True(t, now.IsZero() || now.Equal(opts.Now), "each one starts from the same options")
		now = opts.Now
		return datagen.GenerateEnvironment(seeds, opts)
	})

	var tried []*datagen.Environment
	binding := func(rejected int) func(*datagen.Environment) error {
		return func(env *datagen.Environment) error {
			env.Bind(env.Machines()[0], datagen.GeneratorBinding{Type: "json"})
			if tried = append(tried, env); len(tried) <= rejected {
				return &datagen.SeedError{Err: errors.New("no host")}
			}
			return nil
		}
	}
	core, logs := observer.New(zap.InfoLevel)
	env, err := cfg.BuildWith(context.Background(), zap.New(core), Needs{Vendors: vendors, Hosts: hosts, Routers: 1, Bind: binding(2)}, nil)
	require.NoError(t, err)
	require.Len(t, tried, 3)
	require.Same(t, tried[2], env)
	require.Nil(t, cfg.SeedConfig.Shared)
	require.Equal(t, askedVendors, vendors)
	require.Equal(t, askedHosts, hosts)

	// The logged seed gives the same environment to a user who sets it.
	started := logs.FilterMessage("datagen seeds initialized").All()
	require.Len(t, started, 3)
	cfg.SeedConfig.Shared = i64(started[2].ContextMap()["shared"].(int64))
	tried, now = nil, time.Time{}
	again, err := cfg.BuildWith(context.Background(), zap.NewNop(), Needs{Vendors: vendors, Hosts: hosts, Routers: 1, Bind: binding(0)}, nil)
	require.NoError(t, err)
	require.Len(t, tried, 1)
	names := func(env *datagen.Environment) (out []string) {
		for _, m := range env.Machines() {
			out = append(out, m.ID)
		}
		return append(out, env.Users[0].Username)
	}
	require.Equal(t, names(again), names(env))
	require.Equal(t, again.GeneratorsOn(again.Machines()[0]), env.GeneratorsOn(env.Machines()[0]))

	tried, now = nil, time.Time{}
	_, err = cfg.BuildWith(context.Background(), zap.NewNop(), Needs{Vendors: vendors, Hosts: hosts, Routers: 1, Bind: binding(1)}, nil)
	require.ErrorContains(t, err, "impossible environment with this seed")
	require.Len(t, tried, 1)
}

// TestBuildStopsWhenNoSeedHelps pins that an environment that every seed gives, which
// Blitz refuses, is built only once.
func TestBuildStopsWhenNoSeedHelps(t *testing.T) {
	calls := 0
	generateWith(t, func(*datagen.SeedConfig, *datagen.EnvironmentOpts) (*datagen.Environment, error) {
		calls++
		return &datagen.Environment{Networks: []*datagen.NetworkIdentity{{ID: "bad", Name: "Bad", CIDR: "10.10.1.0/30"}}}, nil
	})
	_, err := EnvironmentConfig{}.Build(zap.NewNop(), nil, nil, 0)
	require.ErrorContains(t, err, "10.10.1.0/30")
	require.NotContains(t, err.Error(), "seed")
	require.Equal(t, 1, calls)
}

func generateWith(t *testing.T, generate func(*datagen.SeedConfig, *datagen.EnvironmentOpts) (*datagen.Environment, error)) {
	t.Helper()
	orig := genEnvironment
	t.Cleanup(func() { genEnvironment = orig })
	genEnvironment = generate
}
