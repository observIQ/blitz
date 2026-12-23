package coordination

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"math/rand/v2"
	"sync/atomic"
	"testing"

	coordinationv1 "github.com/observiq/blitz/proto/blitz/coordination/v1"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/protobuf/proto"
)

func randomBytes(size int) []byte {
	b := make([]byte, size)
	_, _ = rand.NewChaCha8([32]byte{1}).Read(b)
	return b
}

// TestFetchLargeDocument moves documents through a server with the default
// 1 MB limit.
func TestFetchLargeDocument(t *testing.T) {
	srv := startServer(t, nil)
	a := startNode(t, testConfig(srv.ClientURL(), "a"), Options{})
	b := startNode(t, testConfig(srv.ClientURL(), "b"), Options{})
	require.Equal(t, int64(1<<20), a.nc.MaxPayload())

	_, err := b.Fetch(context.Background(), "doc")
	require.ErrorIs(t, err, ErrNotOffered)

	sc := spanContext(t)
	ctx := trace.ContextWithSpanContext(context.Background(), sc)
	for _, size := range []int{0, 1, 1<<19 - 1, 1 << 19, 1<<19 + 1, 5<<20 + 3} {
		want := Payload{Type: "x.Doc", Version: 3, Data: randomBytes(size)}
		require.NoError(t, a.Offer(ctx, "doc", want))
		got, err := b.Fetch(context.Background(), "doc")
		require.NoError(t, err, "%d bytes", size)
		require.Equal(t, "doc", got.Name)
		require.Equal(t, "x.Doc", got.Payload.Type)
		require.Equal(t, uint32(3), got.Payload.Version)
		require.True(t, bytes.Equal(want.Data, got.Payload.Data), "%d bytes", size)
		require.True(t, got.SpanContext.Equal(sc.WithRemote(true)))
	}

	own, err := a.Fetch(context.Background(), "doc")
	require.NoError(t, err, "an instance can read its own offer")
	require.Len(t, own.Payload.Data, 5<<20+3)
}

func TestAnyHolderAnswersAFetch(t *testing.T) {
	srv := startServer(t, nil)
	a := startNode(t, testConfig(srv.ClientURL(), "a"), Options{})
	b := startNode(t, testConfig(srv.ClientURL(), "b"), Options{})
	c := startNode(t, testConfig(srv.ClientURL(), "c"), Options{})
	doc := Payload{Type: "t", Data: randomBytes(3 << 20)}
	require.NoError(t, a.Offer(context.Background(), "doc", doc))
	require.NoError(t, b.Offer(context.Background(), "doc", doc))
	got, err := c.Fetch(context.Background(), "doc")
	require.NoError(t, err)
	require.True(t, bytes.Equal(doc.Data, got.Payload.Data))

	stopNode(t, a)
	got, err = c.Fetch(context.Background(), "doc")
	require.NoError(t, err, "b still offers it")
	require.True(t, bytes.Equal(doc.Data, got.Payload.Data))
	stopNode(t, b)
	_, err = c.Fetch(context.Background(), "doc")
	require.ErrorIs(t, err, ErrNotOffered)
}

func TestOfferIsCopied(t *testing.T) {
	srv := startServer(t, nil)
	a := startNode(t, testConfig(srv.ClientURL(), "a"), Options{})
	data := []byte("abc")
	require.NoError(t, a.Offer(context.Background(), "doc", Payload{Type: "t", Data: data}))
	data[0] = 'X'
	got, err := a.Fetch(context.Background(), "doc")
	require.NoError(t, err)
	require.Len(t, got.Payload.Data, 3)
	got.Payload.Data[1] = 'X'
	got, err = a.Fetch(context.Background(), "doc")
	require.NoError(t, err)
	require.Equal(t, "abc", string(got.Payload.Data))
}

// TestFetchRejectsBadAnswers plays a holder that misbehaves in one way per
// case. A wrong document must never be returned.
func TestFetchRejectsBadAnswers(t *testing.T) {
	whole := []byte("0123456789")
	digest := sha256.Sum256(whole)
	chunk := func(offset uint64, data string) *coordinationv1.Chunk {
		return &coordinationv1.Chunk{Name: "doc", Offset: offset, Size: 10, Sha256: digest[:], Payload: wireText(data)}
	}
	for name, tc := range map[string]struct {
		answer func(call int, offset uint64) *coordinationv1.Chunk
		want   string
	}{
		"corrupted": {func(_ int, o uint64) *coordinationv1.Chunk { return chunk(o, "012345678X"[o:]) }, "digest"},
		"changing": {func(call int, o uint64) *coordinationv1.Chunk {
			c := chunk(o, string(whole[o:o+1]))
			c.Sha256 = bytes.Repeat([]byte{byte(call)}, 32)
			return c
		}, "changed"},
		"wrong offset": {func(int, uint64) *coordinationv1.Chunk { return chunk(3, "3") }, "unexpected answer"},
		"wrong name": {func(_ int, o uint64) *coordinationv1.Chunk {
			c := chunk(o, "0123456789")
			c.Name = "other"
			return c
		}, "unexpected answer"},
		"too much": {func(_ int, o uint64) *coordinationv1.Chunk { return chunk(o, "0123456789X") }, "unexpected answer"},
		"too large": {func(_ int, o uint64) *coordinationv1.Chunk {
			c := chunk(o, "0")
			c.Size = 1 << 62
			return c
		}, "too large"},
		"no progress": {func(_ int, o uint64) *coordinationv1.Chunk { return chunk(o, "") }, "unexpected answer"},
	} {
		t.Run(name, func(t *testing.T) {
			srv := startServer(t, nil)
			a := startNode(t, testConfig(srv.ClientURL(), "a"), Options{})
			peer := newRawPeer(t, srv.ClientURL(), "b", 1)
			call := 0
			peer.serve("blitz.sim.offer.doc", func(e *coordinationv1.Envelope) []byte {
				call++
				return peer.encode(&coordinationv1.Envelope{Body: &coordinationv1.Envelope_Chunk{
					Chunk: tc.answer(call, e.GetFetchRequest().Offset)}})
			})
			_, err := a.Fetch(context.Background(), "doc")
			require.ErrorContains(t, err, tc.want)
		})
	}

	t.Run("not a chunk, or not readable", func(t *testing.T) {
		srv := startServer(t, nil)
		a := startNode(t, testConfig(srv.ClientURL(), "a"), Options{})
		peer := newRawPeer(t, srv.ClientURL(), "b", 1)
		var answer atomic.Pointer[[]byte]
		answer.Store(&[]byte{})
		peer.serve("blitz.sim.offer.doc", func(*coordinationv1.Envelope) []byte { return *answer.Load() })
		_, err := a.Fetch(context.Background(), "doc")
		require.ErrorContains(t, err, "protocol version")
		b, err := proto.Marshal(&coordinationv1.Envelope{ProtocolVersion: 2, Instance: "b"})
		require.NoError(t, err)
		answer.Store(&b)
		_, err = a.Fetch(context.Background(), "doc")
		require.ErrorContains(t, err, "protocol version 2, want 1")
		b, err = proto.Marshal(&coordinationv1.Envelope{ProtocolVersion: 1, Instance: "b", Incarnation: 1,
			Body: &coordinationv1.Envelope_Leave{Leave: &coordinationv1.Leave{}}})
		require.NoError(t, err)
		answer.Store(&b)
		_, err = a.Fetch(context.Background(), "doc")
		require.ErrorContains(t, err, "unexpected answer")
	})
}

func TestFetchSurvivesAReplacedOffer(t *testing.T) {
	srv := startServer(t, nil)
	a := startNode(t, testConfig(srv.ClientURL(), "a"), Options{})
	peer := newRawPeer(t, srv.ClientURL(), "b", 1)
	docs := []string{"old-content", "new"}
	call := 0
	peer.serve("blitz.sim.offer.doc", func(e *coordinationv1.Envelope) []byte {
		doc := docs[min(call, 1)]
		call++
		digest := sha256.Sum256([]byte(doc))
		offset := min(int(e.GetFetchRequest().Offset), len(doc)) // #nosec G115 -- small test values
		return peer.encode(&coordinationv1.Envelope{Body: &coordinationv1.Envelope_Chunk{Chunk: &coordinationv1.Chunk{
			Name: "doc", Offset: uint64(offset), Size: uint64(len(doc)), Sha256: digest[:], Payload: wireText(doc[offset:min(offset+4, len(doc))])}}}) // #nosec G115 -- not negative
	})
	got, err := a.Fetch(context.Background(), "doc")
	require.NoError(t, err)
	require.Equal(t, "new", string(got.Payload.Data))
}

func TestFetchFromASilentHolder(t *testing.T) {
	srv := startServer(t, nil)
	a := startNode(t, testConfig(srv.ClientURL(), "a"), Options{})
	peer := newRawPeer(t, srv.ClientURL(), "b", 1)
	_, err := peer.nc.SubscribeSync("blitz.sim.offer.doc")
	require.NoError(t, err)
	require.NoError(t, peer.nc.Flush())
	a.fetchTimeout = quiet
	_, err = a.Fetch(context.Background(), "doc")
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.False(t, errors.Is(err, ErrNotOffered), "a holder may exist")
}

// TestFetchBesideASilentHolder has a holder that never answers, such as one whose process
// is frozen. Once another has answered, the reader stays with that one.
func TestFetchBesideASilentHolder(t *testing.T) {
	srv := startServer(t, nil)
	a := startNode(t, testConfig(srv.ClientURL(), "a"), Options{})
	doc := Payload{Type: "t", Data: randomBytes(10 << 20)}
	require.NoError(t, a.Offer(context.Background(), "doc", doc))
	peer := newRawPeer(t, srv.ClientURL(), "b", 1)
	_, err := peer.nc.QueueSubscribeSync("blitz.sim.offer.doc", "offer")
	require.NoError(t, err)
	require.NoError(t, peer.nc.Flush())

	c := startNode(t, testConfig(srv.ClientURL(), "c"), Options{})
	c.fetchTimeout = quiet
	require.Eventually(t, func() bool {
		got, err := c.Fetch(context.Background(), "doc")
		return err == nil && bytes.Equal(doc.Data, got.Payload.Data)
	}, waitFor, tick, "only the first request can go to the silent one")
}

// TestAnotherHolderTakesOver has a holder that sends the first part and then stops
// answering. What it sent is not asked for again.
func TestAnotherHolderTakesOver(t *testing.T) {
	srv := startServer(t, nil)
	a := startNode(t, testConfig(srv.ClientURL(), "a"), Options{})
	c := startNode(t, testConfig(srv.ClientURL(), "c"), Options{})
	c.fetchTimeout = quiet
	doc := Payload{Type: "t", Version: 1, Data: randomBytes(1 << 20)}
	digest := sha256.Sum256(doc.Data)
	peer := newRawPeer(t, srv.ClientURL(), "b", 1)
	_, err := peer.nc.SubscribeSync("blitz.sim.holder.b.doc")
	require.NoError(t, err)
	group, err := peer.nc.QueueSubscribeSync("blitz.sim.offer.doc", "offer")
	require.NoError(t, err)
	require.NoError(t, peer.nc.Flush())

	type result struct {
		doc State
		err error
	}
	done := make(chan result, 1)
	go func() {
		doc, err := c.Fetch(context.Background(), "doc")
		done <- result{doc, err}
	}()
	first, err := group.NextMsg(waitFor)
	require.NoError(t, err)
	require.NoError(t, group.Unsubscribe())
	require.NoError(t, a.Offer(context.Background(), "doc", doc))
	asked, err := peer.nc.SubscribeSync("blitz.sim.offer.doc")
	require.NoError(t, err)
	require.NoError(t, first.Respond(peer.encode(&coordinationv1.Envelope{Body: &coordinationv1.Envelope_Chunk{Chunk: &coordinationv1.Chunk{
		Name: "doc", Size: 1 << 20, Sha256: digest[:],
		Payload: &coordinationv1.Payload{Type: "t", Version: 1, Data: doc.Data[:1000]},
	}}})))
	got := <-done
	require.NoError(t, got.err)
	require.True(t, bytes.Equal(doc.Data, got.doc.Payload.Data))
	again, err := asked.NextMsg(waitFor)
	require.NoError(t, err)
	require.Equal(t, uint64(1000), wire(t, again).GetFetchRequest().Offset)
}

// TestFetchWithTwoDocumentsUnderOneName is what a split NATS cluster can leave behind.
// A reader gets one of the two, not a mixture and not an error.
func TestFetchWithTwoDocumentsUnderOneName(t *testing.T) {
	srv := startServer(t, nil)
	a := startNode(t, testConfig(srv.ClientURL(), "a"), Options{})
	b := startNode(t, testConfig(srv.ClientURL(), "b"), Options{})
	c := startNode(t, testConfig(srv.ClientURL(), "c"), Options{})
	one := randomBytes(3 << 20)
	two := append([]byte("x"), one...)
	require.NoError(t, a.Offer(context.Background(), "doc", Payload{Type: "t", Data: one}))
	require.NoError(t, b.Offer(context.Background(), "doc", Payload{Type: "t", Data: two}))
	for range 20 {
		got, err := c.Fetch(context.Background(), "doc")
		require.NoError(t, err)
		require.True(t, bytes.Equal(got.Payload.Data, one) || bytes.Equal(got.Payload.Data, two))
	}
}

func TestUnusableFetchRequestsAreIgnored(t *testing.T) {
	srv := startServer(t, nil)
	a := startNode(t, testConfig(srv.ClientURL(), "a"), Options{})
	require.NoError(t, a.Offer(context.Background(), "doc", text("abc")))
	peer := newRawPeer(t, srv.ClientURL(), "b", 1)
	replies, err := peer.nc.SubscribeSync("replies")
	require.NoError(t, err)
	ask := func(name string, offset uint64) {
		b, err := proto.Marshal(&coordinationv1.Envelope{ProtocolVersion: 1, Instance: "b", Incarnation: 1,
			Body: &coordinationv1.Envelope_FetchRequest{FetchRequest: &coordinationv1.FetchRequest{Name: name, Offset: offset}}})
		require.NoError(t, err)
		require.NoError(t, peer.nc.PublishRequest("blitz.sim.offer.doc", "replies", b))
	}
	peer.sendRaw("blitz.sim.offer.doc", []byte("\xff"))
	ask("other", 0)
	ask("doc", 2)
	// Past the end, a reader still gets the digest, which tells it that the
	// document was replaced by a shorter one.
	ask("doc", 1<<63)
	for _, want := range []string{"c", ""} {
		m, err := replies.NextMsg(waitFor)
		require.NoError(t, err)
		require.Equal(t, want, string(wire(t, m).GetChunk().Payload.Data))
		require.Equal(t, uint64(3), wire(t, m).GetChunk().Offset+uint64(len(want)))
	}
}

func TestOfferAndFetchErrors(t *testing.T) {
	srv := startServer(t, nil)
	n, err := New(testConfig(srv.ClientURL(), "a"), Options{})
	require.NoError(t, err)
	ctx := context.Background()
	require.ErrorIs(t, n.Offer(ctx, "doc", text("")), ErrNotRunning)
	_, err = n.Fetch(ctx, "doc")
	require.ErrorIs(t, err, ErrNotRunning)
	require.NoError(t, n.Start(ctx))
	t.Cleanup(func() { stopNode(t, n) })
	require.Error(t, n.Offer(ctx, "a b", text("")))
	require.Error(t, n.Offer(ctx, "doc", Payload{}))
	err = n.Offer(ctx, "doc", Payload{Type: "t", Data: make([]byte, maxDocumentSize+1)})
	require.ErrorIs(t, err, ErrPayloadTooLarge)
	require.ErrorContains(t, err, "1073741825 bytes, the limit is 1073741824")
	_, err = n.Fetch(ctx, "a b")
	require.Error(t, err)
}

// TestSupersededInstanceStopsAnswering keeps fetches from being routed to an
// instance that no longer replies.
func TestSupersededInstanceStopsAnswering(t *testing.T) {
	srv := startServer(t, nil)
	a := startNode(t, testConfig(srv.ClientURL(), "a"), Options{})
	require.NoError(t, a.Offer(context.Background(), "doc", text("x")))
	b := startNode(t, testConfig(srv.ClientURL(), "b"), Options{})
	newRawPeer(t, srv.ClientURL(), "a", 1).send("blitz.sim.direct.a", &coordinationv1.Envelope{Body: &coordinationv1.Envelope_Claimed{Claimed: &coordinationv1.Claimed{}}})
	require.Eventually(t, func() bool {
		_, err := b.Fetch(context.Background(), "doc")
		return errors.Is(err, ErrNotOffered)
	}, waitFor, tick)
}

// TestDocumentsAcrossAnOutage offers a document while the server is away.
func TestDocumentsAcrossAnOutage(t *testing.T) {
	g := startGate(t)
	srv := g.open(t, nil)
	a := startNode(t, testConfig(g.url, "a"), Options{})
	b := startNode(t, testConfig(g.url, "b"), Options{})
	g.stop(srv)
	require.Eventually(t, func() bool { return !a.nc.IsConnected() && !b.nc.IsConnected() }, waitFor, tick)
	require.NoError(t, a.Offer(context.Background(), "doc", text("late")))
	_, err := b.Fetch(context.Background(), "doc")
	require.ErrorIs(t, err, ErrNotConnected)

	g.open(t, nil)
	require.Eventually(t, func() bool {
		got, err := b.Fetch(context.Background(), "doc")
		return err == nil && string(got.Payload.Data) == "late"
	}, waitFor, tick)
}

// TestHoldersLeaveWithoutLosingRequests stops one of two holders while a third
// instance keeps reading. A lost request would show as a timeout.
func TestHoldersLeaveWithoutLosingRequests(t *testing.T) {
	srv := startServer(t, nil)
	reader := startNode(t, testConfig(srv.ClientURL(), "reader"), Options{})
	stays := startNode(t, testConfig(srv.ClientURL(), "stays"), Options{})
	doc := Payload{Type: "t", Data: randomBytes(1 << 20)}
	require.NoError(t, stays.Offer(context.Background(), "doc", doc))
	for range 20 {
		leaves := startNode(t, testConfig(srv.ClientURL(), "leaves"), Options{})
		require.NoError(t, leaves.Offer(context.Background(), "doc", doc))
		stopped := make(chan struct{})
		go func() {
			defer close(stopped)
			_ = leaves.Stop(context.Background())
		}()
		for done := false; !done; {
			select {
			case <-stopped:
				done = true
			default:
			}
			_, err := reader.Fetch(context.Background(), "doc")
			require.NoError(t, err)
		}
	}
}
