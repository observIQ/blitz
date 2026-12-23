package datagen

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestTrafficHasTheOriginOfTheChangeEvents(t *testing.T) {
	opts := EnvironmentOpts{Now: clockNow, Changes: ChangeOpts{Duration: time.Hour, Period: month}}
	quiet := clockEnvironment(t, sharedSeed(1), opts)
	require.Nil(t, quiet.Traffic)
	opts.Traffic = true
	seeds := sharedSeed(1)
	env := clockEnvironment(t, seeds, opts)
	require.Equal(t, &Traffic{Start: clockNow, Seed: 1}, env.Traffic)
	seeds.Traffic = 9
	require.Equal(t, &Traffic{Start: clockNow, Seed: 9}, clockEnvironment(t, seeds, opts).Traffic)
	env.Traffic = nil
	require.Equal(t, quiet, env, "it changes nothing else")
}

// Simulated times are those of the wall clock. One with the monotonic reading of time.Now
// would stand still while the computer sleeps, and hide that the clock was set back.
func TestSimulatedTimesHaveNoMonotonicReading(t *testing.T) {
	for name, now := range map[string]time.Time{"given": time.Now(), "not given": {}} {
		t.Run(name, func(t *testing.T) {
			env, err := GenerateEnvironment(sharedSeed(1), &EnvironmentOpts{Now: now, Traffic: true, Changes: ChangeOpts{Duration: time.Hour, Period: month}, Failures: tenMinutes})
			require.NoError(t, err)
			times := []time.Time{env.Traffic.Start}
			for _, c := range env.ChangeEvents {
				times = append(times, c.Time)
			}
			for _, f := range env.Failures {
				times = append(times, f.Time)
			}
			require.NotEmpty(t, env.ChangeEvents)
			require.NotEmpty(t, env.Failures)
			for _, at := range times {
				require.NotContains(t, at.String(), " m=")
			}
		})
	}
}
