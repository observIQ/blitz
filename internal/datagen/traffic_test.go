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
