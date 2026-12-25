// Package catalog holds the F5 product registry. Each per-product
// subpackage under generator/f5/products registers one Product at init
// time via Register; the top-level f5 generator reads them back to emit
// a weighted mix of F5 log lines. Adding a product is a matter of a new
// subpackage that self-registers — no change to the generator core.
package catalog

import (
	"math/rand"
	"time"
)

// Ctx carries the context a product's Build func needs: the emission time,
// the emitting device, and per-worker product state. A worker reuses one Ctx
// for all its lines, updating Now each time. All randomness comes from the
// supplied *rand.Rand so output is deterministic from seed.
type Ctx struct {
	// Now is the timestamp for the emitted record.
	Now time.Time
	// Booted is when the machine the product logs from last booted. Nothing on it
	// began before.
	Booted time.Time
	// Rebooted is when that machine last rebooted, or zero when it has not since the
	// launch.
	Rebooted time.Time
	// Hostname is the hostname of the machine the product logs from.
	Hostname string
	// FQDN is that machine's fully qualified name; empty when it has none.
	FQDN string
	// Device is the unit's stable identity, shared read-only by all workers.
	Device *Device
	// SplunkSourceType is the sourcetype of the line, preset to that of the
	// product. A product with several kinds of lines sets it in Build.
	SplunkSourceType string

	state    map[string]state
	settings map[string]any
}

// state is what a product keeps, and the reboot after which it was made.
type state struct {
	value    any
	rebooted time.Time
}

// FullName is the name a BIG-IP writes where it uses its fully qualified name
// (the DNS query log body, AFM's header and bigip_hostname): FQDN, or
// Hostname when there is none.
func (c *Ctx) FullName() string {
	if c.FQDN != "" {
		return c.FQDN
	}
	return c.Hostname
}

// State returns the state a product keeps across its lines (for example APM's
// open sessions), creating it with init on first use and after each reboot of the
// machine. A product runs on one machine, so key has to be its own. Each worker owns
// its Ctx, so the map needs no lock.
func (c *Ctx) State(key string, init func() any) any {
	if c.state == nil {
		c.state = map[string]state{}
	}
	s, ok := c.state[key]
	if !ok || c.Rebooted.After(s.rebooted) {
		s = state{init(), c.Rebooted}
		c.state[key] = s
	}
	return s.value
}

// Setting is like State for a part of the machine's configuration, such as an address,
// which a reboot does not change.
func (c *Ctx) Setting(key string, init func() any) any {
	if c.settings == nil {
		c.settings = map[string]any{}
	}
	v, ok := c.settings[key]
	if !ok {
		v = init()
		c.settings[key] = v
	}
	return v
}

// Host is the machine a product's logs come from. BIG-IP modules run on the
// BIG-IP unit; NGINX Plus and App Protect run on separate NGINX hosts; F5OS
// audit logs come from the rSeries platform the BIG-IP tenant runs on.
type Host int

const (
	// HostBIGIP is the BIG-IP unit (the default).
	HostBIGIP Host = iota
	// HostNGINX is an NGINX Plus server.
	HostNGINX
	// HostPlatform is the F5OS platform.
	HostPlatform
)

// Product is one F5 product's log emitter. Name is the config token
// (e.g. "asm", "afm"). Host is the machine it logs from. Build returns one
// syslog-shaped log line for the product, drawing all randomness from r; the
// generator sets c.Hostname to the product's host before calling it.
// SplunkSourceType is the sourcetype a sender gives the product's lines in
// Splunk, empty when there is no established one.
type Product struct {
	Name             string
	Host             Host
	SplunkSourceType string
	Build            func(r *rand.Rand, c *Ctx) string
}
