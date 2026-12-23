package config

import (
	"context"
	"testing"

	"github.com/observiq/blitz/internal/datagen"
	"github.com/stretchr/testify/require"
)

func TestEnvironmentConfig_OSMix(t *testing.T) {
	percent := func(p float64) *float64 { return &p }
	e := EnvironmentConfig{OSMix: []EnvironmentOSShare{
		{OS: "rhel", Version: "9", Percent: percent(70)},
		{OS: "windows_server", Version: 2022, Percent: percent(30)},
	}}
	require.NoError(t, e.Validate())
	for _, partitions := range [][]string{nil, {"a", "b"}} {
		env, err := e.BuildWith(context.Background(), nil, Needs{Partitions: partitions}, nil)
		require.NoError(t, err)
		names := map[string]int{}
		for _, s := range env.Systems {
			names[s.OSInfo.Name]++
		}
		require.Equal(t, map[string]int{"Red Hat Enterprise Linux": 14, "Microsoft Windows Server 2022": 6}, names)
	}

	e.OSMix[0].Percent = percent(60)
	require.ErrorContains(t, e.Validate(), "the percentages of environment.os_mix add up to 90, not to 100")
	e.OSMix[0].Version = 9.1
	want := `environment.os_mix[0] (rhel): version 9.1 is not text: put it in quotes, such as version: "9.10"`
	require.EqualError(t, e.Validate(), want)
	_, err := e.Build(nil, nil, nil, 0)
	require.EqualError(t, err, want)

	_, err = EnvironmentConfig{OSMix: []EnvironmentOSShare{{OS: "rhel"}}}.Build(nil, nil, []datagen.HostRequirement{{OS: datagen.OSWindows}}, 0)
	require.EqualError(t, err, "environment.os_mix lists no system for a windows host, which a generator needs")
	_, err = EnvironmentConfig{OSMix: []EnvironmentOSShare{{OS: "rhel"}, {OS: "windows_server"}}, Counts: EnvironmentCounts{Systems: 2}}.Build(nil, nil, []datagen.HostRequirement{{OS: datagen.OSWindows}, {OS: datagen.OSWindows}}, 0)
	require.EqualError(t, err, "environment.os_mix has no machine left for a windows host, which a generator needs: raise environment.counts.systems or the percent of its system")
	require.EqualError(t, EnvironmentConfig{OSMix: []EnvironmentOSShare{}}.Validate(), "environment.os_mix is empty: list the systems, or leave it out")
	// The number of systems counts.
	two := []EnvironmentOSShare{{OS: "rhel"}, {OS: "debian"}}
	require.NoError(t, EnvironmentConfig{OSMix: two, Counts: EnvironmentCounts{Systems: 2}}.Validate())
	require.ErrorContains(t, EnvironmentConfig{OSMix: two, Counts: EnvironmentCounts{Systems: 1}}.Validate(), "environment.os_mix[1] (debian): 50% of 1 systems is no machine")
}
