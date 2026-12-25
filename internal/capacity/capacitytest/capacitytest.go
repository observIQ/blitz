// Package capacitytest measures an output against a target with a known limit, in one
// process. It is for tests.
//
// In a bubble of testing/synctest, the clock stands still while anything works. Then the
// result depends on the target and not on this machine, however busy that is. A bubble only
// knows that something waits if it does so in memory, so the connections come from Listen
// or Pipe there.
package capacitytest

import (
	"bytes"
	"context"
	"crypto/tls"
	"io"
	"math"
	"net"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/observiq/blitz/internal/capacity"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

const (
	// step is long enough for the jitter of a busy machine.
	step = 500 * time.Millisecond
	// lag is how much of the unused time a schedule can catch up, for that jitter. More
	// would let a target go over its limit for a while.
	lag = 20 * time.Millisecond
	// fastest is the rate from which on the generator does not wait anymore.
	fastest = 1e5

	patience = 30 * time.Second
	tick     = 5 * time.Millisecond

	// underWay is how many packets can be on their way to a port, so that the smallest
	// buffer that a system has is enough for them.
	underWay = 8
)

// Schedule gives every record its turn. So what a target takes in a second does not
// depend on how busy this machine is, as long as Blitz sends enough.
type Schedule struct {
	Limit float64 // records per second, 0 for no limit

	mu   sync.Mutex
	next time.Time
}

// Take returns how long n records have to wait. Unused turns are lost.
func (s *Schedule) Take(n int) time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	if earliest := now.Add(-lag); s.next.Before(earliest) {
		s.next = earliest
	}
	if s.Limit > 0 {
		s.next = s.next.Add(time.Duration(float64(n) / s.Limit * float64(time.Second)))
	}
	return s.next.Sub(now)
}

func (s *Schedule) free() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Limit = 0
}

// Reader reads lines from connections, pipes and files, all of them together at the
// limit.
type Reader struct {
	Schedule
	Lines, Bytes atomic.Int64
}

// Read reads r to its end and closes it.
func (l *Reader) Read(r io.ReadCloser) {
	defer func() { _ = r.Close() }()
	buf := make([]byte, 4096)
	for {
		n, err := r.Read(buf)
		lines := bytes.Count(buf[:n], []byte("\n"))
		l.Lines.Add(int64(lines))
		l.Bytes.Add(int64(n))
		if wait := l.Take(lines); wait > 0 {
			<-time.After(wait)
		}
		if err != nil {
			return
		}
	}
}

// Start reads r in the background until the end of the test, which waits for that, since
// a bubble cannot end while something sleeps in it.
func (l *Reader) Start(t *testing.T, r io.ReadCloser) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		l.Read(r)
	}()
	t.Cleanup(func() {
		l.free()
		_ = r.Close()
		<-done
	})
}

// Pipe returns a connection in memory to the reader, which has TLS if there is a
// configuration for it.
func (l *Reader) Pipe(t *testing.T, tlsConfig *tls.Config) net.Conn {
	t.Helper()
	client, server := newPipe()
	if tlsConfig != nil {
		server = tls.Server(server, tlsConfig)
	}
	l.Start(t, server)
	return client
}

// Listen accepts connections, with TLS if there is a configuration for it.
func (l *Reader) Listen(t *testing.T, tlsConfig *tls.Config) (port int) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	var readers sync.WaitGroup
	t.Cleanup(func() {
		_ = ln.Close()
		l.free()
		readers.Wait()
	})
	readers.Go(func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			_ = conn.(*net.TCPConn).SetReadBuffer(64 << 10)
			if tlsConfig != nil {
				conn = tls.Server(conn, tlsConfig)
			}
			readers.Go(func() { l.Read(conn) })
		}
	})
	return ln.Addr().(*net.TCPAddr).Port
}

// RequireAll waits until the reader has got what was still on its way, and checks that
// it is what the report says.
func (l *Reader) RequireAll(t *testing.T, r capacity.Report) {
	t.Helper()
	l.free()
	require.Eventually(t, func() bool { return l.Lines.Load() >= r.Sent.Events }, patience, tick)
	require.Equal(t, r.Sent.Events, l.Lines.Load())
	require.Equal(t, r.Sent.Bytes, l.Bytes.Load())
}

// Packets counts the UDP packets that arrive somewhere.
type Packets struct {
	n       atomic.Int64
	arrived chan struct{} // has one place
}

// Datagrams counts what arrives at a port. Call it outside a bubble, since it waits for
// the system.
func Datagrams(t *testing.T) (port int, received *Packets) {
	t.Helper()
	conn, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	_ = conn.SetReadBuffer(4 << 20) // As much as the system allows, so that none is lost.
	received = &Packets{arrived: make(chan struct{}, 1)}
	go func() {
		buf := make([]byte, 64<<10)
		for {
			if _, _, err := conn.ReadFromUDP(buf); err != nil {
				return
			}
			received.n.Add(1)
			select {
			case received.arrived <- struct{}{}:
			default:
			}
		}
	}()
	return conn.LocalAddr().(*net.UDPAddr).Port, received
}

// Follow waits until nearly all of the packets have arrived. The system drops those for
// which a receiver that gets no time has no room.
func (p *Packets) Follow(sent int64) {
	for p.n.Load() < sent-underWay {
		<-p.arrived
	}
}

// Require waits until all packets of the report have arrived.
func (p *Packets) Require(t *testing.T, r capacity.Report) {
	t.Helper()
	require.Eventually(t, func() bool { return p.n.Load() >= r.Sent.Events }, patience, tick)
	require.Equal(t, r.Sent.Events, p.n.Load())
}

// ServerTLS returns the TLS configuration of a test server.
func ServerTLS(t *testing.T) *tls.Config {
	t.Helper()
	s := httptest.NewUnstartedServer(nil)
	s.StartTLS()
	t.Cleanup(s.Close)
	return &tls.Config{Certificates: s.TLS.Certificates, MinVersion: tls.VersionTLS12}
}

// Output is one that can be measured and stopped.
type Output interface {
	capacity.Output
	// Stop ends the output, as that of any other does.
	Stop(context.Context) error
}

// Run is one measurement.
type Run struct {
	Output Output
	// Write makes one record and gives it to the output.
	Write func(ctx context.Context) error
	// Most is how many records the generator can make in a second, 0 for no limit.
	Most float64
	// MaxData is the data limit, 0 for none.
	MaxData int64
	// Step is how long a reading takes, 0 for the usual time.
	Step         time.Duration
	Acknowledged bool
}

// Measure runs the measurement, stops the output, and returns the final report.
func (run Run) Measure(t *testing.T) capacity.Report {
	t.Helper()
	if run.MaxData == 0 {
		run.MaxData = math.MaxInt64
	}
	if run.Step == 0 {
		run.Step = step
	}
	clock := clockwork.NewRealClock()
	m := capacity.NewMeter(run.MaxData, clock)
	run.Output.Measure(m)
	traits := run.Output.CapacityTraits()

	g := &generator{write: run.Write, most: run.Most}
	if traits.Load == capacity.ByWorkers {
		g.set(math.Inf(1))
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		g.run(ctx)
	}()

	o := capacity.Options{
		Clock: clock, Logger: zap.NewNop(), Meter: m, Output: traits, Quiet: cancel,
		SetRate:    func(perSecond float64) (paced bool, err error) { return g.set(perSecond), nil },
		CPU:        func() (idle, total float64) { return 0, 0 }, // It is that of all tests.
		MaxWorkers: 64, Step: run.Step, MaxTime: 2 * time.Minute, Acknowledged: run.Acknowledged,
	}
	if raiser, ok := run.Output.(capacity.Raiser); ok {
		o.SetWorkers = raiser.RaiseLoad
	}
	if traits.Load == capacity.ByScrape {
		g.set(1000)
	}
	r := capacity.Run(ctx, o)
	// Blitz stops the generators first too.
	cancel()
	select {
	case <-ended:
	case <-time.After(patience):
		t.Error("a write did not end with its context")
	}
	stopCtx, stop := context.WithTimeout(context.Background(), patience)
	defer stop()
	if err := run.Output.Stop(stopCtx); err != nil {
		t.Logf("stop: %v", err)
	}
	r.Finish(m)
	if r.Capacity != nil {
		t.Logf("%s: %.0f %s/s, requests of %d, stopped by %s %s after %.0f s and %d steps", r.Proof, r.Capacity.EventsPerSecond,
			r.Records, r.Capacity.Request.Events, r.StopReason, r.StopDetail, r.Seconds, len(r.Steps))
	}
	return r
}

// RequireLimit checks the result against the limit of the target.
func RequireLimit(t *testing.T, limit float64, proof capacity.Proof, r capacity.Report) {
	t.Helper()
	require.NotNil(t, r.Capacity, "%+v", r)
	require.InEpsilon(t, limit, r.Capacity.EventsPerSecond, 0.10, "%+v", r)
	require.Equal(t, proof, r.Proof)
	require.NotEmpty(t, r.Meaning)
	require.False(t, r.LowerBound, "%+v", r)
	require.NotNil(t, r.Recommendation)
	require.InEpsilon(t, 0.7*r.Capacity.EventsPerSecond, r.Recommendation.EventsPerSecond, 0.35, "%+v", r)
}

// RequireSpeed checks a result that only says how fast Blitz was.
func RequireSpeed(t *testing.T, speed float64, proof capacity.Proof, r capacity.Report) {
	t.Helper()
	require.NotNil(t, r.Capacity, "%+v", r)
	require.InEpsilon(t, speed, r.Capacity.EventsPerSecond, 0.10, "%+v", r)
	require.Equal(t, proof, r.Proof)
	require.Nil(t, r.Recommendation)
	require.False(t, r.BlitzLimited)
}

// generator makes records at a rate, one after the other.
type generator struct {
	write func(context.Context) error
	most  float64
	rate  atomic.Uint64 // the bits of a float64
}

// set changes the rate, and reports whether the generator keeps it.
func (g *generator) set(perSecond float64) (paced bool) {
	paced = perSecond < fastest
	if g.most > 0 {
		perSecond = min(perSecond, g.most)
	}
	g.rate.Store(math.Float64bits(perSecond))
	return paced
}

func (g *generator) run(ctx context.Context) {
	next := time.Now()
	for ctx.Err() == nil {
		rate := math.Float64frombits(g.rate.Load())
		if rate == 0 {
			rate = 1 // Until the first step.
		}
		if rate < fastest {
			next = next.Add(time.Duration(float64(time.Second) / rate))
			if earliest := time.Now().Add(-lag); next.Before(earliest) {
				next = earliest
			}
			if wait := time.Until(next); wait > time.Millisecond {
				select {
				case <-time.After(min(wait, 100*time.Millisecond)):
				case <-ctx.Done():
					return
				}
			}
		}
		_ = g.write(ctx) // The meter knows it.
	}
}
