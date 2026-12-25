package datagen

import (
	"math/rand"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestGenerateApplicationsForSystem(t *testing.T) {
	t.Run("windows server apps", func(t *testing.T) {
		r := rand.New(rand.NewSource(42))
		apps := GenerateApplicationsForSystem(r, OSInfo{Type: OSWindows}, ArchAMD64, RoleServer, "SRV01", nil)
		if len(apps) < 2 {
			t.Errorf("expected at least 2 apps, got %d", len(apps))
		}
		for _, a := range apps {
			if a.SystemRef != "SRV01" {
				t.Errorf("expected SystemRef 'SRV01', got %q", a.SystemRef)
			}
			if a.Name == "" {
				t.Error("app Name should not be empty")
			}
			if a.Version == "" {
				t.Error("app Version should not be empty")
			}
			if a.Vendor == "" {
				t.Error("app Vendor should not be empty")
			}
		}
	})

	t.Run("linux server apps", func(t *testing.T) {
		r := rand.New(rand.NewSource(42))
		apps := GenerateApplicationsForSystem(r, OSInfo{Type: OSLinux}, ArchAMD64, RoleServer, "srv01", nil)
		if len(apps) < 2 {
			t.Errorf("expected at least 2 apps, got %d", len(apps))
		}
	})

	t.Run("DC apps", func(t *testing.T) {
		r := rand.New(rand.NewSource(42))
		apps := GenerateApplicationsForSystem(r, OSInfo{Type: OSWindows}, ArchAMD64, RoleDC, "DC01", nil)
		if len(apps) < 2 {
			t.Errorf("expected at least 2 apps, got %d", len(apps))
		}
	})

	t.Run("windows workstation apps come from windows pool", func(t *testing.T) {
		r := rand.New(rand.NewSource(42))
		apps := GenerateApplicationsForSystem(r, OSInfo{Type: OSWindows}, ArchAMD64, RoleWorkstation, "WS01", nil)
		if len(apps) < 2 {
			t.Errorf("expected at least 2 apps, got %d", len(apps))
		}
		valid := poolNames(windowsWorkstationApps)
		for _, a := range apps {
			if !valid[a.Name] {
				t.Errorf("windows workstation app %q not in windowsWorkstationApps pool", a.Name)
			}
		}
	})

	t.Run("linux workstation apps come from linux pool and have unix paths", func(t *testing.T) {
		r := rand.New(rand.NewSource(42))
		apps := GenerateApplicationsForSystem(r, OSInfo{Type: OSLinux}, ArchAMD64, RoleWorkstation, "tux01", nil)
		if len(apps) < 2 {
			t.Errorf("expected at least 2 apps, got %d", len(apps))
		}
		valid := poolNames(linuxWorkstationApps)
		for _, a := range apps {
			if !valid[a.Name] {
				t.Errorf("linux workstation app %q not in linuxWorkstationApps pool", a.Name)
			}
			if strings.HasPrefix(a.InstallPath, `C:\`) {
				t.Errorf("linux workstation app %q has Windows install path %q", a.Name, a.InstallPath)
			}
		}
	})

	t.Run("macos workstation apps come from macos pool and have .app paths", func(t *testing.T) {
		r := rand.New(rand.NewSource(42))
		apps := GenerateApplicationsForSystem(r, OSInfo{Type: OSMacOS}, ArchAMD64, RoleWorkstation, "mac01", nil)
		if len(apps) < 2 {
			t.Errorf("expected at least 2 apps, got %d", len(apps))
		}
		valid := poolNames(macosWorkstationApps)
		for _, a := range apps {
			if !valid[a.Name] {
				t.Errorf("macos workstation app %q not in macosWorkstationApps pool", a.Name)
			}
			if strings.HasPrefix(a.InstallPath, `C:\`) {
				t.Errorf("macos workstation app %q has Windows install path %q", a.Name, a.InstallPath)
			}
		}
	})

	t.Run("unsupported combination returns empty slice", func(t *testing.T) {
		r := rand.New(rand.NewSource(42))
		// macOS + Server is not modeled (would warn in production).
		apps := GenerateApplicationsForSystem(r, OSInfo{Type: OSMacOS}, ArchAMD64, RoleServer, "macsrv", nil)
		if len(apps) != 0 {
			t.Errorf("unsupported os/role expected empty slice, got %d apps", len(apps))
		}
	})

	t.Run("deterministic", func(t *testing.T) {
		r1 := rand.New(rand.NewSource(99))
		r2 := rand.New(rand.NewSource(99))
		a1 := GenerateApplicationsForSystem(r1, OSInfo{Type: OSWindows}, ArchAMD64, RoleServer, "T", nil)
		a2 := GenerateApplicationsForSystem(r2, OSInfo{Type: OSWindows}, ArchAMD64, RoleServer, "T", nil)
		if len(a1) != len(a2) {
			t.Fatalf("different lengths: %d vs %d", len(a1), len(a2))
		}
		for i := range a1 {
			if a1[i].Name != a2[i].Name {
				t.Errorf("app[%d]: %q vs %q", i, a1[i].Name, a2[i].Name)
			}
		}
	})
}

func poolNames(pool []appTemplate) map[string]bool {
	m := make(map[string]bool, len(pool))
	for _, t := range pool {
		m[t.name] = true
	}
	return m
}

// Homebrew is in /opt/homebrew on Apple silicon only.
func TestThePathOfHomebrew(t *testing.T) {
	t.Parallel()
	paths := map[Arch]map[string]bool{}
	for seed := range int64(100) {
		seeds := NewSeedConfig()
		seeds.Shared = seed
		env, err := GenerateEnvironment(seeds, &EnvironmentOpts{SystemCount: 1, RequiredHosts: []HostRequirement{{OS: OSMacOS}, {OS: OSMacOS}}})
		require.NoError(t, err)
		for _, s := range env.Systems {
			for _, a := range s.Applications {
				if a.Name == "Homebrew" {
					if paths[s.Arch] == nil {
						paths[s.Arch] = map[string]bool{}
					}
					paths[s.Arch][a.InstallPath] = true
				}
			}
		}
	}
	require.Equal(t, map[Arch]map[string]bool{ArchAMD64: {"/usr/local": true}, ArchARM64: {"/opt/homebrew": true}}, paths)
}
