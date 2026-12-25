package promscrape

import (
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/observiq/blitz/internal/capacity"
	"github.com/observiq/blitz/output"
)

// assumedTimeout is the scrape_timeout that Prometheus and the collector have unless told
// otherwise. It counts if a scraper does not send its own.
const assumedTimeout = 10 * time.Second

// timeoutHeader is how Prometheus tells its timeout.
const timeoutHeader = "X-Prometheus-Scrape-Timeout-Seconds"

var _ capacity.Raiser = (*Output)(nil)

// Measure implements capacity.Output.
func (o *Output) Measure(m *capacity.Meter) { o.probe.Measure(m) }

// RaiseLoad implements capacity.Raiser. The load is how many points are in a response. If
// the generator makes fewer, they repeat, with a label that tells the copies apart.
func (o *Output) RaiseLoad(points int) error {
	if o.stopped.Load() {
		return errStopped
	}
	o.col.load.Store(int64(points))
	return nil
}

// CapacityTraits implements capacity.Output.
func (o *Output) CapacityTraits() capacity.Traits {
	return capacity.Traits{
		Title: "Prometheus scrape", Load: capacity.ByScrape, Proof: capacity.ProofWritten, Records: "series",
		Meaning: "series in one response that the scraper read to its end within its timeout. Blitz cannot see whether it stored them",
	}
}

// measureScrape answers one scrape, and tells the meter how long the scraper took to read
// it.
func (o *Output) measureScrape(m *capacity.Meter, w http.ResponseWriter, r *http.Request) {
	start := o.clock.Now()
	refuse := func(why string) { http.Error(w, why, http.StatusServiceUnavailable) }
	select {
	case o.turn <- struct{}{}:
		defer func() { <-o.turn }()
	default:
		refuse("blitz capacity measures one scraper at a time")
		return
	}
	if reason, _ := m.Stopped(); reason != "" {
		refuse(capacity.ErrEnded.Error())
		return
	}
	timeout, assumed := assumedTimeout, true
	if s, err := strconv.ParseFloat(r.Header.Get(timeoutHeader), 64); err == nil && s > 0 && s < time.Hour.Seconds() {
		timeout, assumed = time.Duration(s*float64(time.Second)), false
	}

	load := int(o.col.load.Load())
	body := &response{header: http.Header{}}
	o.exposed = 0
	o.raw.ServeHTTP(body, r)
	size := capacity.Volume{Events: o.exposed, Bytes: int64(body.Len()), WireBytes: int64(body.Len())}
	if strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
		body.compress()
		size.WireBytes = int64(body.Len())
	}
	making := o.clock.Since(start)
	if size.Events == 0 {
		// The generator has made nothing yet, so this is no measurement.
		w.WriteHeader(http.StatusOK)
		return
	}
	if !m.Begin(size) {
		refuse(capacity.ErrEnded.Error())
		return
	}
	if err := body.send(w, time.Now().Add(timeout-making)); err != nil {
		m.Fail(true, fmt.Sprintf("a scrape of %d series was not read within its timeout of %s: %v", size.Events, timeout, err))
		return
	}
	m.Accept(size)(nil)
	took := o.clock.Since(start)
	m.Fetched(capacity.Fetch{Load: load, Size: size, Took: took, Making: making, Timeout: timeout, Assumed: assumed})
	if o.metrics != nil {
		o.metrics.recordScrape(r.Context(), size.WireBytes, output.DurationMillis(took))
	}
}

// response keeps what a handler writes.
type response struct {
	bytes.Buffer
	header http.Header
	status int
}

func (r *response) Header() http.Header    { return r.header }
func (r *response) WriteHeader(status int) { r.status = status }

func (r *response) compress() {
	var small bytes.Buffer
	z := gzip.NewWriter(&small)
	_, _ = z.Write(r.Bytes()) // A bytes.Buffer does not fail.
	_ = z.Close()
	r.Buffer = small
	r.header.Set("Content-Encoding", "gzip")
}

// send writes the response, and waits until the client has read all of it. It closes the
// connection for that: a client that has everything closes it too, and one that gives up
// resets it.
func (r *response) send(w http.ResponseWriter, deadline time.Time) error {
	conn, _, err := http.NewResponseController(w).Hijack()
	if err != nil {
		return err // Safety net: HTTP/1 can do it, and the server has no other.
	}
	defer func() { _ = conn.Close() }()
	if err := conn.SetDeadline(deadline); err != nil {
		return err // Safety net: the connection is open.
	}
	status := r.status
	if status == 0 {
		status = http.StatusOK
	}
	answer := http.Response{
		StatusCode: status, ProtoMajor: 1, ProtoMinor: 1, Header: r.header,
		Body: io.NopCloser(&r.Buffer), ContentLength: int64(r.Len()), Close: true,
	}
	if err := answer.Write(conn); err != nil {
		return err
	}
	if half, ok := conn.(interface{ CloseWrite() error }); ok {
		if err := half.CloseWrite(); err != nil {
			return err
		}
	}
	// It has nothing more to say, so this only ends with the connection.
	if n, err := io.Copy(io.Discard, conn); err != nil {
		return err
	} else if n > 0 {
		return errors.New("the scraper sent another request instead of reading the response")
	}
	return nil
}
