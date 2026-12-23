package hardware

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"math"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/internal/condition"
	"github.com/observiq/blitz/internal/datagen"
	"github.com/observiq/blitz/internal/generator/workload"
)

var start = time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)

const machineID = "system/web-01"

// server is a machine with n power supplies, on the feeds a and b in turn, or all
// on a, of which it needs half.
func server(n int, feeds ...string) *datagen.Hardware {
	h := &datagen.Hardware{
		Vendor: "Dell", Model: "PowerEdge R760", ManagementController: "iDRAC9",
		SuppliesNeeded: max(1, n/2), MinWatts: 200, MaxWatts: 600, InletMinCelsius: 10, InletMaxCelsius: 35,
	}
	add := func(c datagen.Component) { h.Components = append(h.Components, c) }
	for i := range n {
		id := fmt.Sprintf("psu-%d", i+1)
		add(datagen.Component{ID: id, Type: datagen.ComponentPowerSupply, Feed: feeds[i%len(feeds)], Watts: 800, Model: "P800"})
		add(datagen.Component{ID: id + "-fan", Type: datagen.ComponentFan, Parent: id})
		add(datagen.Component{ID: id + "-voltage", Type: datagen.ComponentVoltage, Name: "input", Parent: id, Volts: 230})
	}
	for i := range 4 {
		add(datagen.Component{ID: fmt.Sprintf("fan-%d", i+1), Type: datagen.ComponentFan})
	}
	add(datagen.Component{ID: "cpu-1", Type: datagen.ComponentCPU})
	add(datagen.Component{ID: "dimm-1", Type: datagen.ComponentMemory, Bytes: 16 << 30})
	add(datagen.Component{ID: "raid-1", Type: datagen.ComponentDiskController, Model: "PERC H755"})
	add(datagen.Component{ID: "raid-1-battery", Type: datagen.ComponentBattery, Parent: "raid-1"})
	add(datagen.Component{ID: "volume-1", Type: datagen.ComponentLogicalDisk, Parent: "raid-1", Bytes: 5e11, RAIDLevel: "1"})
	add(datagen.Component{ID: "disk-1", Type: datagen.ComponentPhysicalDisk, Parent: "raid-1", Bytes: 5e11})
	add(datagen.Component{ID: "disk-2", Type: datagen.ComponentPhysicalDisk, Parent: "raid-1", Bytes: 5e11})
	add(datagen.Component{ID: "eth0", Type: datagen.ComponentNetwork})
	add(datagen.Component{ID: "cpu-1-temperature", Type: datagen.ComponentTemperature, Name: "cpu", Parent: "cpu-1"})
	add(datagen.Component{ID: "inlet-temperature", Type: datagen.ComponentTemperature, Name: "inlet"})
	add(datagen.Component{ID: "chassis-temperature", Type: datagen.ComponentTemperature, Name: "chassis"})
	return h
}

func machineOf(h *datagen.Hardware) datagen.Machine {
	return datagen.Machine{ID: machineID, Kind: datagen.KindSystem, Identity: &datagen.SystemIdentity{
		Hostname: "web-01", Interfaces: []datagen.NetworkInterface{{Name: "eth0", MACAddress: "02:00:00:00:00:01"}}, Hardware: h,
	}}
}

// rig is a machine to which the effects happen.
type rig struct {
	m     *machine
	clock *clockwork.FakeClock
}

func newRig(m datagen.Machine, effects ...condition.Effect) *rig {
	clock := clockwork.NewFakeClockAt(start)
	// One that does nothing, so that there is always a hook.
	effects = append(effects, condition.Effect{Target: datagen.Endpoint{MachineID: "none"}})
	for i := range effects[:len(effects)-1] {
		effects[i].Target.MachineID = m.ID
	}
	return &rig{newMachine(m, condition.NewSet(zap.NewNop(), clock, effects).Hook(datagen.Endpoint{MachineID: m.ID}), longAgo), clock}
}

func after(d time.Duration) time.Time { return start.Add(d) }

// longAgo is a launch after which the devices have been up for a month.
var longAgo = start.Add(-30 * 24 * time.Hour)

func failing(id string) condition.Effect {
	return condition.Effect{Component: id, Health: condition.HealthFailed}
}

// readings are the points of one scrape, by metric name and hw.id. hw.status is
// by the state that holds, in status.
type readings struct {
	t      *testing.T
	points []embed.MetricPoint
	values map[string]float64
	status map[string]string
}

func (r *rig) read(t *testing.T) readings {
	t.Helper()
	out := readings{t: t, points: r.m.points(map[string]any{"host.name": "web-01"}), values: map[string]float64{}, status: map[string]string{}}
	for _, p := range out.points {
		a := p.Metadata.Attributes
		if p.Name == "hw.status" {
			if *p.IntValue == 1 {
				require.Empty(t, out.status[a["hw.id"]], "%s is in one state", a["hw.id"])
				out.status[a["hw.id"]] = a["hw.state"]
			}
			continue
		}
		key := p.Name + " " + a["hw.id"]
		if l := a["hw.limit_type"]; l != "" {
			key += " " + l
		}
		require.NotContains(t, out.values, key)
		out.values[key] = value(p)
	}
	return out
}

func value(p embed.MetricPoint) float64 {
	if p.IntValue != nil {
		return float64(*p.IntValue)
	}
	return *p.DoubleValue
}

func (r readings) get(name, id string) float64 {
	r.t.Helper()
	require.Contains(r.t, r.values, name+" "+id)
	return r.values[name+" "+id]
}

// Every way to lose power that the supplies of a machine can meet.
func TestPowerSuppliesShareTheLoad(t *testing.T) {
	feed := func(id string) condition.Effect { return condition.Effect{Feed: id} }
	for name, tc := range map[string]struct {
		hardware *datagen.Hardware
		effects  []condition.Effect
		live     []string
		failed   []string // supplies
		dark     []string // supplies without input
	}{
		"one":                               {server(1, "a"), nil, []string{"psu-1"}, nil, nil},
		"two":                               {server(2, "a", "b"), nil, []string{"psu-1", "psu-2"}, nil, nil},
		"four":                              {server(4, "a", "b"), nil, []string{"psu-1", "psu-2", "psu-3", "psu-4"}, nil, nil},
		"two, one failed":                   {server(2, "a", "b"), []condition.Effect{failing("psu-1")}, []string{"psu-2"}, []string{"psu-1"}, nil},
		"two, a feed off":                   {server(2, "a", "b"), []condition.Effect{feed("a")}, []string{"psu-2"}, nil, []string{"psu-1"}},
		"four, a feed off":                  {server(4, "a", "b"), []condition.Effect{feed("b")}, []string{"psu-1", "psu-3"}, nil, []string{"psu-2", "psu-4"}},
		"four, a feed and one opposite":     {server(4, "a", "b"), []condition.Effect{feed("a"), failing("psu-2")}, []string{"psu-4"}, []string{"psu-2"}, []string{"psu-1", "psu-3"}},
		"four, a feed and one on that feed": {server(4, "a", "b"), []condition.Effect{feed("a"), failing("psu-1")}, []string{"psu-2", "psu-4"}, []string{"psu-1"}, []string{"psu-3"}},
		"two on one feed, one failed":       {server(2, "a"), []condition.Effect{failing("psu-2")}, []string{"psu-1"}, []string{"psu-2"}, nil},
		"one, the other feed off":           {server(1, "a"), []condition.Effect{feed("b")}, []string{"psu-1"}, nil, nil},
		"nothing left":                      {server(2, "a"), []condition.Effect{feed("a")}, nil, nil, []string{"psu-1", "psu-2"}},
	} {
		t.Run(name, func(t *testing.T) {
			got := newRig(machineOf(tc.hardware), tc.effects...).read(t)
			total := 0.0
			for _, c := range tc.hardware.OfType(datagen.ComponentPowerSupply) {
				usage := got.get("hw.power_supply.usage", c.ID)
				total += usage
				require.InDelta(t, usage/800, got.get("hw.power_supply.utilization", c.ID), 0.001)
				require.Equal(t, 800.0, got.get("hw.power_supply.limit", c.ID+" max"))
				volts, wantStatus, wantInput := got.get("hw.voltage", c.ID+"-voltage"), "ok", "ok"
				switch {
				case slices.Contains(tc.failed, c.ID):
					wantStatus = "failed"
				case slices.Contains(tc.dark, c.ID):
					wantStatus = "degraded"
				}
				if off := slices.ContainsFunc(tc.effects, func(e condition.Effect) bool { return e.Feed == c.Feed && c.Feed != "" }); off {
					wantInput = "failed"
					require.Zero(t, volts)
				} else {
					require.InDelta(t, 230, volts, 4, "a failed supply still has its input")
				}
				require.Equal(t, wantStatus, got.status[c.ID], c.ID)
				require.Equal(t, wantInput, got.status[c.ID+"-voltage"], c.ID)
				if slices.Contains(tc.live, c.ID) {
					require.InDelta(t, got.get("hw.host.power", "host")/float64(len(tc.live)), usage, 0.1)
					require.Positive(t, got.get("hw.fan.speed_ratio", c.ID+"-fan"))
				} else {
					require.Zero(t, usage)
					require.Zero(t, got.get("hw.fan.speed_ratio", c.ID+"-fan"))
				}
			}
			if len(tc.live) > 0 {
				require.InDelta(t, got.get("hw.host.power", "host"), total, 0.3, "the load moves to the others")
			}
		})
	}
}

func TestPowerFollowsTheLoad(t *testing.T) {
	r := newRig(machineOf(server(2, "a", "b")), condition.Effect{From: after(time.Hour), Latency: 1.4})
	load := workload.Of(machineID)
	for range 60 {
		share := load.At(r.clock.Now(), r.m.source.Hook.Now())
		require.InDelta(t, 200+400*share, r.read(t).get("hw.host.power", "host"), 0.05)
		r.clock.Advance(2 * time.Minute)
	}
}

func TestAFailedFanRaisesTheTemperature(t *testing.T) {
	healthy := newRig(machineOf(server(2, "a", "b"))).read(t)
	previous := healthy
	var effects []condition.Effect
	for failed := 1; failed <= 4; failed++ {
		effects = append(effects, failing(fmt.Sprintf("fan-%d", failed)))
		got := newRig(machineOf(server(2, "a", "b")), effects...).read(t)
		require.Equal(t, "failed", got.status[fmt.Sprintf("fan-%d", failed)])
		require.Zero(t, got.get("hw.fan.speed_ratio", fmt.Sprintf("fan-%d", failed)))
		for other := failed + 1; other <= 4; other++ {
			id := fmt.Sprintf("fan-%d", other)
			require.Equal(t, "ok", got.status[id])
			require.Greater(t, got.get("hw.fan.speed_ratio", id), healthy.get("hw.fan.speed_ratio", id))
			require.LessOrEqual(t, got.get("hw.fan.speed_ratio", id), 1.0)
		}
		for _, id := range []string{"cpu-1-temperature", "chassis-temperature"} {
			require.Greater(t, got.get("hw.temperature", id), previous.get("hw.temperature", id), "%d fans failed", failed)
		}
		require.Equal(t, healthy.get("hw.temperature", "inlet-temperature"), got.get("hw.temperature", "inlet-temperature"), "the room is as it was")
		previous = got
	}

	worn := newRig(machineOf(server(2, "a", "b")), condition.Effect{Component: "fan-1", Health: condition.HealthPredictedFailure}).read(t)
	require.Equal(t, "degraded", worn.status["fan-1"], "a fan has no state of predicted failure")
	require.Less(t, worn.get("hw.fan.speed_ratio", "fan-1"), healthy.get("hw.fan.speed_ratio", "fan-1"))
	require.Greater(t, worn.get("hw.fan.speed_ratio", "fan-2"), healthy.get("hw.fan.speed_ratio", "fan-2"))
}

// A 3PAR has no other fans than those in its power supplies.
func TestSupplyFansCoolAMachineWithoutOthers(t *testing.T) {
	h := server(2, "a", "b")
	h.Components = slices.DeleteFunc(h.Components, func(c datagen.Component) bool { return c.Type == datagen.ComponentFan && c.Parent == "" })
	healthy := newRig(machineOf(h)).read(t)
	got := newRig(machineOf(h), failing("psu-1-fan")).read(t)
	require.Greater(t, got.get("hw.temperature", "chassis-temperature"), healthy.get("hw.temperature", "chassis-temperature"))
	require.Equal(t, "degraded", got.status["psu-1"], "its own fan is part of it")
	require.Equal(t, "ok", got.status["psu-2"])
	require.Positive(t, got.get("hw.power_supply.usage", "psu-1"), "it works on")
}

func TestComponentsShowInWhatDependsOnThem(t *testing.T) {
	h := server(1, "a")
	ok := newRig(machineOf(h)).read(t)
	for _, c := range h.Components {
		require.Equal(t, "ok", ok.status[c.ID], c.ID)
	}
	require.Equal(t, 1.0, ok.get("hw.battery.charge", "raid-1-battery"))
	require.Equal(t, 1.0, ok.get("hw.network.up", "eth0"))
	require.Equal(t, 5e11, ok.get("hw.physical_disk.size", "disk-1"))
	require.Equal(t, 5e11, ok.get("hw.logical_disk.limit", "volume-1"))
	require.Equal(t, float64(16<<30), ok.get("hw.memory.size", "dimm-1"))
	require.Equal(t, 35.0, ok.get("hw.temperature.limit", "inlet-temperature high.degraded"))
	require.Equal(t, 10.0, ok.get("hw.temperature.limit", "inlet-temperature low.degraded"))
	require.Equal(t, 230.0, ok.get("hw.voltage.nominal", "psu-1-voltage"))
	require.Equal(t, ok.get("hw.temperature", "inlet-temperature"), ok.get("hw.host.ambient_temperature", "host"))

	for name, tc := range map[string]struct {
		effects []condition.Effect
		status  map[string]string
		values  map[string]float64
	}{
		"a disk":            {[]condition.Effect{failing("disk-1")}, map[string]string{"disk-1": "failed", "disk-2": "ok", "volume-1": "degraded"}, nil},
		"both disks":        {[]condition.Effect{failing("disk-1"), failing("disk-2")}, map[string]string{"volume-1": "failed", "raid-1": "ok"}, nil},
		"the controller":    {[]condition.Effect{failing("raid-1")}, map[string]string{"raid-1": "failed", "volume-1": "failed", "disk-1": "ok"}, nil},
		"a disk to replace": {[]condition.Effect{{Component: "disk-1", Health: condition.HealthPredictedFailure}}, map[string]string{"disk-1": "predicted_failure", "volume-1": "ok"}, nil},
		"the battery":       {[]condition.Effect{failing("raid-1-battery")}, map[string]string{"raid-1-battery": "failed"}, map[string]float64{"hw.battery.charge raid-1-battery": 0}},
		"a worn battery":    {[]condition.Effect{{Component: "raid-1-battery", Health: condition.HealthDegraded}}, map[string]string{"raid-1-battery": "degraded"}, map[string]float64{"hw.battery.charge raid-1-battery": 0.5}},
		"the port":          {[]condition.Effect{failing("eth0")}, map[string]string{"eth0": "failed"}, map[string]float64{"hw.network.up eth0": 0}},
		"a memory module":   {[]condition.Effect{{Component: "dimm-1", Health: condition.HealthDegraded}}, map[string]string{"dimm-1": "degraded"}, nil},
		"a sensor":          {[]condition.Effect{failing("cpu-1-temperature")}, map[string]string{"cpu-1-temperature": "failed", "cpu-1": "ok"}, nil},
		"a supply":          {[]condition.Effect{failing("psu-1")}, map[string]string{"psu-1": "failed", "psu-1-fan": "degraded"}, map[string]float64{"hw.fan.speed_ratio psu-1-fan": 0}},
		"unknown":           {[]condition.Effect{failing("gpu-1")}, map[string]string{"cpu-1": "ok"}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			got := newRig(machineOf(h), tc.effects...).read(t)
			for id, want := range tc.status {
				require.Equal(t, want, got.status[id], id)
			}
			for key, want := range tc.values {
				require.Equal(t, want, got.values[key], key)
			}
		})
	}
}

// The counters do not begin anew because of an effect that holds from the start.
func TestAnEffectWithoutABeginningKeepsTheCounters(t *testing.T) {
	want := startOf(newRig(machineOf(server(1, "a"))).read(t), "hw.host.energy")
	require.False(t, want.IsZero())
	require.Equal(t, want, startOf(newRig(machineOf(server(1, "a")), condition.Effect{Rate: 2}).read(t), "hw.host.energy"))
}

// hw.host.energy has to be the exact sum of hw.host.power, whatever happens.
func TestEnergyIsTheSumOfPower(t *testing.T) {
	outage := func(e condition.Effect) condition.Effect {
		e.From, e.Until = after(10*time.Minute), after(20*time.Minute)
		return e
	}
	for name, tc := range map[string]struct {
		effect        condition.Effect
		noController  bool
		silent, fresh bool // during the outage, and whether counting begins anew after it
	}{
		"strain":                   {outage(condition.Effect{Latency: 1.5}), false, false, false},
		"the system reboots":       {outage(condition.Effect{Absent: true}), false, false, false},
		"no network":               {outage(condition.Effect{Absent: true, Isolated: true}), false, true, false},
		"no power":                 {outage(condition.Effect{PowerLost: true}), false, true, true},
		"a reboot, no controller":  {outage(condition.Effect{Absent: true}), true, true, true},
		"no network or controller": {outage(condition.Effect{Absent: true, Isolated: true}), true, true, false},
	} {
		t.Run(name, func(t *testing.T) {
			h := server(2, "a", "b")
			if tc.noController {
				h.ManagementController = ""
			}
			r := newRig(machineOf(h), tc.effect)
			first := r.read(t)
			sum, last := first.get("hw.host.energy", "host"), first.get("hw.host.power", "host")
			began := startOf(first, "hw.host.energy")
			require.True(t, began.Before(start))
			require.InDelta(t, 350*start.Sub(began).Seconds(), sum, 100*start.Sub(began).Seconds(), "it has counted since then")
			const step = time.Second
			for at := step; at <= 30*time.Minute; at += step {
				r.clock.Advance(step)
				if tc.silent && !r.clock.Now().Before(tc.effect.From) && r.clock.Now().Before(tc.effect.Until) {
					if !tc.fresh { // it runs on, and nobody sees it
						power := 200 + 400*workload.Of(machineID).At(r.clock.Now(), &condition.State{Rate: 1, Latency: 1})
						sum, last = sum+(last+power)/2, power
					}
					continue
				}
				got := r.read(t)
				if tc.fresh && r.clock.Now().Equal(tc.effect.Until) {
					sum, last = 0, got.get("hw.host.power", "host")
					require.Equal(t, tc.effect.Until, startOf(got, "hw.host.energy"))
				} else {
					power := got.get("hw.host.power", "host")
					edge := r.clock.Now().Equal(tc.effect.From) || r.clock.Now().Equal(tc.effect.Until)
					if edge { // the old power held up to now
						sum += last
					} else {
						sum += (last + power) / 2
					}
					last = power
				}
				energy := got.get("hw.host.energy", "host")
				require.InDelta(t, sum, energy, 60, "at %s", at)
				sum = min(max(sum, energy-1), energy+1) // no error adds up
				if !tc.fresh {
					require.Equal(t, began, startOf(got, "hw.host.energy"))
				}
			}
		})
	}
}

func TestCountersBeforeTheirTime(t *testing.T) {
	clock := clockwork.NewFakeClockAt(time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC))
	set := condition.NewSet(zap.NewNop(), clock, []condition.Effect{{Target: datagen.Endpoint{MachineID: "none"}}})
	r := &rig{newMachine(machineOf(server(1, "a")), set.Hook(datagen.Endpoint{MachineID: machineID}), longAgo), clock}
	got := r.read(t)
	require.Zero(t, got.get("hw.host.energy", "host"))
	require.Equal(t, clock.Now(), startOf(got, "hw.host.energy"))
}

func startOf(r readings, name string) time.Time {
	for _, p := range r.points {
		if p.Name == name {
			return p.Metadata.StartTime
		}
	}
	return time.Time{}
}

func TestErrorsCountWhileAComponentWears(t *testing.T) {
	h := server(1, "a")
	h.ManagementController = ""
	r := newRig(machineOf(h),
		condition.Effect{From: after(time.Hour), Until: after(3 * time.Hour), Component: "disk-1", Health: condition.HealthPredictedFailure},
		condition.Effect{From: after(3 * time.Hour), Until: after(4 * time.Hour), Component: "disk-1", Health: condition.HealthFailed},
		condition.Effect{From: after(time.Hour), Until: after(3 * time.Hour), Component: "dimm-1", Health: condition.HealthDegraded},
		condition.Effect{From: after(6 * time.Hour), Until: after(6*time.Hour + time.Minute), Absent: true},
	)
	counter := func(id string) (n float64, kind string, since time.Time) {
		for _, p := range r.read(t).points {
			if a := p.Metadata.Attributes; p.Name == "hw.errors" && a["hw.id"] == id {
				return value(p), a["error.type"], p.Metadata.StartTime
			}
		}
		t.Fatalf("no hw.errors of %s", id)
		return 0, "", time.Time{}
	}
	n, kind, began := counter("disk-1")
	require.Zero(t, n)
	require.Empty(t, kind, "no error, no type")

	r.clock.Advance(90 * time.Minute)
	some, kind, since := counter("disk-1")
	require.Positive(t, some)
	require.Equal(t, "bad_sector", kind)
	require.Equal(t, began, since)
	r.clock.Advance(time.Hour)
	more, _, _ := counter("disk-1")
	require.InDelta(t, 3*some, more, 1)

	r.clock.Advance(time.Hour)
	last, kind, since := counter("disk-1")
	require.InDelta(t, 4*some, last, 1, "the broken disk keeps what it has counted until it is replaced")
	require.Equal(t, "bad_sector", kind)
	require.Equal(t, began, since)

	r.clock.Advance(time.Hour)
	n, kind, since = counter("disk-1")
	require.Zero(t, n, "the new disk has none")
	require.Empty(t, kind)
	require.Equal(t, after(4*time.Hour), since)
	kept, kind, since := counter("dimm-1")
	require.InDelta(t, 4*some, kept, 1, "it works again, and what was counted stays")
	require.Equal(t, "corrected", kind)
	require.Equal(t, began, since)

	r.clock.Advance(2 * time.Hour)
	n, _, since = counter("dimm-1")
	require.Zero(t, n, "a reboot clears the counters of a device without a controller")
	require.Equal(t, after(6*time.Hour+time.Minute), since)
}

// states is every state that a component of a type can have, from the tables of
// hw.status in the conventions.
var states = map[string][]string{
	"battery":         {"ok", "degraded", "failed", "charging", "discharging"},
	"cpu":             {"ok", "degraded", "failed", "predicted_failure"},
	"disk_controller": {"ok", "degraded", "failed"},
	"fan":             {"ok", "degraded", "failed"},
	"logical_disk":    {"ok", "degraded", "failed"},
	"memory":          {"ok", "degraded", "failed", "predicted_failure"},
	"network":         {"ok", "degraded", "failed"},
	"physical_disk":   {"ok", "degraded", "failed", "predicted_failure"},
	"power_supply":    {"ok", "degraded", "failed"},
	"temperature":     {"ok", "degraded", "failed"},
	"voltage":         {"ok", "degraded", "failed"},
}

// conventions has the unit and instrument of each metric, from the same pages.
var conventions = map[string]struct {
	unit string
	typ  embed.MetricType
}{
	"hw.status":                   {"1", embed.MetricTypeSum},
	"hw.errors":                   {"{error}", embed.MetricTypeCounter},
	"hw.host.energy":              {"J", embed.MetricTypeCounter},
	"hw.host.power":               {"W", embed.MetricTypeGauge},
	"hw.host.ambient_temperature": {"Cel", embed.MetricTypeGauge},
	"hw.battery.charge":           {"1", embed.MetricTypeGauge},
	"hw.fan.speed_ratio":          {"1", embed.MetricTypeGauge},
	"hw.logical_disk.limit":       {"By", embed.MetricTypeSum},
	"hw.memory.size":              {"By", embed.MetricTypeSum},
	"hw.network.up":               {"1", embed.MetricTypeSum},
	"hw.physical_disk.size":       {"By", embed.MetricTypeSum},
	"hw.power_supply.limit":       {"W", embed.MetricTypeSum},
	"hw.power_supply.usage":       {"W", embed.MetricTypeSum},
	"hw.power_supply.utilization": {"1", embed.MetricTypeGauge},
	"hw.temperature":              {"Cel", embed.MetricTypeGauge},
	"hw.temperature.limit":        {"Cel", embed.MetricTypeGauge},
	"hw.voltage":                  {"V", embed.MetricTypeGauge},
	"hw.voltage.nominal":          {"V", embed.MetricTypeGauge},
}

func TestMetricsFollowTheConventions(t *testing.T) {
	seen := map[string]bool{}
	types := map[string]map[string]bool{}
	for _, m := range fleet(t, 40).Machines() {
		for _, p := range newRig(m).read(t).points {
			want, ok := conventions[p.Name]
			require.True(t, ok, "%s is no metric of the conventions", p.Name)
			seen[p.Name] = true
			require.Equal(t, want.unit, p.Unit, p.Name)
			require.Equal(t, want.typ, p.Type, p.Name)
			require.NotEmpty(t, p.Description, p.Name)
			require.Equal(t, start, p.Metadata.Timestamp)
			require.Equal(t, want.typ == embed.MetricTypeCounter, !p.Metadata.StartTime.IsZero(), p.Name)
			a := p.Metadata.Attributes
			require.NotEmpty(t, a["hw.id"], p.Name)
			for k, v := range a {
				require.NotEmpty(t, v, "%s %s", p.Name, k)
			}
			if p.Name == "hw.status" || p.Name == "hw.errors" {
				require.Contains(t, states, a["hw.type"])
			}
			if p.Name == "hw.status" {
				if types[a["hw.type"]] == nil {
					types[a["hw.type"]] = map[string]bool{}
				}
				types[a["hw.type"]][a["hw.state"]] = true
			}
		}
	}
	require.Len(t, seen, len(conventions), "every metric comes up")
	for typ, want := range states {
		require.ElementsMatch(t, want, slices.Collect(maps.Keys(types[typ])), typ)
	}
}

func fleet(t testing.TB, systems int) *datagen.Environment {
	t.Helper()
	seeds := datagen.NewSeedConfig()
	seeds.Shared = 7
	env, err := datagen.GenerateEnvironment(seeds, &datagen.EnvironmentOpts{
		SystemCount: systems, StorageSystemCount: 8, NetworkSystemCount: 12, ObjectStoreCount: 1, BackupApplianceCount: 4,
		HCINodeCount: 4, MainframeCount: 1, EdgeGatewayCount: 1, Now: start,
	})
	require.NoError(t, err)
	return env
}

// Everything that a machine is built from shows, in every kind of machine, and
// the values are plausible at any time.
func TestEveryComponentOfEveryMachineShows(t *testing.T) {
	kinds := map[datagen.MachineKind]bool{}
	for _, m := range fleet(t, 40).Machines() {
		r := newRig(m)
		kinds[m.Kind] = true
		for range 5 {
			got := r.read(t)
			components := 0
			for _, h := range m.Hardware() {
				components += len(h.Components)
				for _, c := range h.Components {
					require.Equal(t, "ok", got.status[c.ID], "%s %s", m.ID, c.ID)
				}
			}
			require.Len(t, got.status, components)
			require.Equal(t, components, r.m.components())
			for key, v := range got.values {
				name, _, _ := strings.Cut(key, " ")
				require.False(t, math.IsNaN(v) || math.IsInf(v, 0), key)
				switch name {
				case "hw.temperature", "hw.host.ambient_temperature":
					require.True(t, v >= 10 && v <= 90, "%s %s: %v", m.ID, key, v)
				case "hw.fan.speed_ratio", "hw.power_supply.utilization":
					require.True(t, v > 0 && v <= 1, "%s %s: %v", m.ID, key, v)
				}
			}
			r.clock.Advance(5 * time.Hour)
		}
	}
	require.Len(t, kinds, 8)
}

// docs/generator/hardware.md says how many points a scrape of each kind can have.
func TestTheDocsHaveTheNumberOfPoints(t *testing.T) {
	doc, err := os.ReadFile("../../docs/generator/hardware.md")
	require.NoError(t, err)
	seeds := datagen.NewSeedConfig()
	seeds.Shared = 7
	env, err := datagen.GenerateEnvironment(seeds, &datagen.EnvironmentOpts{
		SystemCount: 400, StorageSystemCount: 1000, NetworkSystemCount: 200, BackupApplianceCount: 100,
		HCINodeCount: 2000, MainframeCount: 30, Now: start,
	})
	require.NoError(t, err)
	most := map[datagen.MachineKind]int{}
	for _, m := range env.Machines() {
		if len(m.Hardware()) > 0 {
			most[m.Kind] = max(most[m.Kind], len(newRig(m).m.points(nil)))
		}
	}
	for kind, points := range most {
		row := regexp.MustCompile("(?m)^\\| `" + string(kind) + "` \\| (up to about )?(\\d+)").FindSubmatch(doc)
		require.NotNil(t, row, kind)
		documented, err := strconv.Atoi(string(row[2]))
		require.NoError(t, err)
		if len(row[1]) == 0 {
			assert.Equal(t, points, documented, kind)
			continue
		}
		assert.InEpsilon(t, points, documented, 0.05, "%s has %d", kind, points)
	}
	require.Len(t, most, 8)
}

// The nodes of an object store are servers of their own.
func TestObjectStoreNodesHaveTheirOwnPower(t *testing.T) {
	env := fleet(t, 1)
	m := datagen.Machine{ID: "object_store/x", Identity: env.ObjectStores[0]}
	got := newRig(m, failing("node01/psu-1")).read(t)
	require.Greater(t, len(m.Hardware()), 1)
	require.Equal(t, "failed", got.status["node01/psu-1"])
	require.InDelta(t, got.get("hw.host.power", "node01"), got.get("hw.power_supply.usage", "node01/psu-2"), 0.1)
	require.InDelta(t, got.get("hw.host.power", "node02")/2, got.get("hw.power_supply.usage", "node02/psu-2"), 0.1)
	require.NotEqual(t, got.get("hw.host.power", "node01"), got.get("hw.host.power", "node02"))
}

// An environment from elsewhere can leave out what the datagen always sets.
func TestHardwareThatIsHalfKnown(t *testing.T) {
	sensor := &datagen.Hardware{Components: []datagen.Component{{ID: "input", Type: datagen.ComponentVoltage, Volts: 230}}}
	got := newRig(machineOf(sensor)).read(t)
	require.InDelta(t, 230, got.get("hw.voltage", "input"), 5, "a sensor that is not in a supply")
	require.Equal(t, "ok", got.status["input"])
	got = newRig(machineOf(sensor), condition.Effect{PowerLost: true}).read(t)
	require.Zero(t, got.get("hw.voltage", "input"))
	require.Equal(t, "failed", got.status["input"])

	store := &datagen.ObjectStoreIdentity{Hostname: "x", Nodes: []datagen.ObjectStoreNode{
		{Name: "node01", Hardware: &datagen.Hardware{MaxWatts: 500}}, {Name: "node02", Hardware: &datagen.Hardware{MaxWatts: 500}},
	}}
	got = newRig(datagen.Machine{ID: "object_store/x", Identity: store}).read(t)
	require.Positive(t, got.get("hw.host.power", "node01"), "a node without known components")
	require.Positive(t, got.get("hw.host.power", "node02"))
}

// A node without power says nothing, and its counters begin again after that. The
// other nodes go on.
func TestANodeWithoutPowerIsSilent(t *testing.T) {
	node := func(name, feed string) datagen.ObjectStoreNode {
		h := &datagen.Hardware{SuppliesNeeded: 1, MinWatts: 100, MaxWatts: 200, ManagementController: "IPMI"}
		h.Components = []datagen.Component{{ID: name + "/psu-1", Type: datagen.ComponentPowerSupply, Feed: feed}, {ID: name + "/disk-1", Type: datagen.ComponentPhysicalDisk}}
		return datagen.ObjectStoreNode{Name: name, Hardware: h}
	}
	store := datagen.Machine{ID: "object_store/s", Kind: datagen.KindObjectStore, Identity: &datagen.ObjectStoreIdentity{Hostname: "s", Nodes: []datagen.ObjectStoreNode{node("n1", "a"), node("n2", "b")}}}
	r := newRig(store, condition.Effect{Feed: "a", From: after(time.Minute), Until: after(2 * time.Minute)})
	begin := func(got readings, id string) time.Time {
		for _, p := range got.points {
			if p.Name == "hw.host.energy" && p.Metadata.Attributes["hw.id"] == id {
				return p.Metadata.StartTime
			}
		}
		t.Fatalf("no energy of %s", id)
		return time.Time{}
	}
	first := r.read(t)
	require.Equal(t, begin(first, "n1"), begin(first, "n2"))
	r.clock.Advance(time.Minute)
	during := r.read(t)
	require.NotContains(t, during.status, "n1/disk-1")
	require.NotContains(t, during.values, "hw.host.power n1")
	require.Equal(t, "ok", during.status["n2/disk-1"])
	r.clock.Advance(90 * time.Second)
	last := r.read(t)
	require.Equal(t, "ok", last.status["n1/disk-1"])
	require.Equal(t, after(2*time.Minute), begin(last, "n1"))
	require.InDelta(t, 30*150, last.get("hw.host.energy", "n1"), 30*50+1)
	require.Equal(t, begin(first, "n2"), begin(last, "n2"))
}

func TestTheSameSeedGivesTheSameReadings(t *testing.T) {
	scrapes := func() (out [][]embed.MetricPoint) {
		for _, m := range fleet(t, 10).Machines() {
			r := newRig(m, condition.Effect{From: after(time.Second), Component: "fan-1", Health: condition.HealthFailed})
			for range 3 {
				out = append(out, r.read(t).points)
				r.clock.Advance(time.Second)
			}
		}
		return out
	}
	first, second := scrapes(), scrapes()
	require.Len(t, second, len(first))
	for i := range first {
		// Not require.Equal, which takes minutes to show how two scrapes differ.
		require.True(t, reflect.DeepEqual(first[i], second[i]), "scrape %d differs", i)
	}
}

func TestAttributesNameTheComponent(t *testing.T) {
	attributes := func(name, id string) map[string]string {
		for _, p := range newRig(machineOf(server(1, "a"))).read(t).points {
			if p.Name == name && p.Metadata.Attributes["hw.id"] == id {
				require.Equal(t, map[string]any{"host.name": "web-01"}, p.Metadata.Resource)
				return p.Metadata.Attributes
			}
		}
		return nil
	}
	require.Equal(t, map[string]string{"hw.id": "psu-1", "hw.model": "P800"}, attributes("hw.power_supply.usage", "psu-1"))
	require.Equal(t, map[string]string{"hw.id": "psu-1", "hw.type": "power_supply", "hw.model": "P800", "hw.state": "ok"}, attributes("hw.status", "psu-1"))
	require.Equal(t, map[string]string{"hw.id": "psu-1-voltage", "hw.parent": "psu-1", "hw.sensor_location": "input"}, attributes("hw.voltage", "psu-1-voltage"))
	require.Equal(t, map[string]string{"hw.id": "volume-1", "hw.parent": "raid-1", "hw.logical_disk.raid_level": "RAID1"}, attributes("hw.logical_disk.limit", "volume-1"))
	require.Equal(t, map[string]string{"hw.id": "eth0", "hw.network.physical_address": "02:00:00:00:00:01"}, attributes("hw.network.up", "eth0"))
	require.Equal(t, map[string]string{"hw.id": "host"}, attributes("hw.host.power", "host"))
}

func BenchmarkScrape1000Systems(b *testing.B) {
	env := fleet(b, 1000)
	var machines []*machine
	for _, m := range env.Machines() {
		if m.Kind == datagen.KindSystem {
			machines = append(machines, newRig(m).m)
		}
	}
	res := map[string]any{}
	points := 0
	for b.Loop() {
		points = 0
		for _, m := range machines {
			points += len(m.points(res))
		}
	}
	b.ReportMetric(float64(points), "points/op")
}

// Without a management controller, a device counts by itself, so it began when it
// booted. A controller has counted since the server last had no power.
func TestADeviceCountsFromTheLaunch(t *testing.T) {
	launched := start.Add(-time.Hour + time.Millisecond)
	hook := condition.NewSet(zap.NewNop(), clockwork.NewFakeClockAt(start), []condition.Effect{{Target: datagen.Endpoint{MachineID: "none"}}}).Hook(datagen.Endpoint{MachineID: machineID})
	h := server(2, "a", "b")
	h.ManagementController = ""
	r := &rig{m: newMachine(machineOf(h), hook, launched)}
	got := r.read(t)
	require.Equal(t, launched, startOf(got, "hw.host.energy"))
	require.InDelta(t, 350*3600, got.get("hw.host.energy", "host"), 150*3600)
	r = &rig{m: newMachine(machineOf(server(2, "a", "b")), hook, launched)}
	require.True(t, startOf(r.read(t), "hw.host.energy").Before(countingFrom.Add(countingSpread)))
	h.ManagementController = ""
	r = &rig{m: newMachine(machineOf(h), hook, start.Add(time.Hour))}
	require.Equal(t, start, startOf(r.read(t), "hw.host.energy"), "a clock that is behind")
}

// As the load, what follows from it is the same to the last bit on every processor.
// Rounding a reading hides most differences, but not all of them.
func TestReadingsAreTheSameEverywhere(t *testing.T) {
	h := sha256.New()
	for i := range 40 {
		m := machineOf(server(1+i%4, "a", "b"))
		m.ID = fmt.Sprintf("system/m-%d", i)
		r := newRig(m, condition.Effect{From: after(2 * time.Minute), Component: "fan-1", Health: condition.HealthFailed, Latency: 1.3})
		for range 3 {
			now, state := r.clock.Now(), r.m.source.Hook.Now()
			for _, n := range r.m.nodes {
				load := n.load.At(now, state)
				speed, heat := n.cool(state, load)
				_, _ = fmt.Fprintf(h, "%x %x %x %x\n", n.inlet, speed, heat, n.energy([]stretch{{r.m.since, now, state}}))
				for _, p := range n.parts {
					_, _ = fmt.Fprintf(h, "%x\n", p.trim)
				}
			}
			for _, p := range r.read(t).points {
				_, _ = fmt.Fprintf(h, "%s %x\n", p.Name, value(p))
			}
			r.clock.Advance(97 * time.Second)
		}
	}
	require.Equal(t, "4bf37ea3b1f18fedb78c774a529ea5701a057c7abc8cabaf3be26e3318fddaef", hex.EncodeToString(h.Sum(nil)))
}
