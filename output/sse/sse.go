// Package sse is the output for Server-Sent Events: an HTTP server that pushes each log
// as an event to every client that has asked for the stream.
//
// The format is that of text/event-stream in the HTML Living Standard, section 9.2.
package sse

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"go.uber.org/zap"

	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/generator/count"
	"github.com/observiq/blitz/internal/capacity"
	"github.com/observiq/blitz/internal/netlimit"
	"github.com/observiq/blitz/internal/otlptext"
	"github.com/observiq/blitz/internal/push"
	"github.com/observiq/blitz/output"
	"github.com/observiq/blitz/telemetry"
)

// outputType is the output_type in the metrics.
const outputType = "sse"

const (
	// maxClients is how many connections there can be. More wait until one is over.
	maxClients = 1000
	// maxHeader is for the request line and the headers together. Go's server takes
	// goAllows more than its setting says.
	maxHeader = 8 << 10
	goAllows  = 4 << 10
	// headerTime is how long a client has to ask for something.
	headerTime = 5 * time.Second
	// lastWrite is how long a write can go on once its connection is closed.
	lastWrite = 200 * time.Millisecond
	// goodbyeTime is how long the server waits for its handlers when it stops. A
	// connection on which nobody has asked for anything takes it all.
	goodbyeTime = time.Second
)

var errLogsOnly = errors.New("the sse output takes only logs")

// adapter serves the event stream. It implements push.Adapter.
type adapter struct {
	listener net.Listener
	path     string
	logger   *zap.Logger
	metrics  *output.Metrics

	clients atomic.Uint64 // so many have come, for their IDs
	present atomic.Int64  // so many are here
	probe   capacity.Probe
	hub     *push.Hub
	server  *http.Server
	served  chan struct{} // closes when the server no longer accepts
}

// newAdapter binds the address, so that one that is taken is an error before anything
// runs.
func newAdapter(ctx context.Context, address, path string, tel embed.TelemetrySettings) (*adapter, error) {
	logger := tel.Logger
	if logger == nil {
		logger = zap.NewNop()
	}
	metrics, err := output.NewMetrics(tel.MeterProvider)
	if err != nil {
		return nil, fmt.Errorf("build output metrics: %w", err)
	}
	l, err := new(net.ListenConfig).Listen(ctx, "tcp", address)
	if err != nil {
		return nil, err
	}
	a := &adapter{path: path, logger: logger, metrics: metrics, served: make(chan struct{})}
	a.listener = netlimit.Listener(measuredListener{l, &a.probe}, maxClients)
	return a, nil
}

// Name implements push.Adapter.
func (*adapter) Name() string { return outputType }

// lineEnds are what ends a line of an event stream. A message cannot say which it had, so
// a client gets each as a line feed.
var lineEnds = strings.NewReplacer("\r\n", "\ndata: ", "\r", "\ndata: ", "\n", "\ndata: ")

// Encode implements push.Adapter. The event has the message of the log as its data.
func (*adapter) Encode(_ context.Context, m *push.Message) ([]byte, error) {
	if m.Log == nil {
		return nil, errLogsOnly
	}
	// The space is there also for an empty line, because a client removes one, and the
	// next could belong to the message. A stream has to be UTF-8.
	return []byte("data: " + lineEnds.Replace(otlptext.Valid(m.Log.Message)) + "\n\n"), nil
}

// Start implements push.Adapter.
func (a *adapter) Start(_ context.Context, hub *push.Hub) error {
	a.hub = hub
	a.server = &http.Server{Handler: http.HandlerFunc(a.handle), ReadHeaderTimeout: headerTime, MaxHeaderBytes: maxHeader - goAllows}
	// A connection is for one stream.
	a.server.SetKeepAlivesEnabled(false)
	go func() {
		defer close(a.served)
		if err := a.server.Serve(a.listener); !errors.Is(err, http.ErrServerClosed) && !errors.Is(err, net.ErrClosed) {
			a.logger.Error("the sse server has failed", zap.Error(err))
		}
	}()
	return nil
}

// handle serves one client.
func (a *adapter) handle(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Path != a.path:
		http.NotFound(w, r)
		return
	case r.Method != http.MethodGet:
		w.Header().Set("Allow", http.MethodGet)
		http.Error(w, "the event stream is there for GET", http.StatusMethodNotAllowed)
		return
	case r.ContentLength != 0:
		// The server does not notice that a client leaves as long as there is a body to read.
		http.Error(w, "the request must not have a body", http.StatusBadRequest)
		return
	}
	conn, err := a.hub.Connect(strconv.FormatUint(a.clients.Add(1), 10), push.WithPolicy(push.SSE()))
	if err != nil {
		http.Error(w, "the server is stopping", http.StatusServiceUnavailable)
		return
	}
	a.present.Add(1)
	defer a.present.Add(-1)
	control := http.NewResponseController(w)
	freed := make(chan struct{})
	go func() {
		defer close(freed)
		<-conn.Done()
		// It frees a write that is stuck. If none is, the end of the response still goes out.
		_ = control.SetWriteDeadline(time.Now().Add(lastWrite))
	}()
	defer func() {
		conn.Close()
		<-freed // The response writer is not for use after the return.
	}()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	if err := control.Flush(); err != nil {
		return // Safety net: the client left in this moment.
	}
	a.logger.Debug("an sse client has connected", zap.String("connection", conn.ID()), zap.String("remote", r.RemoteAddr))
	err = conn.Serve(r.Context(), func(d *push.Delivery) error { return a.write(w, control, d.Message.Frame) })
	if errors.Is(err, push.ErrStuck) {
		a.logger.Warn("an sse client did not read, and is disconnected", zap.String("connection", conn.ID()), zap.String("remote", r.RemoteAddr))
	}
	a.logger.Debug("an sse client is gone", zap.String("connection", conn.ID()), zap.Error(err))
}

func (a *adapter) write(w http.ResponseWriter, control *http.ResponseController, frame []byte) error {
	start := time.Now()
	_, err := w.Write(frame)
	if err == nil {
		err = control.Flush()
	}
	ctx := context.Background()
	if err != nil {
		a.metrics.BlitzOutputSendErrorsCounter.Add(ctx, 1, outputType, "logs")
		return err
	}
	a.metrics.BlitzOutputEntryRateCounter.Add(ctx, 1, outputType, "logs")
	a.metrics.BlitzOutputRequestSizeHistogram.Record(ctx, int64(len(frame)), outputType, "logs")
	a.metrics.BlitzOutputRequestLatencyHistogram.Record(ctx, output.DurationMillis(time.Since(start)), outputType, "logs")
	return nil
}

// Stop implements push.Adapter.
func (a *adapter) Stop(ctx context.Context) error {
	_ = a.listener.Close()
	err := a.hub.Stop(ctx)
	goodbye, cancel := context.WithTimeout(ctx, goodbyeTime)
	defer cancel()
	if a.server.Shutdown(goodbye) != nil {
		_ = a.server.Close()
	}
	<-a.served
	return err
}

// Output is the sse output.
type Output struct {
	adapter *adapter
	hub     *push.Hub
}

var _ output.LogWriter = (*Output)(nil)

// New starts to listen on address and serves the event stream on path, such as /events.
func New(ctx context.Context, address, path string, tel embed.TelemetrySettings) (*Output, error) {
	a, err := newAdapter(ctx, address, path, tel)
	if err != nil {
		return nil, fmt.Errorf("sse output: %w", err)
	}
	hub, err := push.Start(ctx, a, push.HubOptions{Telemetry: tel})
	if err != nil {
		return nil, err // Safety net: this adapter always starts.
	}
	a.logger.Info("The sse output takes clients", zap.String("address", a.listener.Addr().String()), zap.String("path", path))
	return &Output{adapter: a, hub: hub}, nil
}

// Addr returns the address on which the output listens.
func (o *Output) Addr() string { return o.adapter.listener.Addr().String() }

// WriteLog implements output.LogWriter. It waits until every client has the log before,
// or until ctx ends.
func (o *Output) WriteLog(ctx context.Context, data output.LogRecord) error {
	o.adapter.metrics.BlitzOutputEntriesReceivedCounter.Add(ctx, 1, outputType, "logs")
	if o.adapter.probe.Meter() != nil {
		return o.measure(ctx, data)
	}
	return o.hub.ConsumeLogs(ctx, []embed.LogRecord{data})
}

// Connected reports whether a client is connected, and closes the channel when that can have
// changed.
func (o *Output) Connected() (bool, <-chan struct{}) { return o.hub.Connected() }

// SupportedTelemetry implements output.Writer.
func (o *Output) SupportedTelemetry() []telemetry.Type { return []telemetry.Type{telemetry.Logs} }

// Stop lets the clients have what they were handed, and ends their streams.
func (o *Output) Stop(ctx context.Context) error { return o.adapter.Stop(ctx) }

var _ capacity.Output = (*Output)(nil)

var (
	errNoClient = errors.New("no client is connected")
	errNotAll   = errors.New("a client has left, or did not get a log")
)

// measure writes a log and waits until every client has it. Otherwise the last one would
// count before its write is over, and one that nobody gets would count too.
func (o *Output) measure(ctx context.Context, data output.LogRecord) error {
	size := int64(len(data.Message))
	return o.adapter.probe.Write(capacity.Volume{Events: 1, Bytes: size, WireBytes: size}, count.Hold(ctx), func() error {
		ctx, cancel := o.outlast(ctx)
		defer cancel()
		permit, _, _ := count.NewTracker(1).Acquire()
		err := o.hub.ConsumeLogs(count.WithPermit(ctx, permit), []embed.LogRecord{data})
		if err != nil {
			permit.Release()
			if o.adapter.present.Load() == 0 && !errors.Is(err, push.ErrStuck) {
				return errNoClient // It has no deadline in it, which would be an overload.
			}
			return err
		}
		permit.Commit()
		select {
		case <-permit.Settled():
		case <-ctx.Done():
			return ctx.Err()
		}
		if !permit.Delivered() {
			return errNotAll
		}
		return nil
	})
}

// outlast returns a context with the deadline of ctx that goes on for a while when ctx is
// canceled. The log is counted as sent, so the end of the measurement must not take it back
// from a client, at whatever point it is.
func (o *Output) outlast(ctx context.Context) (context.Context, context.CancelFunc) {
	longer, cancel := context.WithCancel(context.WithoutCancel(ctx))
	expire := func() {}
	if deadline, ok := ctx.Deadline(); ok {
		longer, expire = context.WithDeadline(longer, deadline)
	}
	stop := context.AfterFunc(ctx, func() {
		if o.adapter.present.Load() > 0 {
			select {
			case <-time.After(headerTime):
			case <-longer.Done():
			}
		}
		cancel()
	})
	return longer, func() { stop(); expire(); cancel() }
}

// Measure implements capacity.Output.
func (o *Output) Measure(m *capacity.Meter) { o.adapter.probe.Measure(m) }

// CapacityTraits implements capacity.Output.
func (o *Output) CapacityTraits() capacity.Traits {
	return capacity.Traits{
		Title: "SSE client", Load: capacity.ByRate, Proof: capacity.ProofWritten, Records: "events",
		Meaning: "events that were written to every client that is connected. A client that does not keep up holds Blitz back, and then this is the rate of the slowest",
	}
}

// measuredBuffer is the send buffer of a connection in a measurement, as for tcp. The system
// would give it megabytes, which look as if the client had them.
const measuredBuffer = 128 << 10

type measuredListener struct {
	net.Listener
	probe *capacity.Probe
}

func (l measuredListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if tcp, ok := conn.(*net.TCPConn); ok && l.probe.Meter() != nil {
		_ = tcp.SetWriteBuffer(measuredBuffer) // Without it a result only takes longer.
	}
	return conn, err
}
