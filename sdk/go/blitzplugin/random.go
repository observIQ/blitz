package blitzplugin

import (
	"encoding/binary"
	"math"
)

// Random makes random numbers that every language can repeat. It is the
// SplitMix64 generator, and docs/plugin-interface.md defines every method exactly.
//
// It is also a Source for math/rand/v2, whose other distributions only Go can
// repeat. It is not safe for concurrent use.
type Random struct {
	state uint64
}

// NewRandom returns a generator that starts from a state.
func NewRandom(state uint64) *Random { return &Random{state: state} }

// DeriveRandom returns a generator for one purpose, such as a tick, named by
// numbers. Generators with other numbers are unrelated, so the order in which they
// are used does not matter.
func DeriveRandom(seed int64, numbers ...uint64) *Random {
	state := NewRandom(uint64(seed)).Uint64() // #nosec G115 -- the two's complement is meant
	for _, number := range numbers {
		state = NewRandom(state ^ number).Uint64()
	}
	return NewRandom(state)
}

// Uint64 returns a number from 0 to 2^64 - 1.
func (r *Random) Uint64() uint64 {
	r.state += 0x9E3779B97F4A7C15
	z := r.state
	z = (z ^ z>>30) * 0xBF58476D1CE4E5B9
	z = (z ^ z>>27) * 0x94D049BB133111EB
	return z ^ z>>31
}

// Below returns a number from 0 to limit - 1, all equally likely. It panics if
// limit is 0.
func (r *Random) Below(limit uint64) uint64 {
	if limit == 0 {
		panic("blitzplugin: there is no number below 0")
	}
	uneven := -limit % limit // 2^64 mod limit: how many of the highest values would favor some results.
	for {
		if drawn := r.Uint64(); drawn <= math.MaxUint64-uneven {
			return drawn % limit
		}
	}
}

// Float64 returns a number from 0 up to but not including 1.
func (r *Random) Float64() float64 {
	return float64(r.Uint64()>>11) / (1 << 53)
}

// Bytes returns n random bytes, such as 16 for a trace ID.
func (r *Random) Bytes(n int) []byte {
	b := make([]byte, 0, n+7)
	for len(b) < n {
		b = binary.BigEndian.AppendUint64(b, r.Uint64())
	}
	return b[:n]
}

// Choice returns one of the options, all equally likely. It panics if there are
// none.
func Choice[T any](r *Random, options []T) T {
	if len(options) == 0 {
		panic("blitzplugin: there is nothing to choose from")
	}
	return options[r.Below(uint64(len(options)))]
}
