package otlpgrpc

import (
	"errors"
	"fmt"
	"testing"

	"github.com/jonboulle/clockwork"
	"github.com/observiq/blitz/internal/capacity"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

func TestMeterSeesTheAnswers(t *testing.T) {
	o, err := New(zap.NewNop(), WithHost("127.0.0.1"), WithPort("1"))
	require.NoError(t, err)
	request := wrapperspb.String("some bytes")
	answered, ok := o.begin(3, request)
	require.True(t, ok)
	answered(nil, nil) // Nothing is measured.

	failed := func(code codes.Code) error {
		return fmt.Errorf("failed to export logs: %w", status.Error(code, "no"))
	}
	for name, c := range map[string]struct {
		err, rejected error
		first         bool // nothing was accepted before
		want          capacity.StopReason
	}{
		"accepted":          {},
		"exhausted":         {err: failed(codes.ResourceExhausted), want: capacity.StopOverload},
		"exhausted at once": {err: failed(codes.ResourceExhausted), first: true, want: capacity.StopOverload},
		"too slow":          {err: failed(codes.DeadlineExceeded), want: capacity.StopOverload},
		"unavailable":       {err: failed(codes.Unavailable), want: capacity.StopOverload},
		"nobody there":      {err: failed(codes.Unavailable), first: true, want: capacity.StopError},
		"not allowed":       {err: failed(codes.PermissionDenied), want: capacity.StopError},
		"partly rejected":   {rejected: errors.New("collector rejected 1"), want: capacity.StopOverload},
	} {
		m := capacity.NewMeter(1<<20, clockwork.NewFakeClock())
		o.Measure(m)
		if !c.first {
			answered, ok = o.begin(3, request)
			require.True(t, ok)
			answered(nil, nil)
			require.EqualValues(t, 3, m.Totals().Confirmed.Events)
			require.EqualValues(t, 12, m.Totals().Confirmed.Bytes)
		}
		answered, ok = o.begin(3, request)
		require.True(t, ok)
		answered(c.err, c.rejected)
		reason, _ := m.Stopped()
		require.Equal(t, c.want, reason, name)
		if c.want != "" {
			_, ok = o.begin(3, request)
			require.False(t, ok)
		}
	}

	require.NoError(t, o.RaiseLoad(3))
	require.Equal(t, 3, o.workerManager.GetActiveWorkerCount())
	require.NoError(t, o.Stop(t.Context()))
	require.Error(t, o.RaiseLoad(4))
}
