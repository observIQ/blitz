package traffic

import (
	"math"
	"math/bits"

	"github.com/observiq/blitz/internal/datagen"
)

// Every process that shares an environment has to draw the same connections, on
// any architecture. Floating-point functions can differ in the last bit between
// two of them, so all of this is integer arithmetic. The tables below are rounded
// far above that bit, and TestTablesAreTheSameEverywhere pins them.

// one is 1 in the fixed-point numbers of this package, which have 16 fractional
// bits.
const one = 1 << 16

var (
	quantiles [257]int64 // of the standard normal distribution, in steps of 1/256
	powers    [257]int64 // 2^(i/256), with 30 fractional bits
)

func init() {
	for i := range quantiles {
		p := min(max(float64(i)/256, 1.0/512), 511.0/512) // 2.9 standard deviations at most
		quantiles[i] = int64(math.Round(math.Sqrt2 * math.Erfinv(2*p-1) * one))
	}
	for i := range powers {
		powers[i] = int64(math.Round(math.Exp2(float64(i)/256)*(1<<20))) << 10
	}
}

// draws is a sequence of random numbers that starts from a key.
type draws uint64

// keyed combines numbers into the key of a sequence. Two sequences have nothing
// in common when any of the numbers differs.
func keyed(parts ...uint64) draws {
	h := uint64(0)
	for _, p := range parts {
		h = datagen.Mix64(h ^ p)
	}
	return draws(h)
}

func (d *draws) next() uint64 {
	*d += 0x9e3779b97f4a7c15
	return datagen.Mix64(uint64(*d))
}

// first returns only the first number, which makes it a hash of the key.
func (d draws) first() uint64 { return d.next() }

// below returns a number from 0 to n-1.
func (d *draws) below(n int64) int64 {
	hi, _ := bits.Mul64(d.next(), uint64(n)) // #nosec G115 -- n is positive
	return int64(hi)                         // #nosec G115 -- less than n
}

// normal returns a draw from the standard normal distribution, in fixed point.
func (d *draws) normal() int64 {
	v := d.next()
	i, part := v>>56, int64(v>>40&0xffff) // #nosec G115 -- 16 bits
	return quantiles[i] + (quantiles[i+1]-quantiles[i])*part/one
}

// size is a lognormal distribution. Beyond the 2.9th standard deviation it is cut
// off.
type size struct {
	median int64
	spread int64 // the standard deviation of the logarithm to base 2, in fixed point
}

func (d *draws) size(s size) int64 { return scale(s.median, d.normal()*s.spread/one) }

// scale returns v, which is less than 2^32, times 2 to the power of e. That is in
// fixed point and at most 30.
func scale(v, e int64) int64 {
	whole, part := e>>16, e&0xffff
	return v * interpolate(&powers, part) >> min(30-whole, 63)
}

// times returns v, which is not negative, times the fixed-point number f.
func times(v, f int64) int64 {
	hi, lo := bits.Mul64(uint64(v), uint64(f)) // #nosec G115 -- neither is negative
	return int64(hi<<48 | lo>>16)              // #nosec G115 -- far below 2^63 for the numbers here
}

// portion returns v * part / whole, rounded down. None of them is negative, and part is
// at most whole. The product can need more than 64 bits, the result does not.
func portion(v, part, whole int64) int64 {
	hi, lo := bits.Mul64(uint64(v), uint64(part)) // #nosec G115 -- neither is negative
	q, _ := bits.Div64(hi, lo, uint64(whole))     // #nosec G115 -- positive
	return int64(q)                               // #nosec G115 -- at most v
}

// modulo returns the remainder of v / n from 0 to n-1, also for a negative v.
func modulo(v, n int64) int64 { return (v%n + n) % n }

func interpolate(table *[257]int64, part int64) int64 {
	i, rest := part>>8, part&0xff
	return table[i] + (table[i+1]-table[i])*rest>>8
}

// webObject returns the size of something that a web server sends: the sizes of
// files in Barford and Crovella, "Generating representative web workloads", 1998,
// table 1 and section 4.2. 93% have a lognormal size with mu 9.357 and sigma
// 1.318, and the rest a Pareto one from 133 KB on with alpha 1.1.
func (d *draws) webObject() int64 {
	body := d.size(size{median: 11580, spread: 124610})
	if d.below(100) < 93 {
		return min(body, 133_000)
	}
	// u is uniform on (0, 1], so -log2(u) is exponential.
	u := d.next() | 1
	zeros := int64(bits.LeadingZeros64(u))
	fraction := int64(u << zeros << 1 >> 48) // #nosec G115 -- 16 bits
	e := min((zeros+1)*one-fraction, 11*one) // log2(1+f) is about f
	return min(scale(133_000, e*10/11), maxObject)
}

// maxObject is where the sizes of web objects end, so that no connection takes
// more than its minute.
const maxObject = 50_000_000
