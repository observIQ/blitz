package workload

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/observiq/blitz/internal/condition"
)

var (
	start  = time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	normal = &condition.State{Rate: 1, Latency: 1}
)

func TestLoadIsSteadyAndPlausible(t *testing.T) {
	means := map[float64]bool{}
	for i := range 50 {
		l := Of(fmt.Sprintf("system/m-%d", i))
		require.Equal(t, l, Of(fmt.Sprintf("system/m-%d", i)), "the same machine, the same load")
		lowest, highest := 1.0, 0.0
		for at := range 24 * 60 {
			now := start.Add(time.Duration(at) * time.Minute)
			v := l.At(now, normal)
			lowest, highest = min(lowest, v), max(highest, v)
			require.InDelta(t, v, l.At(now.Add(time.Second), normal), 0.005, "it does not jump")
			require.LessOrEqual(t, l.Swing(now), 1.0)
			require.InDelta(t, v, l.Swing(now)*l.At(start, normal)/l.Swing(start), 1e-9, "the swing is the same curve")
		}
		require.Greater(t, lowest, 0.05)
		require.Less(t, highest, 0.8)
		require.Greater(t, highest-lowest, 0.1, "it has ups and downs")
		means[l.At(start, normal)] = true
	}
	require.Len(t, means, 50, "every machine has its own")
}

func TestLoadFollowsTheState(t *testing.T) {
	l := Of("system/a")
	v := l.At(start, normal)
	require.InDelta(t, v*1.2, l.At(start, &condition.State{Rate: 0.8, Latency: 1.5}), 1e-9)
	require.Zero(t, l.At(start, &condition.State{Rate: 1, Latency: 1, Absent: true, Stopped: true}))
	require.InDelta(t, v, l.At(start, &condition.State{Rate: 1, Latency: 1, Absent: true}), 1e-9, "cut off, it works on")
	for at := range 24 * 60 {
		require.LessOrEqual(t, l.At(start.Add(time.Duration(at)*time.Minute), &condition.State{Rate: 1, Latency: 100}), 1.0)
	}
}

// The integral has to agree with the curve over any time, also years later.
func TestBetweenIsTheSumOfAt(t *testing.T) {
	strained := &condition.State{Rate: 1, Latency: 1.3}
	for _, l := range []*Load{Of("system/a"), Of("mainframe/b")} {
		for _, from := range []time.Time{start, start.AddDate(9, 0, 0), time.Unix(-1000, 0)} {
			for _, length := range []time.Duration{0, time.Second, 11 * time.Minute, 7 * time.Hour, 50 * time.Hour} {
				const steps = 20000
				sum := 0.0
				for i := range steps {
					sum += l.At(from.Add(length*time.Duration(2*i+1)/(2*steps)), strained)
				}
				want := sum / steps * length.Seconds()
				require.InDelta(t, want, l.Between(from, from.Add(length), strained), 1e-3+want*1e-5, "%s from %s", length, from)
			}
		}
	}
	require.Zero(t, Of("system/a").Between(start, start.Add(time.Hour), &condition.State{Stopped: true}))
}

// Two instances on different processors have to agree to the last bit. This fails
// where the compiler fuses a multiplication and an addition, such as on arm64.
func TestLoadIsTheSameEverywhere(t *testing.T) {
	strained := &condition.State{Rate: 0.9, Latency: 1.3}
	h := sha256.New()
	for i := range 20 {
		l := Of(fmt.Sprintf("system/m-%d", i))
		for step := range 200 {
			now := start.Add(time.Duration(step) * 437 * time.Second)
			_, _ = fmt.Fprintf(h, "%x %x %x\n", l.At(now, strained), l.Swing(now), l.Between(start, now, strained))
		}
	}
	require.Equal(t, "afed45cac29b9c2c7b32aee43f912bdbbc2e3925a0f4e7ac16b57f244b861e11", hex.EncodeToString(h.Sum(nil)))
}
