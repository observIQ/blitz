// Command medicaldevices is a Blitz plugin that simulates a fleet of networked medical
// devices, and reports on the equipment. It emits only synthetic device-operational
// telemetry, no patient or physiological data.
//
// README.md says what to learn from it. Read the files in this order: main.go, fleet.go,
// report.go, records.go, mqtt.go.
package main

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/observiq/blitz/sdk/go/blitzplugin"
)

// medicalDevices is the plugin. Its two capabilities share one simulation: a tick
// moves the fleet on, and what the devices report then goes out both as records and
// over MQTT. An Effector with a clock of its own would tell another story than the
// records.
type medicalDevices struct {
	fleet *fleet      // Only Produce uses it, so it needs no lock.
	mqtt  *mqttConfig // nil without a broker

	// Produce uses it while Stop may take it away.
	publisher atomic.Pointer[publisher]
}

func (m *medicalDevices) initialize(_ context.Context, req *blitzplugin.InitializeRequest) error {
	config := struct {
		Devices int         `json:"devices"`
		Step    string      `json:"step"`
		MQTT    *mqttConfig `json:"mqtt"`
	}{Devices: 20, Step: "1m"}
	if err := req.Config.Decode(&config); err != nil {
		return err
	}
	if config.Devices < 1 || config.Devices > 10_000 {
		return blitzplugin.ConfigErrorf("devices has to be from 1 to 10000, not %d", config.Devices)
	}
	step, err := time.ParseDuration(config.Step)
	if err != nil || step < time.Second || step > time.Hour {
		return blitzplugin.ConfigErrorf("step has to be a duration from 1s to 1h, such as 1m, and not %q", config.Step)
	}
	if config.MQTT != nil {
		if err := config.MQTT.check(); err != nil {
			return err
		}
	}
	m.mqtt = config.MQTT
	m.fleet = newFleet(req.Seed, config.Devices, step)
	return nil
}

// produce is the Producer. It also hands the reports to the publisher, which never
// makes it wait: a broker that is down must not hold up Blitz.
func (m *medicalDevices) produce(ctx context.Context, tick *blitzplugin.Tick, emit blitzplugin.Emit) error {
	reports, err := m.fleet.tick(ctx, tick.Index)
	if err != nil {
		return err
	}
	if p := m.publisher.Load(); p != nil {
		p.send(messages(m.mqtt.Topic, tick.Time, reports))
	}
	for _, r := range reports {
		if err := emitRecords(tick.Time, r, emit); err != nil {
			return err
		}
	}
	return nil
}

// start is the Effector's. Without a broker in the configuration there is nothing to
// do, since a plugin declares its capabilities before it knows its configuration.
func (m *medicalDevices) start(ctx context.Context) error {
	if m.mqtt == nil {
		return nil
	}
	p, err := newPublisher(ctx, m.mqtt)
	if err != nil {
		return err // Safety net, see newPublisher.
	}
	m.publisher.Store(p)
	return nil
}

func (m *medicalDevices) stop(ctx context.Context) error {
	if p := m.publisher.Swap(nil); p != nil {
		return p.stop(ctx)
	}
	return nil
}

func plugin() blitzplugin.Plugin {
	m := &medicalDevices{}
	return blitzplugin.Plugin{
		Name:       "medical-devices",
		Version:    "1.0.0",
		Initialize: m.initialize,
		Producer:   &blitzplugin.Producer{Produces: []string{blitzplugin.Metrics, blitzplugin.Logs}, Produce: m.produce},
		Effector:   &blitzplugin.Effector{Start: m.start, Stop: m.stop},
	}
}

func main() {
	blitzplugin.Serve(plugin())
}
