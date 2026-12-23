package netflow

import (
	"encoding/binary"
	"net"
	"testing"
	"time"

	"github.com/observiq/blitz/embed"
	"github.com/stretchr/testify/require"
)

var launched = time.Unix(1700000000, 0)

// record is a flow of an exporter that booted some time after the launch. It begins 2 s
// after that and takes a second.
func record(exporter byte, booted time.Duration) embed.FlowRecord {
	f := testFlow()
	f.ExporterIP, f.ExporterBootTime = net.IPv4(10, 0, 0, exporter), launched.Add(booted)
	f.StartTime = f.ExporterBootTime.Add(2 * time.Second)
	f.EndTime = f.StartTime.Add(time.Second)
	return f
}

// packet is what a collector works out the times of a packet from.
type packet struct{ records, uptime, sequence, first, last uint32 }

func v5Packet(b []byte) packet {
	u32 := binary.BigEndian.Uint32
	return packet{uint32(binary.BigEndian.Uint16(b[2:])), u32(b[4:]), u32(b[16:]), u32(b[24+24:]), u32(b[24+28:])}
}

func TestV5CountsFromTheBootOfTheExporter(t *testing.T) {
	enc, now := NewV5Encoder(launched), launched.Add(time.Hour)
	unknown := record(1, 0)
	unknown.ExporterBootTime = time.Time{}
	pkts, err := enc.Encode(now, []embed.FlowRecord{
		unknown, record(1, 0), // which booted at the same time
		record(1, 50*time.Minute), record(1, 50*time.Minute),
		record(1, 0), // late
		record(1, 50*time.Minute),
	})
	require.NoError(t, err)
	var got []packet
	for _, p := range pkts {
		got = append(got, v5Packet(p))
	}
	require.Equal(t, []packet{
		{2, 3_600_000, 0, 2000, 3000},
		{2, 600_000, 0, 2000, 3000}, // the sequence starts again
		{1, 3_600_000, 2, 2000, 3000},
		{1, 600_000, 3, 2000, 3000},
	}, got)
}

// A collector takes the exporters behind one socket for one, so the sequence goes on.
func TestV5SequenceOfSeveralExportersGoesOn(t *testing.T) {
	enc, now := NewV5Encoder(launched), launched.Add(time.Hour)
	pkts, err := enc.Encode(now, []embed.FlowRecord{record(1, 0), record(2, time.Minute), record(1, 0), record(2, 2*time.Minute)})
	require.NoError(t, err)
	require.Len(t, pkts, 4)
	for i, p := range pkts {
		require.EqualValues(t, i, v5Packet(p).sequence)
	}
	pkts, err = enc.Encode(now, []embed.FlowRecord{record(1, 5*time.Minute), record(2, 5*time.Minute)})
	require.NoError(t, err)
	require.Equal(t, packet{2, 55 * 60_000, 4, 2000, 3000}, v5Packet(pkts[0]), "the same uptime fits in one packet")
}

func TestV9CountsFromTheBootOfTheExporter(t *testing.T) {
	enc, now := NewV9Encoder(launched, 0), launched.Add(time.Hour)
	pkts := enc.Encode(now, []embed.FlowRecord{record(1, 0), record(1, 0), record(1, 50*time.Minute), record(1, 50*time.Minute), record(1, 0), record(1, 50*time.Minute)})
	type header struct {
		uptime, sequence uint32
		template         bool
	}
	var got []header
	for _, p := range pkts {
		got = append(got, header{binary.BigEndian.Uint32(p[4:]), binary.BigEndian.Uint32(p[12:]), hasTemplate(p)})
	}
	require.Equal(t, []header{
		{3_600_000, 0, true},
		{600_000, 0, true}, // everything starts again
		{3_600_000, 1, false},
		{600_000, 2, false},
	}, got)
	for _, p := range pkts[2:] {
		last := v9RecLenV4 - 2 - 4 - 4 // before FIRST_SWITCHED and ICMP_TYPE
		rec := p[v9HeaderLen+4:]
		require.EqualValues(t, 3000, binary.BigEndian.Uint32(rec[last:]))
		require.EqualValues(t, 2000, binary.BigEndian.Uint32(rec[last+4:]))
	}
}
