package resource

import (
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/observiq/blitz/internal/condition"
	"github.com/observiq/blitz/internal/datagen"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

func upgraded(clock clockwork.Clock) *condition.Hook {
	on := datagen.Endpoint{MachineID: "system/web-01"}
	return condition.NewSet(zap.NewNop(), clock, []condition.Effect{{
		Target: on, From: clock.Now().Add(time.Second),
		Attributes: map[string]string{"os.version": "2", "service.name": "nginx", "service.version": "1.26.3"},
	}}).Hook(on)
}

func TestRecordFollowsTheMachine(t *testing.T) {
	clock := clockwork.NewFakeClock()
	before := map[string]any{"host.name": "web-01", "os.version": "1"}
	s := NewStaticResources(before).Under(upgraded(clock))
	first := s.Record()
	require.Equal(t, before, first)

	clock.Advance(time.Second)
	after := map[string]any{"host.name": "web-01", "os.version": "2", "service.name": "nginx", "service.version": "1.26.3"}
	require.Equal(t, after, s.Record())
	require.Equal(t, before, first, "an earlier record keeps its attributes")
	require.Zero(t, testing.AllocsPerRun(100, func() { s.Record() }))

	after["k"] = "v"
	require.Equal(t, after, s.Record("k", "v"))
	require.NotContains(t, s.Record(), "k")
}

func TestAGeneratorKeepsItsOwnServiceName(t *testing.T) {
	clock := clockwork.NewFakeClock()
	s := NewStaticResources(map[string]any{"service.name": "checkout"}).Under(upgraded(clock))
	clock.Advance(time.Second)
	require.Equal(t, map[string]any{"service.name": "checkout", "os.version": "2"}, s.Record())
}

// The cost of the hook on the path of every record.
func BenchmarkRecord(b *testing.B) {
	attrs := map[string]any{"host.name": "web-01"}
	b.Run("no hook", func(b *testing.B) {
		s := NewStaticResources(attrs)
		for b.Loop() {
			s.Record()
		}
	})
	b.Run("hook", func(b *testing.B) {
		s := NewStaticResources(attrs).Under(upgraded(clockwork.NewRealClock()))
		for b.Loop() {
			s.Record()
		}
	})
}
