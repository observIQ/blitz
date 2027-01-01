package hardware

import (
	"maps"
	"time"

	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/internal/condition"
	"github.com/observiq/blitz/internal/datagen"
)

// definition is one of the metrics of the hardware conventions. Name, unit, instrument
// and description are theirs.
type definition struct {
	name, unit  string
	typ         embed.MetricType
	description string
}

var (
	status             = definition{"hw.status", "1", embed.MetricTypeSum, "Operational status: 1 (true) or 0 (false) for each of the possible states."}
	componentErrors    = definition{"hw.errors", "{error}", embed.MetricTypeCounter, "Number of errors encountered by the component."}
	hostEnergy         = definition{"hw.host.energy", "J", embed.MetricTypeCounter, "Total energy consumed by the entire physical host, in joules."}
	hostPower          = definition{"hw.host.power", "W", embed.MetricTypeGauge, "Instantaneous power consumed by the entire physical host in Watts (`hw.host.energy` is preferred)."}
	ambientTemperature = definition{"hw.host.ambient_temperature", "Cel", embed.MetricTypeGauge, "Ambient (external) temperature of the physical host."}
	batteryCharge      = definition{"hw.battery.charge", "1", embed.MetricTypeGauge, "Remaining fraction of battery charge."}
	fanSpeed           = definition{"hw.fan.speed_ratio", "1", embed.MetricTypeGauge, "Fan speed expressed as a fraction of its maximum speed."}
	logicalDiskLimit   = definition{"hw.logical_disk.limit", "By", embed.MetricTypeSum, "Size of the logical disk."}
	memorySize         = definition{"hw.memory.size", "By", embed.MetricTypeSum, "Size of the memory module."}
	networkUp          = definition{"hw.network.up", "1", embed.MetricTypeSum, "Link status: 1 (up) or 0 (down)."}
	physicalDiskSize   = definition{"hw.physical_disk.size", "By", embed.MetricTypeSum, "Size of the disk."}
	supplyLimit        = definition{"hw.power_supply.limit", "W", embed.MetricTypeSum, "Maximum power output of the power supply."}
	supplyUsage        = definition{"hw.power_supply.usage", "W", embed.MetricTypeSum, "Current power output of the power supply."}
	supplyUtilization  = definition{"hw.power_supply.utilization", "1", embed.MetricTypeGauge, "Utilization of the power supply as a fraction of its maximum output."}
	temperature        = definition{"hw.temperature", "Cel", embed.MetricTypeGauge, "Temperature in degrees Celsius."}
	temperatureLimit   = definition{"hw.temperature.limit", "Cel", embed.MetricTypeGauge, "Temperature limit in degrees Celsius."}
	voltage            = definition{"hw.voltage", "V", embed.MetricTypeGauge, "Voltage measured by the sensor."}
	voltageNominal     = definition{"hw.voltage.nominal", "V", embed.MetricTypeGauge, "Nominal (expected) voltage."}
)

// batch collects the points of one scrape.
type batch struct {
	resource  map[string]any
	at, since time.Time // of the scrape, and when the counters began
	points    []embed.MetricPoint
}

func (b *batch) add(m definition, attributes map[string]string) *embed.MetricPoint {
	p := embed.MetricPoint{
		Name: m.name, Unit: m.unit, Type: m.typ, Description: m.description,
		// A copy, because a consumer may keep the point and add to it.
		Metadata: embed.MetricPointMetadata{Timestamp: b.at, Attributes: maps.Clone(attributes), Resource: b.resource},
	}
	if m.typ == embed.MetricTypeCounter {
		p.Metadata.StartTime = b.since
	}
	b.points = append(b.points, p)
	return &b.points[len(b.points)-1]
}

func (b *batch) count(m definition, attributes map[string]string, v int64) {
	b.add(m, attributes).IntValue = &v
}

func (b *batch) measure(m definition, attributes map[string]string, v float64, digits int) {
	v = round(v, digits)
	b.add(m, attributes).DoubleValue = &v
}

// errors reports what p has counted. It counts while it is degraded or about to fail.
// A broken one keeps its count until it is replaced, and the new one starts at 0.
func (b *batch) errors(p *part, kind string, past []stretch) {
	since, worn, broken := b.since, time.Duration(0), false
	for _, s := range past {
		state := p.own(s.state)
		if state == condition.HealthFailed {
			broken = true
			continue
		}
		if broken {
			since, worn, broken = s.from, 0, false
		}
		if state != healthy {
			worn += s.to.Sub(s.from)
		}
	}
	n := int64(worn / errorInterval)
	attributes := with(p.attributes, "hw.type", string(p.Type))
	if p.Type == datagen.ComponentNetwork {
		attributes["network.io.direction"] = "receive"
	}
	if n > 0 {
		attributes["error.type"] = kind
	}
	point := b.add(componentErrors, attributes)
	point.IntValue, point.Metadata.StartTime = &n, since
}

// with returns a copy of attributes with more of them.
func with(attributes map[string]string, more ...string) map[string]string {
	out := maps.Clone(attributes)
	for ; len(more) > 1; more = more[2:] {
		out[more[0]] = more[1]
	}
	return out
}
