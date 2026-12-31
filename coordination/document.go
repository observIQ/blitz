package coordination

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/nats-io/nats.go"
	"go.opentelemetry.io/otel/trace"
	"go.uber.org/zap"
)

const (
	// maxDocumentSize bounds what a reader holds in memory for one document.
	maxDocumentSize = 1 << 30
	// maxChunkSize keeps one answer from holding up a connection for long.
	maxChunkSize = 512 << 10
	// fetchAttempts is how often Fetch reads a document from the start at most, since
	// the document can change while it reads, and how often in a row it looks for
	// another holder to go on with.
	fetchAttempts = 3
	// offerGroup is the NATS queue group that picks one holder per request.
	offerGroup = "offer"
)

// offer is a document this instance serves to the others.
type offer struct {
	subs    []*nats.Subscription
	payload Payload
	digest  [sha256.Size]byte
	span    trace.SpanContext
}

// Offer makes a document available to every instance under name until the Node
// stops, replacing this instance's earlier one. Unlike a state it may be larger
// than one NATS message (up to 1 GiB), and it is sent only to an instance that
// calls Fetch.
//
// Several instances may offer the same document, so that it outlives any one
// of them. They must offer the same bytes. The span in ctx, if any, travels
// with the document. Offer has none of its own.
func (n *Node) Offer(ctx context.Context, name string, p Payload) error {
	if err := validateName("document name", name); err != nil {
		return err
	}
	if err := validateName("payload type", p.Type); err != nil {
		return err
	}
	if len(p.Data) > maxDocumentSize {
		return fmt.Errorf("document %s: %w: %d bytes, the limit is %d", name, ErrPayloadTooLarge, len(p.Data), maxDocumentSize)
	}
	p = p.clone()
	o := &offer{payload: p, digest: sha256.Sum256(p.Data), span: trace.SpanContextFromContext(ctx)}

	n.publishing.Lock()
	defer n.publishing.Unlock()
	nc, err := n.conn()
	if err != nil {
		return err
	}
	n.mu.Lock()
	if earlier := n.offers[name]; earlier != nil {
		o.subs = earlier.subs
	} else if o.subs, err = n.subscribeOffer(nc, name); err != nil {
		// Safety net: it fails only when Stop closes the connection meanwhile.
		n.mu.Unlock()
		return fmt.Errorf("offer document %s: %w", name, err)
	}
	n.offers[name] = o
	n.mu.Unlock()

	// Wait until the server knows, so that a Fetch started after this returns
	// finds the document. While disconnected, the reconnect takes care of it.
	flushCtx, cancel := context.WithTimeout(ctx, flushTimeout)
	defer cancel()
	if err := nc.FlushWithContext(flushCtx); err != nil && nc.IsConnected() {
		// Safety net: a server that stopped answering, or ctx ending.
		return fmt.Errorf("offer document %s: %w", name, err)
	}
	return nil
}

// subscribeOffer takes the requests for a document: those to any holder of it, and those
// to this one.
func (n *Node) subscribeOffer(nc *nats.Conn, name string) ([]*nats.Subscription, error) {
	// First, so that a reader that got a part from here finds it for the next one.
	own, err := nc.Subscribe(n.holderSubject(n.cfg.Instance, name), n.serve)
	if err != nil {
		return nil, err
	}
	shared, err := nc.QueueSubscribe(n.offerSubject(name), offerGroup, n.serve)
	if err != nil {
		return nil, err
	}
	return []*nats.Subscription{shared, own}, nil
}

// serve answers one request for a chunk. NATS calls it on a goroutine per
// subscription, so a large document does not hold up the run loop.
func (n *Node) serve(m *nats.Msg) {
	e, err := n.read(m)
	if err != nil || e.kind != kindFetch {
		return
	}
	n.metrics.BlitzCoordinationMessagesCounter.Add(n.ctx, 1, "received", string(e.kind))
	// Not n.conn: Stop still has the requests answered that NATS sent here.
	n.mu.RLock()
	nc, o := n.nc, n.offers[e.name]
	n.mu.RUnlock()
	if o == nil {
		return
	}
	size := uint64(len(o.payload.Data))
	var sendErr error
	// One span for a document, not for each part of it.
	if e.offset == 0 && e.span.IsValid() {
		_, span := n.StartSpan(trace.ContextWithRemoteSpanContext(context.Background(), e.span), "blitz.coordination.serve",
			trace.WithSpanKind(trace.SpanKindServer), trace.WithAttributes(
				attrDocumentName.String(e.name), attrDocumentSize.Int(len(o.payload.Data)), attrPeer.String(e.instance)))
		defer func() { EndSpan(span, sendErr) }()
	}
	// Past the end the reader gets an empty chunk, whose digest tells it that
	// the document was replaced by a shorter one.
	start := min(e.offset, size)
	// Half of the server's limit leaves room for the rest of the message.
	limit := uint64(min(max(nc.MaxPayload()/2, 1), maxChunkSize)) // #nosec G115 -- positive
	c := n.envelope(kindChunk)
	c.name, c.offset, c.size, c.digest, c.span = e.name, start, size, o.digest[:], o.span
	c.payload = o.payload
	c.payload.Data = o.payload.Data[start:min(start+limit, size)]
	if sendErr = n.send(nc, c, m.Reply); sendErr != nil {
		// Safety net: the connection was lost after the request came in. The
		// reader times out and asks again.
		n.warn.Warn("could not send a part of a document", zap.String("name", e.name), zap.Error(sendErr))
	}
}

// withdrawOffers has NATS send no more requests here, and waits until those it
// already sent are answered. Otherwise a reader would wait for its timeout.
func (n *Node) withdrawOffers(ctx context.Context) {
	n.mu.RLock()
	offers := slices.Collect(maps.Values(n.offers))
	n.mu.RUnlock()
	var withdrawn []<-chan nats.SubStatus
	for _, o := range offers {
		for _, sub := range o.subs {
			closed := sub.StatusChanged(nats.SubscriptionClosed)
			if sub.Drain() == nil {
				withdrawn = append(withdrawn, closed)
			}
		}
	}
	for _, closed := range withdrawn {
		select {
		case <-closed:
		case <-ctx.Done():
			return
		}
	}
}

// Fetch reads the document that this or another instance offers under name. The
// result matches the digest its holder computed. It returns ErrNotOffered when
// no instance offers the document at this moment. Any other error leaves that
// open, except that ErrNotRunning and ErrDuplicateInstance are final.
//
// Fetch has no span of its own, since a caller may have to repeat it many times.
// The span in ctx, if any, becomes the parent of the holder's.
func (n *Node) Fetch(ctx context.Context, name string) (State, error) {
	if err := validateName("document name", name); err != nil {
		return State{}, err
	}
	nc, err := n.conn()
	if err != nil {
		return State{}, err
	}
	// NATS does not deliver this instance's requests to itself.
	n.mu.RLock()
	own := n.offers[name]
	n.mu.RUnlock()
	if own != nil {
		return State{Name: name, Payload: own.payload.clone(), SpanContext: own.span}, nil
	}
	// Stop ends a fetch in progress.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(n.ctx, cancel)()

	for range fetchAttempts {
		doc, changed, err := n.fetchOnce(ctx, nc, name)
		if err != nil {
			return State{}, fmt.Errorf("fetch document %s: %w", name, err)
		}
		if !changed {
			return doc, nil
		}
	}
	return State{}, fmt.Errorf("fetch document %s: it changed during each of %d attempts", name, fetchAttempts)
}

// fetchOnce reads a document from start to end. It reports changed when two
// chunks belong to different documents.
//
// It stays with the holder that sent the first chunk. Another one may be silent, which
// would cost a timeout for every chunk it is asked for, or may offer another document. It
// goes on with any holder when that one stops answering.
func (n *Node) fetchOnce(ctx context.Context, nc *nats.Conn, name string) (doc State, changed bool, err error) {
	var first envelope
	var data []byte
	holder, failures := "", 0
	for {
		subject := n.offerSubject(name)
		if holder != "" {
			subject = n.holderSubject(holder, name)
		}
		c, err := n.fetchChunk(ctx, nc, subject, name, uint64(len(data)))
		if err != nil {
			// Without a holder, NATS may have picked a silent one.
			another := holder != "" || errors.Is(err, context.DeadlineExceeded)
			if len(data) == 0 || ctx.Err() != nil || !another || failures == fetchAttempts {
				return State{}, false, err
			}
			holder = ""
			failures++
			continue
		}
		have := uint64(len(data))
		if have == 0 {
			first = c
		} else if !bytes.Equal(c.digest, first.digest) || c.size != first.size {
			return State{}, true, nil
		}
		if c.size > maxDocumentSize {
			return State{}, false, fmt.Errorf("%d bytes is too large, the limit is %d", c.size, maxDocumentSize)
		}
		got := uint64(len(c.payload.Data))
		if c.offset != have || got > c.size-have || (got == 0 && have < c.size) {
			return State{}, false, fmt.Errorf("unexpected answer from instance %q", c.instance)
		}
		data = append(data, c.payload.Data...)
		holder, failures = c.instance, 0
		if have+got < c.size {
			continue
		}
		if digest := sha256.Sum256(data); !bytes.Equal(digest[:], first.digest) {
			return State{}, false, errors.New("the content does not match its digest")
		}
		first.payload.Data = data
		return State{Name: name, Payload: first.payload, SpanContext: first.span}, false, nil
	}
}

func (n *Node) fetchChunk(ctx context.Context, nc *nats.Conn, subject, name string, offset uint64) (envelope, error) {
	ctx, cancel := context.WithTimeout(ctx, n.fetchTimeout)
	defer cancel()
	e := n.envelope(kindFetch)
	e.name, e.offset, e.span = name, offset, trace.SpanContextFromContext(ctx)
	request, err := e.encode(subject)
	if err != nil {
		// Safety net: every name was validated, so encoding cannot fail.
		return envelope{}, err
	}
	answer, err := nc.RequestMsgWithContext(ctx, request)
	switch {
	case errors.Is(err, nats.ErrNoResponders):
		return envelope{}, ErrNotOffered
	case errors.Is(err, nats.ErrReconnectBufExceeded):
		return envelope{}, ErrNotConnected
	case err != nil:
		return envelope{}, err
	}
	n.metrics.BlitzCoordinationMessagesCounter.Add(ctx, 1, "sent", string(e.kind))
	c, err := n.read(answer)
	if err != nil {
		return envelope{}, err
	}
	if c.kind != kindChunk || c.name != name {
		return envelope{}, fmt.Errorf("unexpected answer from instance %q", c.instance)
	}
	n.metrics.BlitzCoordinationMessagesCounter.Add(ctx, 1, "received", string(c.kind))
	return c, nil
}
