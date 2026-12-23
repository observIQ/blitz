// Package scaletest helps tests notice work that grows with the square of a fleet.
package scaletest

import (
	"math"
	"runtime"
	"runtime/debug"
	"testing"
	"time"
)

// RequireLinear checks that work on four times the machines takes about four times as
// long, and not 16 times. prepare returns the work on a number of machines, and is not
// part of the time. It measures the processor time of the whole process, so a computer that
// is busy with other programs does not matter. Do not call it in a parallel test.
func RequireLinear(t testing.TB, small int, prepare func(machines int) (work func())) {
	t.Helper()
	requireLinear(t, small, 20*time.Second, prepare)
}

// requireLinear is RequireLinear, which tries again for as long as patience.
func requireLinear(t testing.TB, small int, patience time.Duration, prepare func(machines int) (work func())) {
	t.Helper()
	took := func(machines int) time.Duration {
		work := prepare(machines)
		runtime.GC() // so that the work does not pay for what prepare left
		// The collector works on every idle processor, and small work is done before it starts.
		defer debug.SetGCPercent(debug.SetGCPercent(-1))
		start := busy(t)
		work()
		return max(1, busy(t)-start)
	}
	// A busy computer still adds to the time, through its caches, so the fastest run is the
	// best measure.
	few, many := time.Duration(math.MaxInt64), time.Duration(math.MaxInt64)
	deadline := time.Now().Add(patience)
	for i := 0; i < 3 || time.Now().Before(deadline); i++ {
		few, many = min(few, took(small)), min(many, took(4*small))
		if i >= 2 && float64(many)/float64(few) < 9 {
			return
		}
	}
	t.Fatalf("four times the machines take %.1f times as long: %s and %s", float64(many)/float64(few), many, few)
}
