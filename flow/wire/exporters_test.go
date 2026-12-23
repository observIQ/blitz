package wire

import (
	"net"
	"testing"
	"time"

	"github.com/observiq/blitz/embed"
	"github.com/stretchr/testify/require"
)

func TestExportersNoticeAReboot(t *testing.T) {
	launched := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	rec := func(ip string, booted time.Duration) embed.FlowRecord {
		return embed.FlowRecord{ExporterIP: net.ParseIP(ip), ExporterBootTime: launched.Add(booted)}
	}
	silent := embed.FlowRecord{ExporterIP: net.IPv4(10, 0, 0, 1).To4()} // the same address, in 4 bytes
	x := Exporters{Launched: launched}
	require.Equal(t, launched, x.Boot(silent))
	require.Equal(t, launched.Add(time.Minute), x.Boot(rec("10.0.0.1", time.Minute)))

	require.False(t, x.Rebooted(silent), "the first record of a device")
	require.False(t, x.Rebooted(rec("10.0.0.1", 0)), "a device that says what was assumed")
	require.True(t, x.Rebooted(rec("10.0.0.1", time.Minute)))
	require.False(t, x.Rebooted(rec("10.0.0.1", time.Minute)))
	require.False(t, x.Rebooted(silent), "a late record from before the reboot")
	require.False(t, x.Rebooted(rec("10.0.0.1", time.Minute)), "which changes nothing")
	require.False(t, x.Rebooted(rec("2001:db8::1", time.Hour)), "another device")
	require.False(t, x.Rebooted(rec("10.0.0.1", 2*time.Minute)), "the other device goes on")

	var unknown Exporters
	require.False(t, unknown.Rebooted(silent))
	require.False(t, unknown.Rebooted(rec("10.0.0.1", 0)), "nothing was known before")
	require.True(t, unknown.Rebooted(rec("10.0.0.1", 1)))
}
