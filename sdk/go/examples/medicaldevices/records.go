package main

import (
	"maps"
	"time"

	"github.com/observiq/blitz/sdk/go/blitzplugin"
)

// emitRecords emits a report in the native types: metrics for levels, and logs for
// events and alarms. So any output of Blitz can deliver it, such as otlp-grpc.
func emitRecords(at time.Time, r report, emit blitzplugin.Emit) error {
	resource := blitzplugin.Attributes{"host.name": r.id, "telemetry.source": "medical-devices"}
	// Each record says which device it is about, next to the resource, because the
	// otlp-grpc output sends the records of many devices together without resources.
	device := blitzplugin.Attributes{
		"device.id":           r.id,
		"device.manufacturer": manufacturer,
		"device.model.name":   r.model.name,
		"hw.firmware_version": r.firmware,
		"mdc.device.type":     r.model.kind.Name,
		"mdc.device.code":     r.model.kind.Code,
	}
	gauges := []blitzplugin.Gauge{
		{Name: "medical_device.connected", Unit: "1", Value: number(r.state.connected), Description: "1 if the device is connected, 0 when it disconnects."},
	}
	if s := r.state; s.connected {
		// OpenTelemetry has names for the first two, in its conventions for hardware.
		gauges = append(gauges, []blitzplugin.Gauge{
			{Name: "hw.battery.charge", Unit: "1", Value: float64(s.battery) / 100, Description: "Remaining fraction of battery charge.",
				Attributes: blitzplugin.Attributes{"hw.id": "battery"}},
			{Name: "hw.temperature", Unit: "Cel", Value: s.temperature, Description: "Temperature inside of the case.",
				Attributes: blitzplugin.Attributes{"hw.id": "case"}},
			{Name: "medical_device.self_test.passed", Unit: "1", Value: number(s.selfTestPassed), Description: "1 if the last self-test passed."},
			{Name: "medical_device.calibration.due", Unit: "1", Value: number(s.calibrationDue), Description: "1 if the device has to be calibrated."},
		}...)
	}
	for _, g := range gauges {
		g.Time, g.Attributes, g.Resource = at, merged(device, g.Attributes), resource
		if err := emit(g.Record()); err != nil {
			return err
		}
	}

	for _, e := range r.events {
		// The same output sends the body of a log and not its attributes. So the details are
		// the body, and outputs that write lines use the text.
		body := blitzplugin.Attributes{"message": e.text, "medical_device.event": e.name}
		if e.term != nil {
			body["mdc.event"], body["mdc.event.code"] = e.term.Name, e.term.Code
		}
		if e.alarm != nil {
			body["mdc.event.phase"] = e.alarm.name
			body["mdc.alarm.state"] = e.alarm.state
			body["mdc.alarm.priority"] = e.alarm.priority
			body["mdc.alert.type"] = alertTechnical
		}
		if err := emit(blitzplugin.LogRecord{
			Time: at, Body: merged(device, body), Original: e.text, SeverityText: e.severity, Resource: resource,
		}.Record()); err != nil {
			return err
		}
	}
	return nil
}

func number(yes bool) int {
	if yes {
		return 1
	}
	return 0
}

func merged(all ...blitzplugin.Attributes) blitzplugin.Attributes {
	to := blitzplugin.Attributes{}
	for _, from := range all {
		maps.Copy(to, from)
	}
	return to
}
