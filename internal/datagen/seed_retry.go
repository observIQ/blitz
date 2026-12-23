package datagen

import (
	"context"
	"errors"
	"fmt"
	"math"
	"math/rand"

	"go.uber.org/zap"
)

// MaxSeedTries is how many random seeds TrySeeds tries. When none of them will do, the
// reason is most likely what was asked for.
const MaxSeedTries = 25

// randomSeed draws a shared seed. It is a variable for the tests.
var randomSeed = rand.Int63 // #nosec G404 -- a seed for simulated data

// SeedError marks an error that another seed may not give, because what this one drew
// makes the environment impossible. An error that every seed gives, such as too few
// addresses for the machines, must not be one.
type SeedError struct{ Err error }

func (e *SeedError) Error() string { return e.Err.Error() }

// Unwrap returns the marked error.
func (e *SeedError) Unwrap() error { return e.Err }

// TrySeeds returns what build makes from seeds. If seeds.Shared is negative, build gets a
// random one instead. When it then returns a SeedError, it is called again with another
// one, up to MaxSeedTries times or until ctx is done. No other seed changes. The random
// ones begin with first, for a seed that was drawn before and is in use elsewhere.
//
// Each call gets a copy of seeds. Build must keep nothing from a call that failed.
func TrySeeds(ctx context.Context, logger *zap.Logger, seeds *SeedConfig, build func(*SeedConfig) (*Environment, error), first ...int64) (*Environment, error) {
	random := seeds.Shared < 0
	tried := map[int64]bool{}
	for {
		try := *seeds
		if random {
			if n := len(tried); n < len(first) {
				try.Shared = first[n]
			} else {
				try.Shared = randomSeed()
			}
			for tried[try.Shared] {
				try.Shared = (try.Shared + 1) & math.MaxInt64
			}
			tried[try.Shared] = true
		}
		shared := try.Shared
		try.Init(logger)
		env, err := build(&try)
		if err == nil {
			return env, nil
		}
		var impossible *SeedError
		if !errors.As(err, &impossible) {
			return nil, err
		}
		if !random {
			return nil, fmt.Errorf("impossible environment with this seed (%d): %w", shared, err)
		}
		logger.Warn("impossible environment with this random seed",
			zap.Int64("shared", shared), zap.Int("try", len(tried)), zap.Int("max_tries", MaxSeedTries), zap.Error(err))
		if ctx.Err() != nil {
			return nil, fmt.Errorf("stopped while trying random seeds: %w", ctx.Err())
		}
		if len(tried) == MaxSeedTries {
			return nil, fmt.Errorf("no valid environment with %d random seeds, so the requested environment is likely impossible. The last reason: %w", MaxSeedTries, err)
		}
	}
}
