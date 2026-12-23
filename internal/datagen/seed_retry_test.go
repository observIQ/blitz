package datagen

import (
	"context"
	"errors"
	"fmt"
	"math"
	"testing"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

// drawSeeds makes the random seeds the given ones, and then the last one again and again.
func drawSeeds(t *testing.T, seeds ...int64) {
	t.Helper()
	orig := randomSeed
	t.Cleanup(func() { randomSeed = orig })
	randomSeed = func() int64 {
		seed := seeds[0]
		if len(seeds) > 1 {
			seeds = seeds[1:]
		}
		return seed
	}
}

// loggedSeeds returns the shared seeds of the log entries with a message.
func loggedSeeds(logs *observer.ObservedLogs, message string) []int64 {
	var out []int64
	for _, e := range logs.FilterMessage(message).All() {
		out = append(out, e.ContextMap()["shared"].(int64))
	}
	return out
}

const (
	seedsUsed    = "datagen seeds initialized"
	seedRejected = "impossible environment with this random seed"
)

func TestARejectedRandomSeedGivesWayToAnother(t *testing.T) {
	drawSeeds(t, 11, 22, 33)
	core, logs := observer.New(zap.InfoLevel)
	seeds := NewSeedConfig()
	seeds.Users = 5
	asked := *seeds
	want := &Environment{}
	var tried []int64
	env, err := TrySeeds(context.Background(), zap.New(core), seeds, func(s *SeedConfig) (*Environment, error) {
		tried = append(tried, s.ResolveSeed(IdentitySystems))
		require.EqualValues(t, 5, s.ResolveSeed(IdentityUsers), "a seed that the user set stays")
		s.Networks = 1 // stays in this try
		if s.Shared != 33 {
			return &Environment{}, fmt.Errorf("deeper: %w", &SeedError{fmt.Errorf("no room with %d", s.Shared)})
		}
		return want, nil
	})
	require.NoError(t, err)
	require.Same(t, want, env)
	require.Equal(t, []int64{11, 22, 33}, tried)
	require.Equal(t, asked, *seeds, "the input stays as it is")

	require.Equal(t, []int64{11, 22, 33}, loggedSeeds(logs, seedsUsed), "the last one is in use")
	require.Equal(t, []int64{11, 22}, loggedSeeds(logs, seedRejected))
	for i, e := range logs.FilterMessage(seedRejected).All() {
		require.Equal(t, zapcore.WarnLevel, e.Level)
		require.Equal(t, fmt.Sprintf("deeper: no room with %d", 11*(i+1)), e.ContextMap()["error"])
	}
}

func TestTheSearchForASeedEnds(t *testing.T) {
	for name, draws := range map[string][]int64{
		"the same seed drawn again and again": {7},
		"the largest seed":                    {math.MaxInt64},
	} {
		t.Run(name, func(t *testing.T) {
			drawSeeds(t, draws...)
			core, logs := observer.New(zap.InfoLevel)
			tried := map[int64]bool{}
			calls := 0
			env, err := TrySeeds(context.Background(), zap.New(core), NewSeedConfig(), func(s *SeedConfig) (*Environment, error) {
				calls++
				tried[s.Shared] = true
				require.GreaterOrEqual(t, s.Shared, int64(0))
				return nil, &SeedError{fmt.Errorf("reason %d", calls)}
			})
			require.Nil(t, env)
			require.EqualError(t, err, "no valid environment with 25 random seeds, so the requested environment is likely impossible. The last reason: reason 25")
			require.Equal(t, 25, calls)
			require.Len(t, tried, 25, "each try has a seed of its own")
			require.Len(t, loggedSeeds(logs, seedRejected), 25)
		})
	}
}

// TestARandomSeedThatIsInUseComesFirst has one that Blitz drew before, and a draw that
// gives the same one again.
func TestARandomSeedThatIsInUseComesFirst(t *testing.T) {
	try := func(shared int64) (tried []int64) {
		drawSeeds(t, 5, 22)
		seeds := NewSeedConfig()
		seeds.Shared = shared
		_, _ = TrySeeds(context.Background(), zap.NewNop(), seeds, func(s *SeedConfig) (*Environment, error) {
			if tried = append(tried, s.Shared); len(tried) < 3 {
				return nil, &SeedError{errors.New("no room")}
			}
			return &Environment{}, nil
		}, 5)
		return tried
	}
	require.Equal(t, []int64{5, 6, 22}, try(-1))
	require.Equal(t, []int64{42}, try(42), "the seed of a user counts more")
}

func TestASeedOfTheUserIsNeverReplaced(t *testing.T) {
	for _, seed := range []int64{0, 42} {
		core, logs := observer.New(zap.InfoLevel)
		calls := 0
		reason := errors.New("no room")
		seeds := NewSeedConfig()
		seeds.Shared = seed
		env, err := TrySeeds(context.Background(), zap.New(core), seeds, func(s *SeedConfig) (*Environment, error) {
			calls++
			require.Equal(t, seed, s.Shared)
			return nil, &SeedError{reason}
		})
		require.Nil(t, env)
		require.ErrorIs(t, err, reason)
		require.EqualError(t, err, fmt.Sprintf("impossible environment with this seed (%d): no room", seed))
		require.Equal(t, 1, calls)
		require.Equal(t, []int64{seed}, loggedSeeds(logs, seedsUsed))
		require.Empty(t, loggedSeeds(logs, seedRejected))
	}
}

func TestAnErrorOfEverySeedStopsAtTheFirstTry(t *testing.T) {
	for _, shared := range []int64{-1, 42} {
		core, logs := observer.New(zap.InfoLevel)
		calls := 0
		full := errors.New("too few addresses")
		seeds := NewSeedConfig()
		seeds.Shared = shared
		_, err := TrySeeds(context.Background(), zap.New(core), seeds, func(*SeedConfig) (*Environment, error) {
			calls++
			return nil, full
		})
		require.Equal(t, full, err, "with the text it has")
		require.Equal(t, 1, calls)
		require.Empty(t, loggedSeeds(logs, seedRejected))
	}
}

func TestTheSearchForASeedCanBeStopped(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	calls := 0
	_, err := TrySeeds(ctx, zap.NewNop(), NewSeedConfig(), func(*SeedConfig) (*Environment, error) {
		if calls++; calls == 3 {
			cancel()
		}
		return nil, &SeedError{errors.New("no room")}
	})
	require.ErrorIs(t, err, context.Canceled)
	require.Equal(t, 3, calls)
}

// TestRandomSeedsDiffer pins that seeds drawn at the same moment are different.
func TestRandomSeedsDiffer(t *testing.T) {
	seen := map[int64]bool{}
	for range 1000 {
		s := NewSeedConfig()
		s.Init(zap.NewNop())
		require.GreaterOrEqual(t, s.Shared, int64(0))
		seen[s.Shared] = true
	}
	require.Len(t, seen, 1000)
}
