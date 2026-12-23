package blitzplugin_test

import (
	"encoding/binary"
	"encoding/hex"
	"math"
	"math/rand/v2"
	"os"
	"regexp"
	"strconv"
	"testing"

	"github.com/observiq/blitz/sdk/go/blitzplugin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var _ rand.Source = (*blitzplugin.Random)(nil)

func TestUint64IsThePublishedSplitMix64(t *testing.T) {
	// The outputs that https://rosettacode.org/wiki/Pseudo-random_numbers/Splitmix64 asks for.
	r := blitzplugin.NewRandom(1234567)
	for _, want := range []uint64{
		6457827717110365317, 3203168211198807973, 9817491932198370423, 4593380528125082431, 16408922859458223821,
	} {
		require.Equal(t, want, r.Uint64())
	}
}

func TestDeriveRandom(t *testing.T) {
	first := blitzplugin.NewRandom(math.MaxUint64 - 4).Uint64() // -5 in two's complement
	assert.Equal(t, blitzplugin.NewRandom(first).Uint64(), blitzplugin.DeriveRandom(-5).Uint64())
	second := blitzplugin.NewRandom(first ^ 9).Uint64()
	assert.Equal(t, blitzplugin.NewRandom(second).Uint64(), blitzplugin.DeriveRandom(-5, 9).Uint64())

	seen := map[uint64]bool{}
	for seed := range int64(40) {
		for index := range uint64(40) {
			seen[blitzplugin.DeriveRandom(seed-20, index).Uint64()] = true
		}
	}
	assert.Len(t, seen, 1600)
}

// stateBefore returns the state from which the next Uint64 is want. SplitMix64
// is a bijection of its state, so its steps can be undone.
func stateBefore(want uint64) uint64 {
	inverse := func(odd uint64) uint64 { // of a multiplication, by Newton's method
		x := odd
		for range 5 {
			x *= 2 - odd*x
		}
		return x
	}
	z := want
	z = z ^ z>>31 ^ z>>62
	z *= inverse(0x94D049BB133111EB)
	z = z ^ z>>27 ^ z>>54
	z *= inverse(0xBF58476D1CE4E5B9)
	z = z ^ z>>30 ^ z>>60
	return z - 0x9E3779B97F4A7C15
}

func TestBelow(t *testing.T) {
	assert.Zero(t, blitzplugin.NewRandom(0).Below(1))
	assert.Equal(t, blitzplugin.NewRandom(3).Uint64()&0xFF, blitzplugin.NewRandom(3).Below(256))
	assert.Panics(t, func() { blitzplugin.NewRandom(0).Below(0) })

	// 2^64 is 1 more than a multiple of 3, so the highest value is not usable, and
	// the one after it counts.
	state := stateBefore(math.MaxUint64)
	next := blitzplugin.NewRandom(state)
	require.Equal(t, uint64(math.MaxUint64), next.Uint64())
	assert.Equal(t, next.Uint64()%3, blitzplugin.NewRandom(state).Below(3))
	// With a power of two every value is usable.
	assert.Equal(t, uint64(7), blitzplugin.NewRandom(state).Below(8))
	assert.Equal(t, uint64(2), blitzplugin.NewRandom(stateBefore(math.MaxUint64-1)).Below(3), "the highest usable value")
}

// The table in the contract, which the SDKs of all languages are tested with.
func TestValuesInTheContract(t *testing.T) {
	got := map[string]string{
		"Random(0).uint64()":                 strconv.FormatUint(blitzplugin.NewRandom(0).Uint64(), 10),
		"Random(-1).uint64()":                strconv.FormatUint(blitzplugin.NewRandom(math.MaxUint64).Uint64(), 10),
		"Random.derive(7, 0).uint64()":       strconv.FormatUint(blitzplugin.DeriveRandom(7, 0).Uint64(), 10),
		"Random.derive(7, 1).random()":       strconv.FormatFloat(blitzplugin.DeriveRandom(7, 1).Float64(), 'g', -1, 64),
		"Random.derive(7, 1).bytes(8).hex()": "'" + hex.EncodeToString(blitzplugin.DeriveRandom(7, 1).Bytes(8)) + "'",
		"Random.derive(-9223372036854775808, 3).below(1000)": strconv.FormatUint(
			blitzplugin.DeriveRandom(math.MinInt64, 3).Below(1000), 10),
	}
	contract, err := os.ReadFile("../../../docs/plugin-interface.md")
	require.NoError(t, err)
	want := map[string]string{}
	for _, row := range regexp.MustCompile("(?m)^\\| `(Random\\S.*?)` \\| `(.+?)` \\|$").FindAllStringSubmatch(string(contract), -1) {
		want[row[1]] = row[2]
	}
	require.NotEmpty(t, want)
	assert.Equal(t, want, got)
}

func TestFloat64(t *testing.T) {
	assert.Equal(t, float64(blitzplugin.NewRandom(3).Uint64()>>11)/(1<<53), blitzplugin.NewRandom(3).Float64())
	assert.Equal(t, 1-1.0/(1<<53), blitzplugin.NewRandom(stateBefore(math.MaxUint64)).Float64())
}

func TestChoice(t *testing.T) {
	options := []string{"a", "b", "c"}
	assert.Equal(t, options[blitzplugin.NewRandom(8).Below(3)], blitzplugin.Choice(blitzplugin.NewRandom(8), options))
	assert.PanicsWithValue(t, "blitzplugin: there is nothing to choose from", func() {
		blitzplugin.Choice(blitzplugin.NewRandom(8), []string{})
	})
}

func TestBytesAreBigEndianWords(t *testing.T) {
	var want []byte
	want = binary.BigEndian.AppendUint64(want, 6457827717110365317)
	want = binary.BigEndian.AppendUint64(want, 3203168211198807973)
	assert.Equal(t, want, blitzplugin.NewRandom(1234567).Bytes(16))
	assert.Equal(t, want[:11], blitzplugin.NewRandom(1234567).Bytes(11))
	assert.Empty(t, blitzplugin.NewRandom(0).Bytes(0))
}
