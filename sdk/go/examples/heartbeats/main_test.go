package main

import (
	"testing"

	environmentv1 "github.com/observiq/blitz/proto/blitz/environment/v1"
	"github.com/observiq/blitz/sdk/go/blitzplugin"
	"github.com/observiq/blitz/sdk/go/blitzplugin/plugintest"
	"github.com/stretchr/testify/require"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
)

func TestHeartbeats(t *testing.T) {
	for name, tc := range map[string]struct {
		instance   string
		partitions []*environmentv1.Partition
		want       []string
	}{
		"alone": {want: []string{
			"heartbeat of web-01", "heartbeat of db-01", "heartbeat of ws-01",
		}},
		"divided": {instance: "b", partitions: []*environmentv1.Partition{
			{Instance: "a", MachineIds: []string{"system/web-01"}},
			{Instance: "b", MachineIds: []string{"network_system/web-01", "system/ws-01", "system/db-01"}},
		}, want: []string{"heartbeat of db-01", "heartbeat of ws-01"}},
	} {
		t.Run(name, func(t *testing.T) {
			host := plugintest.New(t, plugin())
			host.Context.Instance = tc.instance
			host.Context.Environment.Partitions = tc.partitions
			require.NoError(t, host.Initialize(nil))
			records, err := host.Produce(0)
			require.NoError(t, err)
			var got []string
			for _, record := range records {
				logs, err := blitzplugin.Unpack[*logspb.ResourceLogs](record)
				require.NoError(t, err)
				got = append(got, logs.GetScopeLogs()[0].GetLogRecords()[0].GetBody().GetStringValue())
			}
			require.Equal(t, tc.want, got)
		})
	}
}
