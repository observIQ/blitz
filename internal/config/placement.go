package config

import (
	"fmt"
	"slices"
	"time"

	"github.com/observiq/blitz/generator/f5/catalog"
	"github.com/observiq/blitz/internal/datagen"
	"github.com/observiq/blitz/internal/generator/logtypes"
)

// DescribesHost reports whether the generator's records describe one of the
// environment's hosts. Palo Alto and flow describe network devices, nop emits
// nothing, winevt has no simulated identity, F5 describes a host only for its
// NGINX products, and hardware only when it reports on a system.
func (g Generator) DescribesHost() bool {
	switch g.Type {
	case GeneratorTypePaloAlto, GeneratorTypeFlow, GeneratorTypeNop, GeneratorTypeWinevt:
		return false
	case GeneratorTypeF5:
		return g.F5.LogsFrom(catalog.HostNGINX)
	case GeneratorTypeHardware:
		return g.Hardware.MachineKind() == datagen.KindSystem
	default:
		return true
	}
}

// Application is the application whose telemetry the generator emits, or ""
// for a generator tied to none. The generator describes only hosts running it.
func (g Generator) Application() string {
	switch g.Type {
	case GeneratorTypePostgres:
		return datagen.AppPostgreSQL
	case GeneratorTypeNginx:
		return datagen.AppNginx
	case GeneratorTypeApache, GeneratorTypeApacheCombined, GeneratorTypeApacheError:
		return datagen.AppApacheHTTPServer
	case GeneratorTypeF5:
		if g.DescribesHost() {
			return datagen.AppNginx
		}
	}
	return ""
}

// OwnProgram reports whether the generator speaks for a program of the user's own
// rather than for a product. That program runs in one of the host's runtimes.
func (g Generator) OwnProgram() bool {
	switch g.Type {
	case GeneratorTypeJSON, GeneratorTypeTraces, GeneratorTypeFIX:
		return true
	default:
		return false
	}
}

// ShowsCalls reports whether the generator's records tell of the calls of its program
// to a database or cache.
func (g Generator) ShowsCalls() bool { return g.Type == GeneratorTypeTraces }

// ShowsLatency reports whether the generator's records tell how long things take, or
// how busy the machine is.
func (g Generator) ShowsLatency() bool {
	switch g.Type {
	case GeneratorTypeTraces, GeneratorTypeNginx:
		return true
	case GeneratorTypeJSON:
		return g.JSON.Type != logtypes.LogTypePII // whose durations mean nothing
	case GeneratorTypeHostMetrics:
		busy := func(s string) bool { return s == "cpu" || s == "load" || s == "process" }
		return len(g.HostMetrics.Scrapers) == 0 || slices.ContainsFunc(g.HostMetrics.Scrapers, busy)
	default:
		return false
	}
}

// ShowsErrors reports whether some of the generator's records report a failure.
// For the others an error is nothing they could show.
func (g Generator) ShowsErrors() bool {
	switch g.Type {
	case GeneratorTypeJSON, GeneratorTypeTraces, GeneratorTypeNginx, GeneratorTypeApache, GeneratorTypeApacheCombined,
		GeneratorTypeApacheError, GeneratorTypePostgres, GeneratorTypeKubernetes:
		return true
	default:
		return false
	}
}

// DescribesPlatform reports whether some of the generator's records come from
// the F5OS platform, which is not a machine of the environment.
func (g Generator) DescribesPlatform() bool {
	return g.Type == GeneratorTypeF5 && g.F5.LogsFrom(catalog.HostPlatform)
}

// HostRequirement is the host a generator can truthfully describe. Windows
// Event Log only exists on Windows; CRI-O container logs come from Linux nodes;
// hostmetrics emits the metric set of its configured OS. Server software runs
// on a server that runs applications, of any OS, and a generator for one
// application on a host running that application; other generators accept any
// system.
func (g Generator) HostRequirement() datagen.HostRequirement {
	// Server software runs on servers: never a router, workstation, or DC.
	servers := []datagen.SystemRole{datagen.RoleServer}
	var req datagen.HostRequirement
	switch g.Type {
	case GeneratorTypeWel:
		req = datagen.HostRequirement{OS: datagen.OSWindows, Roles: welRoles(g.Wel.Role)}
	case GeneratorTypeKubernetes:
		req = datagen.HostRequirement{OS: datagen.OSLinux, Roles: servers}
	case GeneratorTypeHostMetrics:
		// Validate accepts any spelling ParseOSType does; an unset os is linux.
		osType, err := datagen.ParseOSType(g.HostMetrics.OS)
		if err != nil {
			osType = datagen.OSLinux
		}
		req = datagen.HostRequirement{OS: osType}
	case GeneratorTypeApache, GeneratorTypeApacheCombined, GeneratorTypeApacheError,
		GeneratorTypeNginx, GeneratorTypePostgres, GeneratorTypeJSON,
		GeneratorTypeFIX, GeneratorTypeTraces:
		req = datagen.HostRequirement{Roles: servers, Apps: true}
	case GeneratorTypeF5:
		// The F5 generator's host identity is its NGINX Plus server, which
		// runs only on Linux or FreeBSD (NGINX technical specs).
		req = datagen.HostRequirement{OS: datagen.OSLinux, Roles: servers, Apps: true}
	}
	if app := g.Application(); app != "" {
		req.Applications = []string{app}
	}
	return req
}

// welRoles maps a WEL machine role to the host roles that emit its event
// pool. An unset role accepts any Windows role; the generator then takes its
// event pool from the host it lands on.
func welRoles(role string) []datagen.SystemRole {
	switch role {
	case "dc":
		return []datagen.SystemRole{datagen.RoleDC}
	case "member":
		return []datagen.SystemRole{datagen.RoleServer}
	case "workstation":
		return []datagen.SystemRole{datagen.RoleWorkstation}
	default:
		return []datagen.SystemRole{datagen.RoleDC, datagen.RoleServer, datagen.RoleWorkstation}
	}
}

// Load returns the generator's configured load: workers that each emit once
// every rate. It is zero for nop, which emits nothing.
func (g Generator) Load() (workers int, rate time.Duration) {
	switch g.Type {
	case GeneratorTypeJSON:
		return g.JSON.Workers, g.JSON.Rate
	case GeneratorTypeWinevt:
		return g.Winevt.Workers, g.Winevt.Rate
	case GeneratorTypePaloAlto:
		return g.PaloAlto.Workers, g.PaloAlto.Rate
	case GeneratorTypeApache:
		return g.Apache.Workers, g.Apache.Rate
	case GeneratorTypeApacheCombined:
		return g.ApacheCombined.Workers, g.ApacheCombined.Rate
	case GeneratorTypeApacheError:
		return g.ApacheError.Workers, g.ApacheError.Rate
	case GeneratorTypeNginx:
		return g.Nginx.Workers, g.Nginx.Rate
	case GeneratorTypePostgres:
		return g.Postgres.Workers, g.Postgres.Rate
	case GeneratorTypeKubernetes:
		return g.Kubernetes.Workers, g.Kubernetes.Rate
	case GeneratorTypeFile:
		return g.Filegen.Workers, g.Filegen.Rate
	case GeneratorTypeOkta:
		return g.Okta.Workers, g.Okta.Rate
	case GeneratorTypeHostMetrics:
		return 1, g.HostMetrics.Rate // its workers setting is ignored
	case GeneratorTypeHardware:
		return 1, g.Hardware.Rate
	case GeneratorTypeTraces:
		return g.Traces.Workers, g.Traces.Rate
	case GeneratorTypeWel:
		return g.Wel.Workers, g.Wel.Rate
	case GeneratorTypeFIX:
		return g.FIX.Workers, g.FIX.Rate
	case GeneratorTypeFlow:
		return g.Flow.Workers, g.Flow.Rate
	case GeneratorTypeF5:
		return g.F5.Workers, g.F5.Rate
	default:
		return 0, 0
	}
}

// explicitHostname is the generator's own setting for its host's name, or "".
// F5's hostname is not one: it names the BIG-IP device.
func (g Generator) explicitHostname() string {
	switch g.Type {
	case GeneratorTypeHostMetrics:
		return g.HostMetrics.Hostname
	case GeneratorTypeTraces:
		return g.Traces.Hostname
	case GeneratorTypeWel:
		return g.Wel.Computer
	default:
		return ""
	}
}

// Placement is a group of generators configured to share one machine.
type Placement struct {
	// Machine is the label the generators share.
	Machine string
	// Members are the generators' indexes in the list the placement was
	// resolved from, in order.
	Members []int
	// Requirement is what a host must meet to satisfy every member.
	Requirement datagen.HostRequirement
}

// Placements groups the generators that set a machine, one placement per
// label in order of first use. It errors on a placement no machine can
// satisfy.
func Placements(gens []Generator) ([]Placement, error) {
	return placements(gens, func(i int) string { return fmt.Sprintf("generators[%d]", i) })
}

// placements is Placements with entry naming generator i's place in the config
// for errors.
func placements(gens []Generator, entry func(i int) string) ([]Placement, error) {
	name := func(i int) string { return fmt.Sprintf("%s (%s)", entry(i), gens[i].Type) }
	var out []Placement
	index := map[string]int{}
	for i, g := range gens {
		if g.Machine == "" {
			continue
		}
		if !g.DescribesHost() {
			return nil, fmt.Errorf("%s cannot be placed on machine %q: it does not describe a host", name(i), g.Machine)
		}
		if h := g.explicitHostname(); h != "" {
			return nil, fmt.Errorf("%s sets both the host name %q and machine %q, whose generators share one host name: remove one", name(i), h, g.Machine)
		}
		req := g.HostRequirement()
		at, ok := index[g.Machine]
		if !ok {
			index[g.Machine] = len(out)
			out = append(out, Placement{Machine: g.Machine, Members: []int{i}, Requirement: req})
			continue
		}
		p := &out[at]
		// Check pairs before the whole, to name the two entries in conflict.
		for _, m := range p.Members {
			if _, err := gens[m].HostRequirement().Merge(req); err != nil {
				return nil, fmt.Errorf("machine %q cannot run both %s and %s: %w", g.Machine, name(m), name(i), err)
			}
		}
		merged, err := p.Requirement.Merge(req)
		if err != nil {
			// Safety net, unreachable today: with the current applications,
			// entries that each fit beside the others also fit together.
			return nil, fmt.Errorf("machine %q cannot run %s with the generators before it: %w", g.Machine, name(i), err)
		}
		p.Members, p.Requirement = append(p.Members, i), merged
	}
	return out, nil
}

// validatePlacements rejects a machine: setting no machine can satisfy.
func (c *Config) validatePlacements() error {
	if len(c.Generators) == 0 {
		_, err := placements([]Generator{c.Generator}, func(int) string { return "generator" })
		return err
	}
	// Name entries by YAML position: one that expands (comma-separated
	// hostmetrics OS values) must not shift the entries after it.
	var gens []Generator
	var position []int
	for i, entry := range c.Generators {
		for _, g := range expandGenerators([]Generator{entry}) {
			gens = append(gens, g)
			position = append(position, i)
		}
	}
	_, err := placements(gens, func(i int) string { return fmt.Sprintf("generators[%d]", position[i]) })
	return err
}
