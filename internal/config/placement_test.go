package config

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/observiq/blitz/internal/datagen"
)

// TestMachinePlacementValidation pins which placements load: generators that
// one machine can run together do, and every other placement fails validation
// naming the generators in conflict and the reason.
func TestMachinePlacementValidation(t *testing.T) {
	for name, tc := range map[string]struct{ yaml, err string }{
		"database, app, and host metrics": {yaml: `
  - {type: postgres, machine: db}
  - {type: json, machine: db}
  - {type: hostmetrics, machine: db}`},
		"every application on one machine": {yaml: `
  - {type: postgres, machine: all}
  - {type: nginx, machine: all}
  - {type: apache-error, machine: all}
  - {type: f5, machine: all}
  - {type: kubernetes, machine: all}`},
		"postgres on freebsd": {yaml: `
  - {type: postgres, machine: db}
  - {type: hostmetrics, machine: db, hostmetrics: {os: freebsd}}`},
		"conflicting generators on different machines": {yaml: `
  - {type: wel, machine: win}
  - {type: postgres, machine: lin}`},
		"windows with linux": {yaml: `
  - {type: json}
  - {type: wel, machine: m1}
  - {type: json, machine: m1}
  - {type: kubernetes, machine: m1}`,
			err: `machine "m1" cannot run both generators[1] (wel) and generators[3] (kubernetes): one needs windows and the other linux`},
		"windows with an application it cannot run": {yaml: `
  - {type: wel, machine: m1}
  - {type: postgres, machine: m1}`,
			err: `machine "m1" cannot run both generators[0] (wel) and generators[1] (postgres): no windows server runs PostgreSQL`},
		"domain controller with server software": {yaml: `
  - {type: wel, machine: m1, wel: {role: dc}}
  - {type: json, machine: m1}`,
			err: `generators[0] (wel) and generators[1] (json): one needs a dc and the other a server`},
		"one entry spanning several oses": {yaml: `
  - {type: json}
  - {type: hostmetrics, machine: m1, hostmetrics: {os: "linux,windows"}}`,
			err: `machine "m1" cannot run both generators[1] (hostmetrics) and generators[1] (hostmetrics): one needs linux and the other windows`},
		"palo alto": {yaml: `
  - {type: palo-alto, machine: m1}`,
			err: `generators[0] (palo-alto) cannot be placed on machine "m1": it does not describe a host`},
		"flow": {yaml: "\n  - {type: flow, machine: m1}", err: `generators[0] (flow) cannot be placed`},
		"hardware beside its host": {yaml: `
  - {type: postgres, machine: m1}
  - {type: hardware, machine: m1}`},
		"hardware of an appliance": {yaml: `
  - {type: hardware, machine: m1, hardware: {kind: mainframe}}`,
			err: `generators[0] (hardware) cannot be placed on machine "m1": it does not describe a host`},
		"nop":    {yaml: "\n  - {type: nop, machine: m1}", err: `generators[0] (nop) cannot be placed`},
		"winevt": {yaml: "\n  - {type: winevt, machine: m1}", err: `generators[0] (winevt) cannot be placed`},
		"f5 without an nginx product": {yaml: `
  - {type: f5, machine: m1, f5: {enabledProducts: [asm, f5os]}}`,
			err: `generators[0] (f5) cannot be placed`},
		"f5 with an nginx product and a device hostname": {yaml: `
  - {type: f5, machine: m1, f5: {enabledProducts: [asm, nginx-plus], hostname: lb-1}}`},
		"hostmetrics hostname": {yaml: `
  - {type: postgres, machine: m1}
  - {type: hostmetrics, machine: m1, hostmetrics: {hostname: other}}`,
			err: `generators[1] (hostmetrics) sets both the host name "other" and machine "m1", whose generators share one host name: remove one`},
		"traces hostname": {yaml: `
  - {type: traces, machine: m1, traces: {hostname: other}}`, err: `sets both the host name "other"`},
		"wel computer": {yaml: `
  - {type: wel, machine: m1, wel: {computer: other}}`, err: `sets both the host name "other"`},
	} {
		t.Run(name, func(t *testing.T) {
			err := loadLikeCLI(t, "generators:"+tc.yaml+"\n", nil).Validate()
			if tc.err == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tc.err)
		})
	}
}

// TestMachineOnTheSingularGenerator pins that the singular form checks its
// machine the same way, naming the entry as written.
func TestMachineOnTheSingularGenerator(t *testing.T) {
	cfg := loadLikeCLI(t, "generator: {type: postgres, machine: db}\n", nil)
	require.NoError(t, cfg.Validate())
	require.Equal(t, "db", cfg.EffectiveGenerators()[0].Machine)
	cfg = loadLikeCLI(t, "generator: {type: flow, machine: db}\n", nil)
	require.ErrorContains(t, cfg.Validate(), `generator (flow) cannot be placed on machine "db"`)
}

// TestPlacementsGroupInConfigOrder pins the resolved placements: one per
// machine label in order of first use, with its members and the requirement
// that satisfies them all.
func TestPlacementsGroupInConfigOrder(t *testing.T) {
	got, err := Placements([]Generator{
		{Type: GeneratorTypePostgres, Machine: "b"},
		{Type: GeneratorTypeNginx},
		{Type: GeneratorTypeOkta, Machine: "a"},
		{Type: GeneratorTypeHostMetrics, Machine: "b"},
	})
	require.NoError(t, err)
	require.Equal(t, []Placement{
		{Machine: "b", Members: []int{0, 3}, Requirement: datagen.HostRequirement{
			OS: datagen.OSLinux, Roles: []datagen.SystemRole{datagen.RoleServer}, Apps: true, Applications: []string{datagen.AppPostgreSQL}}},
		{Machine: "a", Members: []int{2}},
	}, got)
}

// TestGeneratorApplications pins the application each generator binds to.
func TestGeneratorApplications(t *testing.T) {
	want := map[GeneratorType][]string{
		GeneratorTypePostgres:       {datagen.AppPostgreSQL},
		GeneratorTypeNginx:          {datagen.AppNginx},
		GeneratorTypeF5:             {datagen.AppNginx},
		GeneratorTypeApache:         {datagen.AppApacheHTTPServer},
		GeneratorTypeApacheCombined: {datagen.AppApacheHTTPServer},
		GeneratorTypeApacheError:    {datagen.AppApacheHTTPServer},
	}
	for _, typ := range allGeneratorTypes {
		require.Equal(t, want[typ], Generator{Type: typ}.HostRequirement().Applications, "%s", typ)
	}
	bigIP := Generator{Type: GeneratorTypeF5, F5: F5GeneratorConfig{EnabledProducts: []string{"asm"}}}
	require.Empty(t, bigIP.HostRequirement().Applications)
}

var allGeneratorTypes = []GeneratorType{
	GeneratorTypeNop, GeneratorTypeJSON, GeneratorTypeWinevt, GeneratorTypePaloAlto, GeneratorTypeApache,
	GeneratorTypeApacheCombined, GeneratorTypeApacheError, GeneratorTypeNginx, GeneratorTypePostgres,
	GeneratorTypeKubernetes, GeneratorTypeFile, GeneratorTypeOkta, GeneratorTypeHostMetrics, GeneratorTypeTraces,
	GeneratorTypeWel, GeneratorTypeFIX, GeneratorTypeFlow, GeneratorTypeF5, GeneratorTypeHardware,
}

// TestGeneratorLoad pins that every generator reports its own workers and
// rate, with one worker for hostmetrics, which ignores its workers setting.
func TestGeneratorLoad(t *testing.T) {
	const w, r = 3, 7 * time.Second
	g := Generator{
		JSON: JSONGeneratorConfig{Workers: w, Rate: r}, Winevt: WinevtGeneratorConfig{Workers: w, Rate: r},
		PaloAlto: PaloAltoGeneratorConfig{Workers: w, Rate: r}, Apache: ApacheGeneratorConfig{Workers: w, Rate: r},
		ApacheCombined: ApacheCombinedGeneratorConfig{Workers: w, Rate: r}, ApacheError: ApacheErrorGeneratorConfig{Workers: w, Rate: r},
		Nginx: NginxGeneratorConfig{Workers: w, Rate: r}, Postgres: PostgresGeneratorConfig{Workers: w, Rate: r},
		Kubernetes: KubernetesGeneratorConfig{Workers: w, Rate: r}, Filegen: FileGeneratorConfig{Workers: w, Rate: r},
		Okta: OktaGeneratorConfig{Workers: w, Rate: r}, HostMetrics: HostMetricsGeneratorConfig{Workers: w, Rate: r},
		Traces: TracesGeneratorConfig{Workers: w, Rate: r}, Wel: WelGeneratorConfig{Workers: w, Rate: r},
		FIX: FIXGeneratorConfig{Workers: w, Rate: r}, Flow: FlowGeneratorConfig{Workers: w, Rate: r}, F5: F5GeneratorConfig{Workers: w, Rate: r},
		Hardware: HardwareGeneratorConfig{Rate: r},
	}
	for _, typ := range allGeneratorTypes {
		g.Type = typ
		wantWorkers, wantRate := w, r
		switch typ {
		case GeneratorTypeHostMetrics, GeneratorTypeHardware:
			wantWorkers = 1
		case GeneratorTypeNop:
			wantWorkers, wantRate = 0, 0
		}
		workers, rate := g.Load()
		require.Equal(t, wantWorkers, workers, "%s", typ)
		require.Equal(t, wantRate, rate, "%s", typ)
	}
}
