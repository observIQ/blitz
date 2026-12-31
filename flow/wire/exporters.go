package wire

import (
	"net/netip"
	"time"

	"github.com/observiq/blitz/embed"
)

// Exporters keeps track of when the devices booted whose records go out in one
// sequence of datagrams. The zero value is ready to use. It is not safe for
// concurrent use.
type Exporters struct {
	// Launched is when a device booted whose records do not say so.
	Launched time.Time
	// boots grows with the distinct exporter addresses, of which there are few.
	boots map[netip.Addr]time.Time
}

// Boot returns when the device that exports f booted.
func (x *Exporters) Boot(f embed.FlowRecord) time.Time {
	if f.ExporterBootTime.IsZero() {
		return x.Launched
	}
	return f.ExporterBootTime
}

// Rebooted reports whether the device that exports f has booted again since its last
// record, so that its counters and templates are gone. With several devices in one
// sequence it is always false: a collector takes them for one device, which goes on.
func (x *Exporters) Rebooted(f embed.FlowRecord) bool {
	boot := x.Boot(f)
	if boot.IsZero() {
		return false
	}
	addr, _ := netip.AddrFromSlice(f.ExporterIP)
	addr = addr.Unmap()
	last, known := x.boots[addr]
	if known && !boot.After(last) {
		return false // or a late record from before the reboot
	}
	if x.boots == nil {
		x.boots = map[netip.Addr]time.Time{}
	}
	x.boots[addr] = boot
	return known && len(x.boots) == 1
}
