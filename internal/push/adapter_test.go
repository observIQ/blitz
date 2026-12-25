package push

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/observiq/blitz/embed"
)

// scripted is an adapter without a wire.
type scripted struct {
	hub     *Hub
	refuse  error // what Start returns
	fault   error // what Encode returns
	encoded atomic.Int32
}

func (*scripted) Name() string { return "scripted" }

func (a *scripted) Encode(_ context.Context, m *Message) ([]byte, error) {
	a.encoded.Add(1)
	if a.fault != nil {
		return nil, a.fault
	}
	return []byte("<" + m.Log.Message + ">"), nil
}

func (a *scripted) Start(_ context.Context, h *Hub) error {
	a.hub = h
	return a.refuse
}

func (a *scripted) Stop(ctx context.Context) error { return a.hub.Stop(ctx) }

func TestConnectionsShareTheFrame(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := &scripted{}
		h, err := Start(t.Context(), a, HubOptions{OutputType: "not this"})
		require.NoError(t, err)
		require.Same(t, a.hub, h)
		require.Equal(t, "scripted", h.name)
		require.NoError(t, h.ConsumeLogs(t.Context(), logs("nobody listens")))
		require.Zero(t, a.encoded.Load(), "encoded for nobody")

		var frames [2][][]byte
		for i, id := range []string{"a", "b"} {
			conn, err := h.Connect(id)
			require.NoError(t, err)
			go func() {
				_ = conn.Serve(context.Background(), func(d *Delivery) error {
					frames[i] = append(frames[i], d.Message.Frame)
					return nil
				})
			}()
		}
		synctest.Wait()
		require.NoError(t, h.ConsumeLogs(t.Context(), logs("1", "2")))
		require.NoError(t, a.Stop(t.Context()))
		synctest.Wait()
		require.Equal(t, [][]byte{[]byte("<1>"), []byte("<2>")}, frames[0])
		require.Equal(t, frames[0], frames[1])
		require.Same(t, &frames[0][0][0], &frames[1][0][0])
		require.EqualValues(t, 2, a.encoded.Load())
	})
}

func TestARecordWithoutAFrameHurtsNobody(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := &scripted{fault: errors.New("no such frame")}
		h, err := Start(t.Context(), a, HubOptions{})
		require.NoError(t, err)
		cl := connect(t, h, "a")
		require.ErrorIs(t, h.ConsumeLogs(t.Context(), logs("bad")), a.fault)
		a.fault = nil
		require.NoError(t, h.ConsumeLogs(t.Context(), logs("good")))
		stop(t, h)
		require.Equal(t, []string{"good"}, cl.records())
	})
}

func TestAnAdapterThatDoesNotStartLeavesNoHub(t *testing.T) {
	a := &scripted{refuse: errors.New("the port is taken")}
	h, err := Start(t.Context(), a, HubOptions{})
	require.EqualError(t, err, `start the push adapter "scripted": the port is taken`)
	require.Nil(t, h)
	require.ErrorIs(t, a.hub.ConsumeLogs(t.Context(), logs("1")), ErrHubStopped)
}

// The encoder runs on the time of the write, as one behind a plugin may take long.
func TestTheEncoderGetsTheContextOfTheWrite(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := NewHub(HubOptions{Encode: func(ctx context.Context, _ *Message) ([]byte, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		}})
		connect(t, h, "a")
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		require.ErrorIs(t, h.ConsumeLogs(ctx, slices.Repeat([]embed.LogRecord{{}}, 2)), context.DeadlineExceeded)
		stop(t, h)
	})
}
