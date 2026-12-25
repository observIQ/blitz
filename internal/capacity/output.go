package capacity

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"sync/atomic"
	"time"
)

// Output is what a measurement needs from an output.
type Output interface {
	// Measure makes the output ask m before everything that it sends from now on, and
	// tell it the result. It then sends nothing twice, and drops what m does not let
	// out. Call it before the first record.
	Measure(m *Meter)
	// CapacityTraits says how to load the output and what its results prove.
	CapacityTraits() Traits
}

// Raiser is an Output that has a load of its own, see ByWorkers and ByScrape.
type Raiser interface {
	Output
	// RaiseLoad sets the load, which is never lower than before.
	RaiseLoad(n int) error
}

// Proof is what a count of records proves.
type Proof string

// What a count can prove.
const (
	// ProofConfirmed: the target answered that it took them.
	ProofConfirmed Proof = "confirmed"
	// ProofWritten: they were written, and a target that is too slow holds Blitz back.
	ProofWritten Proof = "written"
	// ProofSent: they were sent. A lost one is not visible.
	ProofSent Proof = "sent"
	// ProofGenerated: they were generated, and went nowhere.
	ProofGenerated Proof = "generated"
)

// hasTarget reports whether the rate can be that of the target, not only of Blitz.
func (p Proof) hasTarget() bool { return p == ProofConfirmed || p == ProofWritten }

// LoadKind is how the load of an output rises.
type LoadKind int

// The ways in which a load can rise.
const (
	// ByWorkers: with the workers of the output, a Raiser. Each sends one request at a
	// time, and the generator is as fast as they let it.
	ByWorkers LoadKind = iota
	// ByRate: with the rate of the generator. The output sends one request at a time.
	ByRate
	// ByScrape: with the size of the response that the target fetches, from a Raiser.
	ByScrape
)

// Traits describe an output to a measurement.
type Traits struct {
	// Title names the target.
	Title string
	Load  LoadKind
	Proof Proof
	// Meaning says in plain words what the result counts.
	Meaning string
	// Records are what it counts, such as "events".
	Records string
	// OneSender says that the target may take more from several senders, although this
	// output is only one.
	OneSender bool
	// Compressed says that requests are compressed.
	Compressed bool
	// BatchSetting is the setting for the records in a request, and SizeSetting the one
	// for its size. They are empty if there is none.
	BatchSetting, SizeSetting string
	// Advice returns lines that say how to use a recommendation. It can be nil.
	Advice func(Recommendation) []string
}

// ErrEnded settles records that were not sent because the measurement has ended.
var ErrEnded = errors.New("the measurement has ended")

// Probe holds the meter of an output that can be measured. The zero value measures
// nothing. It is safe for concurrent use.
type Probe struct{ meter atomic.Pointer[Meter] }

// Measure implements Output.
func (p *Probe) Measure(m *Meter) { p.meter.Store(m) }

// Meter returns the meter, or nil if nothing is measured.
func (p *Probe) Meter() *Meter { return p.meter.Load() }

// Write runs write, which sends v without an answer, and settles the records in it with
// the result. In a measurement, the meter counts it. Once that has ended, Write settles
// them with ErrEnded instead. It then returns nil, because nothing has failed.
func (p *Probe) Write(v Volume, settle func(error), write func() error) error {
	var err error
	switch m := p.Meter(); {
	case m == nil:
		err = write()
	case m.Begin(v):
		err = m.write(v, write)
	default:
		settle(ErrEnded)
		return nil
	}
	settle(err)
	return err
}

// write runs write after Begin, and counts the result.
func (m *Meter) write(v Volume, write func() error) error {
	start := m.clock.Now()
	if err := write(); err != nil {
		m.Fail(TimedOut(err), err.Error())
		return err
	}
	m.held(m.clock.Since(start))
	m.Accept(v)(nil)
	return nil
}

// Unreachable ends a measurement because there is no connection to the target.
func (p *Probe) Unreachable(err error) {
	if m := p.Meter(); m != nil {
		m.Stop(StopError, err.Error())
	}
}

// TimedOut reports whether err says that something took too long.
func TimedOut(err error) bool {
	var netErr net.Error
	return errors.Is(err, context.DeadlineExceeded) || errors.Is(err, os.ErrDeadlineExceeded) || errors.As(err, &netErr) && netErr.Timeout()
}

// Fetch is a response that the target has read to its end.
type Fetch struct {
	// Load is that of RaiseLoad when the response was made.
	Load int
	// Size is that of the response.
	Size Volume
	// Took is the time from the request to the end, and Making the part of it in which
	// Blitz made the response.
	Took, Making time.Duration
	// Timeout is how long it could have taken. Assumed says that the target did not
	// tell.
	Timeout time.Duration
	Assumed bool
}

// CollectorQueue returns the lines of the sending_queue settings of an exporter of the
// OpenTelemetry Collector that sends as rec says.
func CollectorQueue(rec Recommendation) []string {
	return []string{
		"  sending_queue:",
		fmt.Sprintf("    num_consumers: %d", rec.Workers),
		"    batch:",
		"      sizer: items",
		fmt.Sprintf("      min_size: %d", rec.RequestEvents),
		fmt.Sprintf("      max_size: %d", rec.RequestEvents),
	}
}
