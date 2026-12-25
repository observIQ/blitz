package datagen

import (
	"testing"
	"time"

	"go.uber.org/zap"
)

func TestGenerateSystems_Tiers(t *testing.T) {
	seeds := NewSeedConfig()
	seeds.Shared = 42
	seeds.Init(zap.NewNop())

	env, err := GenerateEnvironment(seeds, &EnvironmentOpts{
		DomainType:  DomainWindows,
		SystemCount: 300,
		Now:         time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatalf("GenerateEnvironment: %v", err)
	}

	counts := map[DeploymentTier]int{}
	// Patch levels of prod Windows hosts, keyed by whether the host is a workstation.
	prodWindows := map[bool]map[string]struct{}{false: {}, true: {}}
	for _, s := range env.Systems {
		if s.Tier == "" {
			t.Fatal("system has no deployment tier assigned")
		}
		counts[s.Tier]++
		if s.Tier == TierProd && s.OSInfo.Type == OSWindows {
			prodWindows[s.Role == RoleWorkstation][s.OSInfo.Version] = struct{}{}
		}
	}

	// All four tiers appear in a fleet of 300.
	for _, tr := range DeploymentTiers {
		if counts[tr] == 0 {
			t.Errorf("tier %q never assigned", tr)
		}
	}
	// Prod is the plurality (55% vs 15%).
	if counts[TierProd] <= counts[TierStaging] {
		t.Errorf("prod (%d) should dominate staging (%d)", counts[TierProd], counts[TierStaging])
	}
	// They have several at once, servers and domain controllers (Windows Server) as well as
	// workstations.
	for desktop, levels := range prodWindows {
		if len(levels) < 2 {
			t.Errorf("prod Windows hosts (workstations: %v) should differ in their patch level, got %d", desktop, len(levels))
		}
	}
}
