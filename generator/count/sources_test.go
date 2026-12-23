package count

import (
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
)

const why = "every machine is down for good"

func TestARunIsLostWhenNoSourceCanGoOn(t *testing.T) {
	tracker := NewTracker(3)
	p, _, _ := tracker.Acquire()
	p.Commit()
	var first, second atomic.Bool
	first.Store(true)
	second.Store(true)
	var s Sources
	require.NoError(t, s.Lost(tracker), "nothing has joined")
	s.Join(why, first.Load)
	s.Join(why, second.Load)
	require.NoError(t, s.Lost(tracker))
	first.Store(false)
	require.NoError(t, s.Lost(tracker), "the other one can still deliver the count")
	second.Store(false)
	require.EqualError(t, s.Lost(tracker), "1 of 3 records delivered, every machine is down for good")
	second.Store(true)
	require.NoError(t, s.Lost(tracker), "one came back")
}

func TestARunWithARecordOnItsWayIsNotLostYet(t *testing.T) {
	tracker := NewTracker(1)
	p, _, _ := tracker.Acquire()
	var s Sources
	s.Join(why, func() bool { return false })
	require.NoError(t, s.Lost(tracker))
	p.Commit()
	require.NoError(t, s.Lost(tracker), "that record completed the count")
}

func TestALostRunNamesEachReasonOnce(t *testing.T) {
	var s Sources
	no := func() bool { return false }
	s.Join(why, no)
	s.Join("every file has ended", no)
	s.Join(why, no)
	require.EqualError(t, s.Lost(NewTracker(2)), "0 of 2 records delivered, every machine is down for good and every file has ended")
}
