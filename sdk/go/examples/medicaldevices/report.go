package main

// report is what one device says in one tick. Records and MQTT messages are both made
// from it, so they cannot contradict each other.
type report struct {
	id       string
	model    *model
	firmware string
	state    state
	events   []event
}

// event is something that happened since the last report.
type event struct {
	name     string // such as "connected"
	text     string
	severity string
	term     *term  // nil if no public document confirms one
	alarm    *phase // nil if it is no alarm
}

// phase is the beginning or the end of an alarm.
type phase struct {
	name, state, priority string
}

// report compares the device with what it last reported. It returns false for a device
// that is not connected, since nobody hears from it.
//
// What changes in the meantime comes with the first report afterwards. So every alarm
// that has begun also ends, even if it did while the device was not connected.
func (d *device) report() (report, bool) {
	before, now := d.reported, d.state()
	r := report{id: d.id, model: d.model, firmware: d.firmware, state: now}
	if !now.connected {
		if !before.connected {
			return report{}, false
		}
		d.reported.connected = false
		r.add("disconnected", "disconnected", "WARN", &disconnected)
		return r, true
	}
	d.reported = now

	if !before.connected {
		r.add("connected", "connected", "INFO", &connected)
		if now.selfTestPassed {
			r.add("self_test", "self-test passed", "INFO", nil)
		} else {
			r.add("self_test", "self-test failed", "ERROR", nil)
		}
	}
	if now.calibrationDue && !before.calibrationDue {
		r.add("calibration_due", "calibration due", "WARN", &calibrationNeeded)
	}
	if !now.calibrationDue && before.calibrationDue {
		r.add("calibrated", "calibrated", "INFO", nil)
	}
	r.addAlarm(&d.model.fault, before.fault, now.fault)
	r.addAlarm(&lowBattery, before.lowBattery, now.lowBattery)
	return r, true
}

func (r *report) add(name, text, severity string, t *term) {
	r.events = append(r.events, event{name: name, text: r.id + " " + text, severity: severity, term: t})
}

func (r *report) addAlarm(a *alarm, before, now bool) {
	p := phase{phaseEnd, stateInactive, a.priority}
	severity := "INFO"
	switch {
	case before == now:
		return
	case now:
		p.name, p.state = phaseStart, stateActive
		if severity = "WARN"; a.priority == priorityHigh {
			severity = "ERROR"
		}
	}
	r.add("alarm", "alarm "+p.name+": "+a.name, severity, &a.event)
	r.events[len(r.events)-1].alarm = &p
}
