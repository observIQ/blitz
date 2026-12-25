package push

import (
	"context"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/observiq/blitz/internal/counttest"
)

// selectorFunc is a selector made of a function.
type selectorFunc func(*Message, []*Conn) []*Conn

func (f selectorFunc) Select(m *Message, active []*Conn) []*Conn { return f(m, active) }

func TestBroadcastSelectsEveryConnection(t *testing.T) {
	r := NewRegistry(Hooks{})
	a, b := active(t, r, "a"), active(t, r, "b")
	require.Equal(t, []*Conn{a, b}, Broadcast{}.Select(&Message{}, r.Active()))
	require.Empty(t, Broadcast{}.Select(&Message{}, nil))
}

// TestBroadcastIsTheDefault runs both ways of asking for it through the hub.
func TestBroadcastIsTheDefault(t *testing.T) {
	for name, opts := range map[string]HubOptions{"not set": {}, "set": {Selector: Broadcast{}}} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := NewHub(opts)
				a, b := connect(t, h, "a"), connect(t, h, "b")
				require.NoError(t, h.ConsumeLogs(t.Context(), logs("1", "2")))
				synctest.Wait()
				require.Equal(t, []string{"1", "2"}, a.records())
				require.Equal(t, []string{"1", "2"}, b.records())
				stop(t, h)
			})
		})
	}
}

// TestTheSelectorDecidesForEachRecord matches on the record, as topics will.
func TestTheSelectorDecidesForEachRecord(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := NewHub(HubOptions{Selector: selectorFunc(func(m *Message, active []*Conn) []*Conn {
			var chosen []*Conn
			for _, c := range active {
				if strings.HasPrefix(m.Log.Message, c.ID()) {
					chosen = append(chosen, c)
				}
			}
			return chosen
		})})
		a, b := connect(t, h, "a"), connect(t, h, "b")
		blocked := connect(t, h, "c").block()
		require.NoError(t, h.ConsumeLogs(t.Context(), logs("a1", "b1", "x1", "a2")))
		synctest.Wait()
		require.Equal(t, []string{"a1", "a2"}, a.records())
		require.Equal(t, []string{"b1"}, b.records())
		blocked()
		stop(t, h)
	})
}

// TestTheSelectorSeesTheWholeSet has it pick one of many in turn, as a consumer group
// will.
func TestTheSelectorSeesTheWholeSet(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var next atomic.Int64
		h := NewHub(HubOptions{Selector: selectorFunc(func(_ *Message, active []*Conn) []*Conn {
			at := int(next.Add(1)-1) % len(active)
			return active[at : at+1]
		})})
		a, b, c := connect(t, h, "a"), connect(t, h, "b"), connect(t, h, "c")
		require.NoError(t, h.ConsumeLogs(t.Context(), logs("1", "2", "3", "4")))
		synctest.Wait()
		require.Equal(t, []string{"1", "4"}, a.records())
		require.Equal(t, []string{"2"}, b.records())
		require.Equal(t, []string{"3"}, c.records())
		stop(t, h)
	})
}

// TestNobodyIsSelected is the same as having no connection: a counted record waits
// until the set has changed and somebody is.
func TestNobodyIsSelected(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := NewHub(HubOptions{Selector: selectorFunc(func(_ *Message, active []*Conn) []*Conn {
			at := slices.IndexFunc(active, func(c *Conn) bool { return c.ID() == "wanted" })
			if at < 0 {
				return nil
			}
			return active[at : at+1]
		})})
		other := connect(t, h, "other")
		require.NoError(t, h.ConsumeLogs(t.Context(), logs("uncounted")))

		held, p := counttest.Held(t)
		ctx, cancel := context.WithTimeout(held, 5*time.Second)
		defer cancel()
		result := inBackground(func() error { return h.ConsumeLogs(ctx, logs("counted")) })
		requireWaiting(t, result)
		wanted := connect(t, h, "wanted")
		require.NoError(t, <-result)
		requireCounted(t, p, true)
		require.Equal(t, []string{"counted"}, wanted.records())
		require.Empty(t, other.records())
		stop(t, h)
	})
}

// TestASelectedConnectionThatIsOver pins that the hub does not trust a selector that
// keeps an index of its own.
func TestASelectedConnectionThatIsOver(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var gone *Conn
		h := NewHub(HubOptions{Selector: selectorFunc(func(*Message, []*Conn) []*Conn { return []*Conn{gone} })})
		connect(t, h, "still there")
		cl := connect(t, h, "a")
		gone = cl.conn
		cl.leave()
		synctest.Wait()
		ctx, p := counttest.Held(t)
		require.ErrorIs(t, h.ConsumeLogs(ctx, logs("1")), ErrConnClosed)
		requireCounted(t, p, false)
		stop(t, h)
	})
}
