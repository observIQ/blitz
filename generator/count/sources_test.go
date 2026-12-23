package count

import (
	"errors"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
)

const why = "every machine is down for good"

func TestARunIsStuckWhenNoSourceCanGoOn(t *testing.T) {
	var first, second atomic.Bool
	first.Store(true)
	second.Store(true)
	var s Sources
	require.NoError(t, s.Stuck(), "nothing has joined")
	s.Join(why, first.Load)
	s.Join(why, second.Load)
	require.NoError(t, s.Stuck())
	first.Store(false)
	require.NoError(t, s.Stuck(), "the other one can still deliver the count")
	second.Store(false)
	require.EqualError(t, s.Stuck(), why)
	second.Store(true)
	require.NoError(t, s.Stuck(), "one came back")
}

func TestAStuckRunNamesEachReasonOnce(t *testing.T) {
	var s Sources
	no := func() bool { return false }
	gone := errors.New("the plugin is gone")
	s.Join(why, no)
	s.Add(func() error { return gone })
	s.Join(why, no)
	s.Add(func() error { return gone })
	require.EqualError(t, s.Stuck(), "every machine is down for good and the plugin is gone")
	require.ErrorIs(t, s.Stuck(), gone)
}
