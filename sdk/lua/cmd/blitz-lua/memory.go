package main

import (
	"math"
	"runtime/debug"
	"runtime/metrics"
	"time"
)

// memoryInterval is how often the use of memory is checked. A script can allocate
// some hundred MiB in that time.
const memoryInterval = 50 * time.Millisecond

// limitMemory calls exceeded once when the program uses more than limit bytes. The
// garbage collector works harder from seven eighths of that on, so what is over
// the limit is in use. This is in the program, since GOMEMLIMIT alone does not stop
// anything, and Blitz does not pass it on.
func limitMemory(limit uint64, exceeded func()) {
	debug.SetMemoryLimit(int64(min(limit-limit/8, math.MaxInt64))) // #nosec G115 -- capped
	go func() {
		// The same difference that the garbage collector goes by.
		samples := []metrics.Sample{{Name: "/memory/classes/total:bytes"}, {Name: "/memory/classes/heap/released:bytes"}}
		for range time.Tick(memoryInterval) {
			metrics.Read(samples)
			if samples[0].Value.Uint64()-samples[1].Value.Uint64() > limit {
				exceeded()
				return
			}
		}
	}()
}
