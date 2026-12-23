package main

import (
	"testing"

	"github.com/observiq/blitz/sdk/go/blitzplugin"
	"github.com/observiq/blitz/sdk/go/blitzplugin/plugintest"
	"github.com/stretchr/testify/require"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestDoorBadges(t *testing.T) {
	host := plugintest.New(t, plugin())
	err := host.Initialize(map[string]any{"doors": "pharmacy"})
	require.Equal(t, codes.InvalidArgument, status.Code(err))
	require.NoError(t, host.Initialize(map[string]any{"doors": []any{"pharmacy"}}))

	records, err := host.Produce(0)
	require.NoError(t, err)
	require.Len(t, records, 1)
	logs, err := blitzplugin.Unpack[*logspb.ResourceLogs](records[0])
	require.NoError(t, err)
	body := logs.GetScopeLogs()[0].GetLogRecords()[0].GetBody().GetStringValue()
	require.Equal(t, "2024-01-15T09:30:00Z badge accepted user=jsmith door=pharmacy", body)
}
