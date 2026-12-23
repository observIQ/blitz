package main

import (
	"encoding/json"
	"time"
)

// message is one MQTT message.
type message struct {
	topic   string
	payload []byte
	qos     byte
}

// deviceJSON says which device a message is about.
type deviceJSON struct {
	ID           string `json:"id"`
	Type         term   `json:"type"`
	Manufacturer string `json:"manufacturer"`
	Model        string `json:"model"`
	Firmware     string `json:"firmware"`
}

// stateJSON is the content of a message with the state of a device. Only the time, the
// device and the status are there when it disconnects.
type stateJSON struct {
	Time      time.Time  `json:"time"`
	Device    deviceJSON `json:"device"`
	Status    string     `json:"status"`
	*Readings            // nil when it disconnects
}

// Readings are what a device that is connected reports. The name is exported because
// encoding/json can only read an embedded pointer then.
type Readings struct {
	Power          string  `json:"power"`
	Battery        int     `json:"battery_percent"`
	Temperature    float64 `json:"temperature_celsius"`
	SelfTestPassed bool    `json:"self_test_passed"`
	CalibrationDue bool    `json:"calibration_due"`
	Alarms         []term  `json:"alarms"`
}

// eventJSON is the content of a message with an event.
type eventJSON struct {
	Time     time.Time  `json:"time"`
	Device   deviceJSON `json:"device"`
	Event    string     `json:"event"`
	Text     string     `json:"text"`
	Severity string     `json:"severity"`
	Term     *term      `json:"term,omitempty"`
	// The rest is there for alarms.
	Phase    string `json:"phase,omitempty"`
	State    string `json:"state,omitempty"`
	Priority string `json:"priority,omitempty"`
}

// messages returns what the devices report in a tick, as MQTT messages. The state goes
// out at QoS 0, because the next one replaces it, and events at QoS 1. Nothing is
// retained, so nothing stays behind on the broker when Blitz stops.
func messages(topic string, at time.Time, reports []report) []message {
	var all []message
	for _, r := range reports {
		device := deviceJSON{r.id, r.model.kind, manufacturer, r.model.name, r.firmware}
		state := stateJSON{Time: at, Device: device, Status: statusDisconnected}
		if s := r.state; s.connected {
			state.Status = statusOperating
			state.Readings = &Readings{s.power, s.battery, s.temperature, s.selfTestPassed, s.calibrationDue, []term{}}
			for _, a := range s.alarms(r.model) {
				state.Alarms = append(state.Alarms, a.event)
			}
		}
		all = append(all, message{topic + "/" + r.id + "/state", encode(state), 0})

		for _, e := range r.events {
			event := eventJSON{Time: at, Device: device, Event: e.name, Text: e.text, Severity: e.severity, Term: e.term}
			if e.alarm != nil {
				event.Phase, event.State, event.Priority = e.alarm.name, e.alarm.state, e.alarm.priority
			}
			all = append(all, message{topic + "/" + r.id + "/event", encode(event), 1})
		}
	}
	return all
}

func encode(content any) []byte {
	payload, err := json.Marshal(content)
	if err != nil {
		panic(err) // Safety net: the types above always work.
	}
	return payload
}
