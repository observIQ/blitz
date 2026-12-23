package ipfix

import (
	"encoding/binary"
	"testing"
	"time"

	"github.com/observiq/blitz/embed"
	"github.com/stretchr/testify/require"
)

// The times of IPFIX are absolute, so a reboot shows only in the sequence and in the
// templates that come again.
func TestIPFIXStartsAgainWithTheExporter(t *testing.T) {
	enc, now := NewEncoder(0, nil), time.Unix(1700000000, 0)
	record := func(booted time.Time) embed.FlowRecord {
		f := testFlow()
		f.ExporterBootTime = booted
		return f
	}
	before, after := record(now.Add(-time.Hour)), record(now.Add(-time.Minute))
	msgs := enc.Encode(now, []embed.FlowRecord{testFlow(), before, before, after, after, before, after})
	type header struct {
		sequence uint32
		template bool
	}
	var got []header
	for _, m := range msgs {
		got = append(got, header{binary.BigEndian.Uint32(m[8:]), binary.BigEndian.Uint16(m[headerLen:]) == 2})
	}
	// An options record counts too, and goes with the templates.
	require.Equal(t, []header{{0, true}, {2, false}, {0, true}, {3, false}, {4, false}}, got)
}
