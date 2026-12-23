package main

import (
	"context"
	"fmt"
	"math"
	"time"

	"github.com/observiq/blitz/sdk/go/blitzplugin"
)

// model is a kind of device that the simulation has. Makers and models are made up, so
// that no real product is shown with faults. So are the figures.
type model struct {
	id           string // the start of the names of its devices
	name         string
	kind         term
	firmware     []string
	batteryLasts time.Duration
	fault        alarm // the alarm that it can have besides a low battery
}

const manufacturer = "Example Medical Devices"

var models = []*model{
	{"infusion-pump", "Example Infusion Pump", infusionPump, []string{"3.1.0", "3.2.4"}, 8 * time.Hour, occlusion},
	{"syringe-pump", "Example Syringe Pump", syringePump, []string{"1.8.2", "2.0.1"}, 10 * time.Hour, occlusion},
	{"pulse-oximeter", "Example Pulse Oximeter", pulseOximeter, []string{"5.0.3", "5.1.0"}, 16 * time.Hour, sensorOff},
}

// alarm is a technical alarm: something is wrong with the equipment.
type alarm struct {
	name     string
	event    term
	priority string
}

var (
	occlusion  = alarm{"occlusion", lineOccluded, priorityHigh}
	sensorOff  = alarm{"sensor disconnected", sensorDisconnected, priorityMedium}
	lowBattery = alarm{"low battery", batteryLow, priorityMedium}
)

// lowBatteryPercent is the level at which the alarm for a low battery begins.
const lowBatteryPercent = 20

// state is what can be seen of a device at one moment.
type state struct {
	connected      bool
	power          string
	battery        int     // percent
	temperature    float64 // inside of the case, in degrees Celsius
	selfTestPassed bool    // the last time that the device connected
	calibrationDue bool
	fault          bool // whether the alarm of its model is active
	lowBattery     bool
}

// alarms returns the active ones.
func (s state) alarms(m *model) []alarm {
	var active []alarm
	if s.fault {
		active = append(active, m.fault)
	}
	if s.lowBattery {
		active = append(active, lowBattery)
	}
	return active
}

// device is one simulated device.
type device struct {
	id       string
	model    *model
	firmware string

	charge      float64 // of the battery, in percent
	temperature float64
	plugInAt    float64 // the charge at which somebody plugs it in
	power       string
	mains       time.Duration // how long it stays plugged in once it is full

	connection, calibration, fault toggle
	selfTestPassed                 bool

	reported state // what the last report said
}

// fleet has all devices.
type fleet struct {
	seed    int64
	step    time.Duration // the simulated time from one tick to the next
	devices []*device
	next    uint64 // the tick to simulate next
}

func newFleet(seed int64, size int, step time.Duration) *fleet {
	f := &fleet{seed: seed, step: step}
	for i := range size {
		f.devices = append(f.devices, newDevice(i, f.random(i, 0)))
	}
	return f
}

// random returns the random numbers of one device, for making it (0) or for a tick (its
// index + 1). They are derived for each device, and not taken from tick.Random, so that
// a larger fleet leaves the first devices as they are.
func (f *fleet) random(device int, purpose uint64) *blitzplugin.Random {
	return blitzplugin.DeriveRandom(f.seed, uint64(device), purpose) // #nosec G115 -- an index is not negative
}

// tick returns what the devices report in a tick.
//
// Each state follows from the one before it. When Blitz restarts the plugin, it goes on
// at a later index, so this goes through the earlier ticks first. That is why nothing in
// the simulation depends on the time of a tick, which is not known for the earlier ones.
func (f *fleet) tick(ctx context.Context, index uint64) ([]report, error) {
	if index < f.next {
		*f = *newFleet(f.seed, len(f.devices), f.step)
	}
	var reports []report
	for ; f.next <= index; f.next++ {
		if err := ctx.Err(); err != nil {
			return nil, err // The next tick goes on from here.
		}
		reports = nil
		for i, d := range f.devices {
			d.advance(f.step, f.random(i, f.next+1))
			if r, ok := d.report(); ok {
				reports = append(reports, r)
			}
		}
	}
	return reports, nil
}

func newDevice(index int, r *blitzplugin.Random) *device {
	m := models[index%len(models)]
	return &device{
		id:             fmt.Sprintf("%s-%03d", m.id, index/len(models)+1),
		model:          m,
		firmware:       blitzplugin.Choice(r, m.firmware),
		charge:         float64(between(r, 30, 100)),
		temperature:    30,
		plugInAt:       plugInAt(r),
		power:          powerBattery,
		connection:     toggle{on: true, left: online.pick(r)},
		calibration:    toggle{left: firstCalibration.pick(r)},
		fault:          toggle{left: betweenFaults.pick(r)},
		selfTestPassed: selfTest(r),
	}
}

// advance moves the device on by one step, whether it is connected or not.
func (d *device) advance(step time.Duration, r *blitzplugin.Random) {
	d.usePower(step, r)
	target := 32.0
	if d.power == powerCharging {
		target = 40 // Charging makes heat.
	}
	// No products here: Go may round one inside of a sum differently on another processor.
	d.temperature += (target-d.temperature)/max(1, 30/step.Minutes()) + float64(between(r, -2, 2))/10

	if changed := d.connection.advance(step, r, online, offline); changed && d.connection.on {
		d.selfTestPassed = selfTest(r)
	}
	d.calibration.advance(step, r, untilCalibrated, calibrationInterval)
	d.fault.advance(step, r, faultLasts, betweenFaults)
}

// usePower drains the battery until somebody plugs the device in, and charges it four
// times as fast.
func (d *device) usePower(step time.Duration, r *blitzplugin.Random) {
	change := 100 * step.Hours() / d.model.batteryLasts.Hours()
	switch d.power {
	case powerBattery:
		if d.charge = max(0, d.charge-change); d.charge <= d.plugInAt {
			d.power = powerCharging
		}
	case powerCharging:
		if d.charge = min(100, d.charge+4*change); d.charge == 100 {
			d.power, d.mains = powerMains, onMains.pick(r)
		}
	case powerMains:
		if d.mains -= step; d.mains <= 0 {
			d.power, d.plugInAt = powerBattery, plugInAt(r)
		}
	}
}

func (d *device) state() state {
	battery := int(math.Round(d.charge))
	return state{
		connected:      d.connection.on,
		power:          d.power,
		battery:        battery,
		temperature:    math.Round(d.temperature*10) / 10,
		selfTestPassed: d.selfTestPassed,
		calibrationDue: d.calibration.on,
		fault:          d.fault.on,
		lowBattery:     battery <= lowBatteryPercent,
	}
}

// toggle is something that is either so or not, each for a random time.
type toggle struct {
	on   bool
	left time.Duration // until it changes
}

// advance reports whether the toggle has changed.
func (t *toggle) advance(step time.Duration, r *blitzplugin.Random, on, off span) bool {
	if t.left -= step; t.left > 0 {
		return false
	}
	if t.on = !t.on; t.on {
		t.left = on.pick(r)
	} else {
		t.left = off.pick(r)
	}
	return true
}

// span is a range of durations.
type span struct{ from, to time.Duration }

// pick returns one of the whole minutes in the span.
func (s span) pick(r *blitzplugin.Random) time.Duration {
	return time.Duration(between(r, int(s.from.Minutes()), int(s.to.Minutes()))) * time.Minute
}

// How long things last. The first calibration is due within days, and not within a
// year, so that a run of some minutes has one.
var (
	online              = span{4 * time.Hour, 24 * time.Hour}
	offline             = span{5 * time.Minute, 30 * time.Minute}
	onMains             = span{time.Hour, 8 * time.Hour}
	betweenFaults       = span{2 * time.Hour, 12 * time.Hour}
	faultLasts          = span{2 * time.Minute, 15 * time.Minute}
	firstCalibration    = span{time.Hour, 7 * 24 * time.Hour}
	untilCalibrated     = span{2 * time.Hour, 12 * time.Hour}
	calibrationInterval = span{365 * 24 * time.Hour, 365 * 24 * time.Hour}
)

func plugInAt(r *blitzplugin.Random) float64 { return float64(between(r, 5, 40)) }

func selfTest(r *blitzplugin.Random) bool { return r.Below(20) > 0 }

// between returns a number in the range, with both ends.
func between(r *blitzplugin.Random, from, to int) int {
	return from + int(r.Below(uint64(to-from+1))) // #nosec G115 -- the ranges are small, and to is not below from
}
