package output

import (
	"context"
	"testing"
	"time"

	"github.com/observiq/blitz/embed"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

type launchedOutput struct {
	Output
	launched time.Time
}

func (o *launchedOutput) SetLaunched(t time.Time) { o.launched = t }

func TestMultiOutputPassesTheLaunchOn(t *testing.T) {
	wants, plain := &launchedOutput{Output: &fakeOutput{}}, &fakeOutput{}
	m, err := NewMultiOutput(zap.NewNop(), embed.TelemetrySettings{}, FanOutChild{Type: "a", Output: plain}, FanOutChild{Type: "b", Output: wants})
	require.NoError(t, err)
	at := time.Now()
	m.SetLaunched(at)
	require.Equal(t, at, wants.launched)
	require.NoError(t, m.Stop(context.Background()))
}
