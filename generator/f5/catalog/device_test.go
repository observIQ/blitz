package catalog

import (
	"math/rand"
	"net"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestDeviceStableIdentity(t *testing.T) {
	d := NewDevice(rand.New(rand.NewSource(3)))
	c := &Ctx{Device: d}
	require.NotNil(t, net.ParseIP(d.MgmtIP))
	for _, daemon := range []string{"tmm", "mcpd", "apmd", "httpd", "audit-service", "nginx"} {
		p := c.PID(daemon)
		require.Positive(t, p, daemon)
		require.Equal(t, p, c.PID(daemon), "pid must be stable for %s", daemon)
	}
	require.Equal(t, d, NewDevice(rand.New(rand.NewSource(3))), "same seed, same device")
	require.Panics(t, func() { c.PID("not-a-daemon") })
}

func TestCtxStatePerKey(t *testing.T) {
	c := &Ctx{}
	n := 0
	get := func() *int { return c.State("k", func() any { n++; v := 0; return &v }).(*int) }
	*get() = 7
	require.Equal(t, 7, *get())
	require.Equal(t, 1, n, "init runs once per key")
}

// TestStateEndsWithAReboot pins that a reboot takes the state of a product with it,
// but not its settings, and that a reboot is what it takes.
func TestStateEndsWithAReboot(t *testing.T) {
	now := time.Date(2026, 9, 24, 15, 4, 5, 0, time.UTC)
	c := &Ctx{Now: now, Booted: now}
	made := 0
	next := func() any { made++; return made }
	require.Equal(t, 1, c.State("k", next))
	require.Equal(t, 2, c.Setting("k", next), "another key space")
	c.Now, c.Booted = now.Add(time.Second), now.Add(time.Second) // a clock behind the launch
	require.Equal(t, 1, c.State("k", next))
	c.Rebooted = now.Add(time.Minute)
	require.Equal(t, 3, c.State("k", next))
	require.Equal(t, 3, c.State("k", next), "once for each reboot")
	require.Equal(t, 2, c.Setting("k", next))
	c.Rebooted = time.Time{} // another host's product in between
	require.Equal(t, 3, c.State("k", next))
}

// TestFullNamePrefersTheFQDN pins that FullName is the FQDN when the host has
// one and its hostname otherwise.
func TestFullNamePrefersTheFQDN(t *testing.T) {
	require.Equal(t, "f5-lb-01.blitz.local", (&Ctx{Hostname: "f5-lb-01", FQDN: "f5-lb-01.blitz.local"}).FullName())
	require.Equal(t, "bigip1", (&Ctx{Hostname: "bigip1"}).FullName())
}
