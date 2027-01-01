package hostmetrics

import (
	"math/rand"
	"time"

	"github.com/observiq/blitz/internal/datagen"
	"github.com/observiq/blitz/internal/traffic"
	"github.com/observiq/blitz/output"
)

// networkScraper reports on what goes through the host's interface, or makes values
// up without traffic.
type networkScraper struct {
	traffic *traffic.Host
	device  string   // the host's interface
	machine *machine // nil without the process scraper
	linux   bool

	// background is what the host counts besides traffic: the values that the
	// scraper makes up, as the amounts of an hour.
	background [8]float64
	boot       time.Time
	at         time.Time // of the latest scrape
	last       time.Time // until when background counts, which is later when the clock was set back
}

// The states of a TCP connection, as gopsutil names them for the receiver on Linux
// and elsewhere.
var (
	linuxStates = []string{
		"CLOSE_WAIT", "CLOSE", "CLOSING", "ESTABLISHED", "FIN_WAIT1", "FIN_WAIT2", "LAST_ACK", "LISTEN", "SYN_SENT", "SYN_RECV", "TIME_WAIT",
	}
	otherStates = []string{
		"CLOSE_WAIT", "CLOSED", "CLOSING", "DELETE", "ESTABLISHED", "FIN_WAIT_1", "FIN_WAIT_2", "LAST_ACK", "LISTEN", "SYN_SENT", "SYN_RECEIVED", "TIME_WAIT",
	}
)

func newNetworkScraper(cfg Config, sys *datagen.SystemIdentity, m *machine) *networkScraper {
	s := &networkScraper{machine: m, linux: sys.OSInfo.Type.SemconvOSType() == "linux"}
	if len(sys.Interfaces) > 0 { // an environment from elsewhere can leave them out
		s.traffic, s.device = cfg.Traffic, sys.Interfaces[0].Name
	}
	return s
}

func (s *networkScraper) Name() string { return "network" }

func (s *networkScraper) Scrape(r *rand.Rand, _ string, resource map[string]any) []output.MetricRecord {
	ifaces := []string{"eth0", "eth1", "lo", "ens192", "bond0"}
	iface := ifaces[r.Intn(len(ifaces))] // #nosec G404

	now := time.Now()
	var counting time.Time // since when, which only the counters say

	recvBytes := int64(r.Intn(1024*1024*500)) + 1024 // #nosec G404
	sentBytes := int64(r.Intn(1024*1024*500)) + 1024 // #nosec G404
	recvPkts := int64(r.Intn(100000)) + 100          // #nosec G404
	sentPkts := int64(r.Intn(100000)) + 100          // #nosec G404
	recvErrs := int64(r.Intn(50))                    // #nosec G404
	sentErrs := int64(r.Intn(50))                    // #nosec G404
	recvDrops := int64(r.Intn(20))                   // #nosec G404
	sentDrops := int64(r.Intn(20))                   // #nosec G404

	var connections []output.MetricRecord
	kind := output.MetricTypeSum
	if s.traffic != nil {
		var reading traffic.Reading
		reading, counting = s.read([8]*int64{&recvBytes, &sentBytes, &recvPkts, &sentPkts, &recvErrs, &sentErrs, &recvDrops, &sentDrops})
		iface, now, kind = s.device, s.at, output.MetricTypeCounter
		connections = s.connections(reading.States, resource)
	}
	attrs := map[string]string{"device": iface}

	return append(connections, []output.MetricRecord{
		{
			Name: "system.network.io", Description: "The number of bytes transmitted and received.",
			Unit: "By", Type: kind,
			IntValue: int64Ptr(recvBytes),
			Metadata: output.MetricPointMetadata{
				Timestamp:  now,
				StartTime:  counting,
				Attributes: mergeAttrs(attrs, "direction", "receive"),
				Resource:   resource,
			},
		},
		{
			Name: "system.network.io", Description: "The number of bytes transmitted and received.",
			Unit: "By", Type: kind,
			IntValue: int64Ptr(sentBytes),
			Metadata: output.MetricPointMetadata{
				Timestamp:  now,
				StartTime:  counting,
				Attributes: mergeAttrs(attrs, "direction", "transmit"),
				Resource:   resource,
			},
		},
		{
			Name: "system.network.packets", Description: "The number of packets transferred.",
			Unit: "{packets}", Type: kind,
			IntValue: int64Ptr(recvPkts),
			Metadata: output.MetricPointMetadata{
				Timestamp:  now,
				StartTime:  counting,
				Attributes: mergeAttrs(attrs, "direction", "receive"),
				Resource:   resource,
			},
		},
		{
			Name: "system.network.packets", Description: "The number of packets transferred.",
			Unit: "{packets}", Type: kind,
			IntValue: int64Ptr(sentPkts),
			Metadata: output.MetricPointMetadata{
				Timestamp:  now,
				StartTime:  counting,
				Attributes: mergeAttrs(attrs, "direction", "transmit"),
				Resource:   resource,
			},
		},
		{
			Name: "system.network.errors", Description: "The number of errors encountered.",
			Unit: "{errors}", Type: kind,
			IntValue: int64Ptr(recvErrs),
			Metadata: output.MetricPointMetadata{
				Timestamp:  now,
				StartTime:  counting,
				Attributes: mergeAttrs(attrs, "direction", "receive"),
				Resource:   resource,
			},
		},
		{
			Name: "system.network.errors", Description: "The number of errors encountered.",
			Unit: "{errors}", Type: kind,
			IntValue: int64Ptr(sentErrs),
			Metadata: output.MetricPointMetadata{
				Timestamp:  now,
				StartTime:  counting,
				Attributes: mergeAttrs(attrs, "direction", "transmit"),
				Resource:   resource,
			},
		},
		{
			Name: "system.network.dropped", Description: "The number of packets dropped.",
			Unit: "{packets}", Type: kind,
			IntValue: int64Ptr(recvDrops),
			Metadata: output.MetricPointMetadata{
				Timestamp:  now,
				StartTime:  counting,
				Attributes: mergeAttrs(attrs, "direction", "receive"),
				Resource:   resource,
			},
		},
		{
			Name: "system.network.dropped", Description: "The number of packets dropped.",
			Unit: "{packets}", Type: kind,
			IntValue: int64Ptr(sentDrops),
			Metadata: output.MetricPointMetadata{
				Timestamp:  now,
				StartTime:  counting,
				Attributes: mergeAttrs(attrs, "direction", "transmit"),
				Resource:   resource,
			},
		},
	}...)
}

// read replaces the values that were drawn with the counters of the host: what the
// connections have moved, and the background on top.
func (s *networkScraper) read(drawn [8]*int64) (reading traffic.Reading, counting time.Time) {
	now := s.traffic.Now()
	if s.machine != nil {
		now, counting = s.machine.at, s.machine.boot
	}
	reading = s.traffic.At(now)
	if !reading.Boot.Equal(s.boot) {
		s.boot, s.last, s.background = reading.Boot, reading.Boot, [8]float64{}
	}
	if s.machine == nil {
		counting = reading.Boot
	}
	hours := max(0, now.Sub(s.last)).Hours()
	s.at, s.last = now, s.last.Add(max(0, now.Sub(s.last)))
	*drawn[2], *drawn[3] = *drawn[0]/1000, *drawn[1]/1000 // as many packets as the bytes need
	for i, v := range drawn {
		s.background[i] += float64(*v) * hours
	}
	const ethernet = 14 // bytes of header that an interface counts in each packet
	moved := [8]int64{
		reading.Received.Bytes + ethernet*reading.Received.Packets, reading.Sent.Bytes + ethernet*reading.Sent.Packets,
		reading.Received.Packets, reading.Sent.Packets,
	}
	for i, v := range drawn {
		*v = int64(s.background[i]) + moved[i]
	}
	return reading, counting
}

// connections counts the TCP connections by state, under the names that the host
// metrics receiver of the OpenTelemetry Collector has for the states. It reports
// those that are zero as well.
func (s *networkScraper) connections(states traffic.States, resource map[string]any) []output.MetricRecord {
	count := map[string]int64{
		"ESTABLISHED": states.Established, "LISTEN": states.Listen, "SYN_SENT": states.SynSent, "TIME_WAIT": states.TimeWait,
	}
	names := otherStates
	if s.linux {
		names = linuxStates
	}
	out := make([]output.MetricRecord, 0, len(names)+8)
	for _, state := range names {
		out = append(out, output.MetricRecord{
			Name: "system.network.connections", Description: "The number of connections.",
			Unit: "{connections}", Type: output.MetricTypeSum,
			IntValue: int64Ptr(count[state]),
			Metadata: output.MetricPointMetadata{
				Timestamp:  s.at,
				Attributes: map[string]string{"protocol": "tcp", "state": state},
				Resource:   resource,
			},
		})
	}
	return out
}
