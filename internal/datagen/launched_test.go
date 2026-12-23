package datagen

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestOnlyTheFirstLaunchCounts(t *testing.T) {
	var none *Environment
	none.SetLaunched(time.Now())
	require.Zero(t, none.Launched())

	env := &Environment{}
	require.Zero(t, env.Launched())
	at := time.Now()
	env.SetLaunched(at)
	env.SetLaunched(at.Add(-time.Hour))
	require.True(t, env.Launched().Equal(at))
	require.Equal(t, at.Round(0), env.Launched(), "without a monotonic clock, which the simulated times do not have")

	// Another instance has said so.
	env = &Environment{Start: at.Add(-time.Hour).Round(0)}
	env.SetLaunched(at)
	require.Equal(t, env.Start, env.Launched())
	require.True(t, env.Start.Before(at))
}

func TestValidateStart(t *testing.T) {
	for name, tc := range map[string]struct {
		start time.Time
		want  string
	}{
		"not known": {time.Time{}, ""},
		"now":       {time.Now(), ""},
		"too early": {time.Date(1969, 12, 31, 0, 0, 0, 0, time.UTC), "the simulation starts in the year 1969, want 1970 to 2200"},
		"too late":  {time.Date(2201, 1, 1, 0, 0, 0, 0, time.UTC), "the simulation starts in the year 2201, want 1970 to 2200"},
	} {
		t.Run(name, func(t *testing.T) {
			err := ValidateStart(&Environment{Start: tc.start})
			if tc.want == "" {
				require.NoError(t, err)
				return
			}
			require.EqualError(t, err, tc.want)
		})
	}
}
