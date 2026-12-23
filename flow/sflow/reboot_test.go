package sflow

import (
	"net"
	"testing"
	"time"

	"github.com/observiq/blitz/embed"
	"github.com/stretchr/testify/require"
)

// datagram is what a collector works out the uptime and the losses from.
type datagram struct {
	agent                  string
	uptime, sequence       uint32
	samples                int
	sampleSequence, sample uint32 // of the first sample
}

func datagrams(t *testing.T, all [][]byte) []datagram {
	var out []datagram
	for _, d := range all {
		p, samples, _ := decodeSFlow(t, d)
		out = append(out, datagram{net.IP(p.AgentIP).String(), p.Uptime, p.SequenceNumber, len(samples), samples[0].Header.SampleSequenceNumber, samples[0].SamplePool})
	}
	return out
}

func TestSFlowCountsFromTheBootOfTheAgent(t *testing.T) {
	launched := time.Unix(1700000000, 0)
	now := launched.Add(time.Hour)
	record := func(exporter byte, booted time.Duration) embed.FlowRecord {
		f := testFlow()
		f.ExporterIP, f.ExporterBootTime = net.IPv4(10, 0, 0, exporter), launched.Add(booted)
		return f
	}
	unknown := record(1, 0)
	unknown.ExporterBootTime = time.Time{}
	flows := []embed.FlowRecord{
		unknown, record(1, 0), // which booted at the same time
		record(2, 30*time.Minute),
		record(1, 50*time.Minute), record(1, 50*time.Minute),
		record(1, 0), // late
		record(2, 30*time.Minute),
	}
	require.Equal(t, []datagram{
		{"10.0.0.1", 3_600_000, 0, 2, 0, 1024},
		{"10.0.0.2", 1_800_000, 0, 1, 0, 1024},
		{"10.0.0.1", 600_000, 0, 2, 0, 1024}, // everything starts again
		{"10.0.0.1", 3_600_000, 1, 1, 2, 3 * 1024},
		{"10.0.0.2", 1_800_000, 1, 1, 1, 2 * 1024}, // but not here
	}, datagrams(t, NewEncoder(nil, 0, launched).Encode(now, flows)))

	// One address for all is one agent, which goes on while one of them reboots.
	got := datagrams(t, NewEncoder(net.IPv4(10, 0, 0, 9), 0, launched).Encode(now, []embed.FlowRecord{record(1, 0), record(2, 0), record(1, 30*time.Minute), record(2, 0)}))
	require.Equal(t, []datagram{
		{"10.0.0.9", 3_600_000, 0, 2, 0, 1024},
		{"10.0.0.9", 1_800_000, 1, 1, 2, 3 * 1024},
		{"10.0.0.9", 3_600_000, 2, 1, 3, 4 * 1024},
	}, got)
}
