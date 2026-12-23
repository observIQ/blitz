package main

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func ticks(t *testing.T, f *fleet, from, to uint64) [][]report {
	t.Helper()
	var all [][]report
	for i := from; i < to; i++ {
		reports, err := f.tick(t.Context(), i)
		require.NoError(t, err)
		all = append(all, reports)
	}
	return all
}

// The same seed gives the same devices and the same course of events.
func TestSeed(t *testing.T) {
	first := ticks(t, newFleet(7, 20, time.Minute), 0, 1000)
	require.Len(t, first[0], 20, "all devices connect in the first tick")
	require.Equal(t, first, ticks(t, newFleet(7, 20, time.Minute), 0, 1000))
	require.NotEqual(t, first, ticks(t, newFleet(8, 20, time.Minute), 0, 1000))

	t.Run("restart", func(t *testing.T) {
		require.Equal(t, first[700:], ticks(t, newFleet(7, 20, time.Minute), 700, 1000), "a new process goes on where the old one was")
	})
	t.Run("larger fleet", func(t *testing.T) {
		larger := ticks(t, newFleet(7, 30, time.Minute), 0, 1000)
		for i := range larger {
			larger[i] = slices.DeleteFunc(larger[i], func(r report) bool {
				return !slices.ContainsFunc(first[0], func(known report) bool { return known.id == r.id })
			})
		}
		require.Equal(t, first, larger, "the first devices stay as they are")
	})
	t.Run("earlier tick", func(t *testing.T) {
		f := newFleet(7, 20, time.Minute)
		ticks(t, f, 500, 501)
		require.Equal(t, first[:10], ticks(t, f, 0, 10))
	})
}

// A restart after a long run may take longer than Blitz waits for a tick. What has been
// done by then has to count, or the plugin would never get there.
func TestCatchingUpInSteps(t *testing.T) {
	f := newFleet(7, 20, time.Minute)
	ctx := &expiring{Context: t.Context(), checks: 300}
	_, err := f.tick(ctx, 700)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.EqualValues(t, 300, f.next)
	require.Equal(t, ticks(t, newFleet(7, 20, time.Minute), 700, 710), ticks(t, f, 700, 710))
}

// expiring is a context that ends after a number of checks.
type expiring struct {
	context.Context
	checks int
}

func (e *expiring) Err() error {
	if e.checks--; e.checks < 0 {
		return context.DeadlineExceeded
	}
	return nil
}

// TestCourse follows each device through ten simulated days, and expects every state to
// follow from the ones before.
func TestCourse(t *testing.T) {
	const step = time.Minute
	type past struct {
		last           report
		connected      bool
		alarms         map[string]bool
		calibrationDue bool
	}
	devices := map[string]*past{}
	seen := map[string]int{}
	for _, reports := range ticks(t, newFleet(3, 30, step), 0, 10*24*60) {
		silent := map[string]bool{}
		for id, p := range devices {
			silent[id] = !p.connected
		}
		for _, r := range reports {
			p := devices[r.id]
			if p == nil {
				p = &past{alarms: map[string]bool{}}
				devices[r.id] = p
			}
			delete(silent, r.id)
			names := map[string]bool{}
			for _, e := range r.events {
				names[e.name] = true
				seen[e.text[len(r.id)+1:]]++
				switch e.name {
				case "connected":
					require.False(t, p.connected)
				case "disconnected":
					require.True(t, p.connected)
					require.Len(t, r.events, 1, "nothing else is heard from a device that leaves")
				case "calibration_due", "calibrated":
					require.Equal(t, e.name == "calibrated", p.calibrationDue)
					p.calibrationDue = !p.calibrationDue
				case "alarm":
					require.Equal(t, e.alarm.name == phaseEnd, p.alarms[e.term.Name], "an alarm begins, and then it ends")
					p.alarms[e.term.Name] = !p.alarms[e.term.Name]
				}
			}
			require.Equal(t, p.connected != r.state.connected, names["connected"] || names["disconnected"])
			require.Equal(t, names["connected"], names["self_test"], "a device tests itself when it connects")
			if !r.state.connected {
				p.connected = false
				continue
			}
			s := r.state
			require.Equal(t, s.calibrationDue, p.calibrationDue)
			require.Equal(t, s.fault, p.alarms[r.model.fault.event.Name])
			require.Equal(t, s.battery <= 20, p.alarms["MDC_EVT_BATT_LO"], "the alarm follows from the level")
			require.True(t, s.battery >= 0 && s.battery <= 100, s.battery)
			require.True(t, s.temperature > 25 && s.temperature < 45, s.temperature)
			if before := p.last.state; p.connected && before.power == s.power {
				change := s.battery - before.battery
				switch s.power {
				case powerBattery:
					require.True(t, change == 0 || change == -1, change)
				case powerCharging:
					require.True(t, change == 0 || change == 1, change)
				case powerMains:
					require.Equal(t, 100, s.battery)
				}
			}
			p.connected, p.last = true, r
			seen[s.power]++
		}
		for id, expected := range silent {
			require.True(t, expected, "%s is connected and says nothing", id)
		}
	}
	require.Len(t, devices, 30)
	for _, what := range []string{
		"connected", "disconnected", "self-test passed", "self-test failed", "calibration due", "calibrated",
		"alarm start: occlusion", "alarm end: occlusion", "alarm start: sensor disconnected", "alarm end: sensor disconnected",
		"alarm start: low battery", "alarm end: low battery", powerMains, powerBattery, powerCharging,
	} {
		require.NotZero(t, seen[what], what)
		delete(seen, what)
	}
	require.Empty(t, seen, "the test does not know these")
}

// An alarm that ends while the device is away ends with its first report afterwards.
func TestAlarmThatEndsWhileDisconnected(t *testing.T) {
	d := newFleet(1, 1, time.Minute).devices[0]
	d.calibration.on, d.charge = false, 90
	texts := func(online, fault bool) (texts []string) {
		d.connection.on, d.fault.on = online, fault
		r, reported := d.report()
		require.Equal(t, reported, len(r.id) > 0)
		for _, e := range r.events {
			texts = append(texts, e.text)
		}
		return texts
	}
	d.selfTestPassed = true
	require.Equal(t, []string{
		"infusion-pump-001 connected", "infusion-pump-001 self-test passed", "infusion-pump-001 alarm start: occlusion",
	}, texts(true, true))
	require.Equal(t, []string{"infusion-pump-001 disconnected"}, texts(false, true))
	require.Empty(t, texts(false, false))
	require.Equal(t, []string{
		"infusion-pump-001 connected", "infusion-pump-001 self-test passed", "infusion-pump-001 alarm end: occlusion",
	}, texts(true, false))
}
