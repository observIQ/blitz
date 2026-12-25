package push

import (
	"context"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/stretchr/testify/require"

	"github.com/observiq/blitz/generator/count"
	"github.com/observiq/blitz/internal/counttest"
)

// acknowledged keeps what was written until the client answers, as MQTT QoS 1 will.
type acknowledged struct {
	mu     sync.Mutex
	kept   []*Delivery
	failed []error
}

func (a *acknowledged) Written(d *Delivery, err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err != nil {
		a.failed = append(a.failed, err)
		d.Settle(err)
		return
	}
	a.kept = append(a.kept, d)
}

// answer settles the oldest delivery.
func (a *acknowledged) answer(err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.kept[0].Settle(err)
	a.kept = a.kept[1:]
}

// publishCounted publishes a log and settles the generator's part.
func publishCounted(t *testing.T, h *Hub, message string) count.Permit {
	t.Helper()
	ctx, p := counttest.Held(t)
	require.NoError(t, h.ConsumeLogs(ctx, logs(message)))
	p.Commit()
	synctest.Wait()
	return p
}

// TestFireAndForgetAwaitsNoAnswer has a client that takes everything and never says a
// word.
func TestFireAndForgetAwaitsNoAnswer(t *testing.T) {
	for name, opts := range map[string][]ConnOption{"by default": nil, "when set": {WithSemantics(FireAndForget{})}} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := NewHub(HubOptions{})
				conn, err := h.Connect("a", opts...)
				require.NoError(t, err)
				cl := serve(conn)
				for _, m := range []string{"1", "2", "3"} {
					p := publishCounted(t, h, m)
					require.True(t, closed(p.Settled()))
					require.True(t, p.Delivered())
				}
				require.Equal(t, []string{"1", "2", "3"}, cl.records())

				cl.fail(errBroken)
				p := publishCounted(t, h, "4")
				require.True(t, closed(p.Settled()))
				require.False(t, p.Delivered(), "a write that failed is no delivery")
				stop(t, h)
			})
		})
	}
}

// TestSemanticsDecideWhenARecordCounts pins what the seam is for: the next record goes
// out while the last one waits for its answer, and only the answer settles it.
func TestSemanticsDecideWhenARecordCounts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := NewHub(HubOptions{})
		answers := &acknowledged{}
		conn, err := h.Connect("careful", WithSemantics(answers))
		require.NoError(t, err)
		careful := serve(conn)
		careless := connect(t, h, "careless")

		first, second := publishCounted(t, h, "1"), publishCounted(t, h, "2")
		require.Equal(t, []string{"1", "2"}, careful.records())
		require.Equal(t, []string{"1", "2"}, careless.records(), "each connection has its own")
		require.False(t, closed(first.Settled()))

		answers.answer(nil)
		require.True(t, closed(first.Settled()))
		require.True(t, first.Delivered())
		require.False(t, closed(second.Settled()))

		answers.answer(errBroken)
		require.True(t, closed(second.Settled()))
		require.False(t, second.Delivered())
		stop(t, h)
	})
}

// TestSemanticsLearnOfFailedWrites pins that they are asked in every case, so that
// none has to be guessed from the end of the connection.
func TestSemanticsLearnOfFailedWrites(t *testing.T) {
	for name, write := range map[string]func(*Delivery) error{
		"an error": func(*Delivery) error { return errBroken },
		"a panic":  func(*Delivery) error { panic("abort") },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := NewHub(HubOptions{})
				answers := &acknowledged{}
				conn, err := h.Connect("a", WithSemantics(answers))
				require.NoError(t, err)
				go func() {
					defer func() { _ = recover() }()
					_ = conn.Serve(context.Background(), write)
				}()
				synctest.Wait()
				p := publishCounted(t, h, "1")
				require.True(t, closed(p.Settled()))
				require.False(t, p.Delivered())
				require.Len(t, answers.failed, 1)
				require.Empty(t, answers.kept)
				stop(t, h)
			})
		})
	}
}
