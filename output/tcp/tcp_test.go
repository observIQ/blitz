package tcp

import (
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/generator/count"
	"github.com/observiq/blitz/internal/counttest"
	"github.com/observiq/blitz/output"
	"github.com/stretchr/testify/require"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.uber.org/zap"
)

func TestNew(t *testing.T) {
	logger := zap.NewNop()

	tests := []struct {
		name        string
		host        string
		port        string
		workers     int
		wantErr     bool
		errContains string
	}{
		{
			name:    "valid configuration with default workers",
			host:    "localhost",
			port:    "8080",
			workers: 0, // Should default to 1
			wantErr: false,
		},
		{
			name:    "valid configuration with custom workers",
			host:    "example.com",
			port:    "9090",
			workers: 3,
			wantErr: false,
		},
		{
			name:    "valid configuration with single worker",
			host:    "127.0.0.1",
			port:    "3000",
			workers: 1,
			wantErr: false,
		},
		{
			name:        "nil logger",
			host:        "localhost",
			port:        "8080",
			workers:     1,
			wantErr:     true,
			errContains: "logger cannot be nil",
		},
		{
			name:        "empty host",
			host:        "",
			port:        "8080",
			workers:     1,
			wantErr:     true,
			errContains: "host cannot be empty",
		},
		{
			name:        "empty port",
			host:        "localhost",
			port:        "",
			workers:     1,
			wantErr:     true,
			errContains: "port cannot be empty",
		},
		{
			name:        "negative workers",
			host:        "localhost",
			port:        "8080",
			workers:     -1,
			wantErr:     false, // Should default to 1
			errContains: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var tcp *TCP
			var err error

			if tt.name == "nil logger" {
				tcp, err = New(nil, tt.host, tt.port, tt.workers, nil, embed.NopTelemetry())
			} else {
				tcp, err = New(logger, tt.host, tt.port, tt.workers, nil, embed.NopTelemetry())
			}

			if tt.wantErr {
				if err == nil {
					t.Errorf("New() expected error but got none")
					return
				}
				if tt.errContains != "" && !strings.Contains(err.Error(), tt.errContains) {
					t.Errorf("New() error = %v, want error containing %q", err, tt.errContains)
				}
				return
			}

			if err != nil {
				t.Errorf("New() unexpected error = %v", err)
				return
			}

			if tcp == nil {
				t.Errorf("New() returned nil TCP instance")
				return
			}

			// Verify the configuration was set correctly
			if tcp.host != tt.host {
				t.Errorf("New() host = %v, want %v", tcp.host, tt.host)
			}
			if tcp.port != tt.port {
				t.Errorf("New() port = %v, want %v", tcp.port, tt.port)
			}

			// Verify workers defaulting
			expectedWorkers := tt.workers
			if tt.workers <= 0 {
				expectedWorkers = DefaultTCPWorkers
			}
			if tcp.workers != expectedWorkers {
				t.Errorf("New() workers = %v, want %v", tcp.workers, expectedWorkers)
			}

			// Verify channel was created
			if tcp.dataChan == nil {
				t.Errorf("New() dataChan is nil")
			}

			// Verify context was created
			if tcp.ctx == nil {
				t.Errorf("New() ctx is nil")
			}
			if tcp.cancel == nil {
				t.Errorf("New() cancel is nil")
			}

			// Clean up
			tcp.Stop(context.Background())
		})
	}
}

func TestTCP_Integration(t *testing.T) {
	logger := zap.NewNop()

	// Start a TCP server on a random available port
	listener, serverAddr := startTestTCPServer(t)
	defer listener.Close()

	// Extract host and port from the server address
	host, port, err := net.SplitHostPort(serverAddr)
	if err != nil {
		t.Fatalf("Failed to split server address: %v", err)
	}

	// Create TCP client
	tcp, err := New(logger, host, port, 1, nil, embed.NopTelemetry())
	if err != nil {
		t.Fatalf("Failed to create TCP client: %v", err)
	}

	// Test data to send
	testData1 := "Hello, World!"
	testData2 := "Second message"

	// Send first message
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	err = tcp.WriteLog(ctx, output.LogRecord{Message: testData1})
	if err != nil {
		t.Errorf("First Write() failed: %v", err)
	}

	// Send second message
	err = tcp.WriteLog(ctx, output.LogRecord{Message: testData2})
	if err != nil {
		t.Errorf("Second Write() failed: %v", err)
	}

	// Wait for the server to receive both messages before stopping. Stop closes
	// the data channel and cancels the worker context at the same time, so any
	// data still buffered can be dropped if we stop before the worker drains it.
	require.Eventually(t, func() bool {
		var allData []byte
		for _, data := range getReceivedData(t) {
			allData = append(allData, data...)
		}
		s := string(allData)
		return strings.Contains(s, testData1) && strings.Contains(s, testData2)
	}, 5*time.Second, 10*time.Millisecond)

	// Stop the client
	err = tcp.Stop(ctx)
	if err != nil {
		t.Errorf("Stop() failed: %v", err)
	}

	// Verify the server received the data
	receivedData := getReceivedData(t)

	// TCP is a stream protocol, so messages might be concatenated
	// We'll check that we received at least one message containing our data
	if len(receivedData) == 0 {
		t.Errorf("Expected at least 1 message, got 0")
		return
	}

	// Combine all received data to check content
	var allData []byte
	for _, data := range receivedData {
		allData = append(allData, data...)
	}

	// Check that both test messages are present in the received data
	// Note: TCP output now appends \n to each message
	allDataStr := string(allData)
	if !strings.Contains(allDataStr, string(testData1)) {
		t.Errorf("First message %q not found in received data: %q", string(testData1), allDataStr)
	}
	if !strings.Contains(allDataStr, string(testData2)) {
		t.Errorf("Second message %q not found in received data: %q", string(testData2), allDataStr)
	}
}

func TestTCP_WriteAfterStop(t *testing.T) {
	logger := zap.NewNop()

	// Start a TCP server
	listener, serverAddr := startTestTCPServer(t)
	defer listener.Close()

	host, port, err := net.SplitHostPort(serverAddr)
	if err != nil {
		t.Fatalf("Failed to split server address: %v", err)
	}

	// Create TCP client
	tcp, err := New(logger, host, port, 1, nil, embed.NopTelemetry())
	if err != nil {
		t.Fatalf("Failed to create TCP client: %v", err)
	}

	// Stop the client
	ctx := context.Background()
	err = tcp.Stop(ctx)
	if err != nil {
		t.Errorf("Stop() failed: %v", err)
	}

	// Try to write after stop - should either panic or return error
	defer func() {
		if r := recover(); r != nil {
			// Panic is expected due to race condition
			// This is acceptable behavior
		}
	}()

	err = tcp.WriteLog(ctx, output.LogRecord{Message: "This should fail"})
	if err != nil {
		// Error is also expected due to race condition
		if !strings.Contains(err.Error(), "TCP output is shutting down") {
			t.Errorf("Write after Stop should return shutdown error, got: %v", err)
		}
	}
}

func TestTCP_StopTwice(t *testing.T) {
	logger := zap.NewNop()

	// Start a TCP server
	listener, serverAddr := startTestTCPServer(t)
	defer listener.Close()

	host, port, err := net.SplitHostPort(serverAddr)
	if err != nil {
		t.Fatalf("Failed to split server address: %v", err)
	}

	// Create TCP client
	tcp, err := New(logger, host, port, 1, nil, embed.NopTelemetry())
	if err != nil {
		t.Fatalf("Failed to create TCP client: %v", err)
	}

	// Stop the client first time
	ctx := context.Background()
	err = tcp.Stop(ctx)
	if err != nil {
		t.Errorf("First Stop() failed: %v", err)
	}

	// Try to stop again - should panic
	defer func() {
		if r := recover(); r == nil {
			t.Errorf("Second Stop should panic, but didn't")
		}
	}()

	tcp.Stop(ctx)
}

func TestTCP_IntegrationTLS(t *testing.T) {
	logger := zap.NewNop()

	cert, caCertPool, err := newTestCert()
	require.NoError(t, err)

	// Start a TLS TCP server on a random available port
	tlsConfig := &tls.Config{
		Certificates: []tls.Certificate{cert},
		MinVersion:   tls.VersionTLS12,
	}

	listener, err := tls.Listen("tcp", "127.0.0.1:0", tlsConfig)
	if err != nil {
		t.Fatalf("Failed to start TLS TCP server: %v", err)
	}
	defer listener.Close()

	serverAddr := listener.Addr().String()

	// Reset received data
	dataMutex.Lock()
	receivedData = make([][]byte, 0)
	dataMutex.Unlock()

	// Start server goroutine
	serverReady := make(chan bool, 1)
	go func() {
		serverReady <- true
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go handleTestConnection(conn)
		}
	}()

	// Wait for server to be ready. Once Accept is being driven, the kernel
	// backlog accepts the client connection, and the final Eventually poll
	// covers actual data delivery, so no fixed startup sleep is needed.
	<-serverReady

	// Extract host and port from the server address
	host, port, err := net.SplitHostPort(serverAddr)
	if err != nil {
		t.Fatalf("Failed to split server address: %v", err)
	}

	// Create TLS config for client
	// Note: Since the certificate is for "localhost", we need to set ServerName
	clientTLSConfig := &tls.Config{
		RootCAs:            caCertPool,
		InsecureSkipVerify: false,
		MinVersion:         tls.VersionTLS12,
		ServerName:         "localhost", // Certificate is valid for localhost
	}

	// Create TCP client with TLS
	tcp, err := New(logger, host, port, 1, clientTLSConfig, embed.NopTelemetry())
	if err != nil {
		t.Fatalf("Failed to create TLS TCP client: %v", err)
	}

	// Test data to send
	testData1 := "Hello, TLS World!"
	testData2 := "Second TLS message"

	// Send first message
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	err = tcp.WriteLog(ctx, output.LogRecord{Message: testData1})
	if err != nil {
		t.Errorf("First Write() failed: %v", err)
	}

	// Send second message
	err = tcp.WriteLog(ctx, output.LogRecord{Message: testData2})
	if err != nil {
		t.Errorf("Second Write() failed: %v", err)
	}

	// Wait for the server to receive both messages before stopping. Stop closes
	// the data channel and cancels the worker context at the same time, so any
	// data still buffered can be dropped if we stop before the worker drains it.
	require.Eventually(t, func() bool {
		var allData []byte
		for _, data := range getReceivedData(t) {
			allData = append(allData, data...)
		}
		s := string(allData)
		return strings.Contains(s, testData1) && strings.Contains(s, testData2)
	}, 5*time.Second, 10*time.Millisecond)

	// Stop the client
	err = tcp.Stop(ctx)
	if err != nil {
		t.Errorf("Stop() failed: %v", err)
	}

	// Verify the server received the data
	receivedData := getReceivedData(t)

	// TCP is a stream protocol, so messages might be concatenated
	if len(receivedData) == 0 {
		t.Errorf("Expected at least 1 message, got 0")
		return
	}

	// Combine all received data to check content
	var allData []byte
	for _, data := range receivedData {
		allData = append(allData, data...)
	}

	// Check that both test messages are present in the received data
	allDataStr := string(allData)
	if !strings.Contains(allDataStr, string(testData1)) {
		t.Errorf("First message %q not found in received data: %q", string(testData1), allDataStr)
	}
	if !strings.Contains(allDataStr, string(testData2)) {
		t.Errorf("Second message %q not found in received data: %q", string(testData2), allDataStr)
	}
}

// TestTCP_StopWithUnreachableDestinationDoesNotHang verifies that Stop completes
// (without hanging) when buffered records cannot be drained because the
// destination is unreachable. Pointing at a port that refuses means the worker never
// connects, so the records stay buffered until Stop, and the drain's connect
// attempt fails fast rather than blocking shutdown.
func TestTCP_StopWithUnreachableDestinationDoesNotHang(t *testing.T) {
	logger := zap.NewNop()

	host, port := refusingPort(t)
	tcp, err := New(logger, host, port, 1, nil, embed.NopTelemetry())
	require.NoError(t, err)

	// The worker cannot connect, so these stay buffered (well under channel cap).
	ctx := context.Background()
	for i := 0; i < 10; i++ {
		require.NoError(t, tcp.WriteLog(ctx, output.LogRecord{Message: fmt.Sprintf("unreachable-%d", i)}))
	}

	done := make(chan error, 1)
	go func() { done <- tcp.Stop(ctx) }()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(15 * time.Second):
		t.Fatal("Stop hung when draining to an unreachable destination")
	}
}

// Test server implementation
var (
	receivedData [][]byte
	dataMutex    sync.Mutex
)

func startTestTCPServer(t *testing.T) (net.Listener, string) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("Failed to start test server: %v", err)
	}

	// Reset received data
	dataMutex.Lock()
	receivedData = make([][]byte, 0)
	dataMutex.Unlock()

	// Start server goroutine
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				// Listener closed, exit
				return
			}

			go handleTestConnection(conn)
		}
	}()

	return listener, listener.Addr().String()
}

func handleTestConnection(conn net.Conn) {
	defer conn.Close()

	buffer := make([]byte, 1024)
	for {
		n, err := conn.Read(buffer)
		if err != nil {
			// Connection closed or error, exit
			return
		}

		// Store received data
		data := make([]byte, n)
		copy(data, buffer[:n])

		dataMutex.Lock()
		receivedData = append(receivedData, data)
		dataMutex.Unlock()
	}
}

func getReceivedData(t *testing.T) [][]byte {
	dataMutex.Lock()
	defer dataMutex.Unlock()

	// Return a copy of the received data
	result := make([][]byte, len(receivedData))
	for i, data := range receivedData {
		result[i] = make([]byte, len(data))
		copy(result[i], data)
	}

	return result
}

// fakeConn is a minimal net.Conn used to exercise drainTo's send-failure and
// context/deadline branches without real network I/O.
type fakeConn struct {
	writeErr   error
	writes     int
	writeDelay time.Duration // makes Write take a known time, to measure send latency
}

func (f *fakeConn) Read([]byte) (int, error) { return 0, io.EOF }
func (f *fakeConn) Write(b []byte) (int, error) {
	f.writes++
	if f.writeDelay > 0 {
		time.Sleep(f.writeDelay)
	}
	if f.writeErr != nil {
		return 0, f.writeErr
	}
	return len(b), nil
}
func (f *fakeConn) Close() error                     { return nil }
func (f *fakeConn) LocalAddr() net.Addr              { return &net.TCPAddr{} }
func (f *fakeConn) RemoteAddr() net.Addr             { return &net.TCPAddr{} }
func (f *fakeConn) SetDeadline(time.Time) error      { return nil }
func (f *fakeConn) SetReadDeadline(time.Time) error  { return nil }
func (f *fakeConn) SetWriteDeadline(time.Time) error { return nil }

// TestSendDataRecordsLatencyInMillis is the call-site guard for latency units: a
// send that takes a known ~20ms must record request_latency ABOVE the le=5ms
// bucket. It exercises the real recording path in sendData, so a regression to
// time.Since(start).Seconds() (which would record ~0.02 and collapse into
// le=5) fails this test. This is the check the unit-string assertion in
// output/duration_test.go cannot make: the unit string is unchanged by such a
// regression. The deliberate write delay is the point of the test (it measures
// timing), so a fixed sleep is appropriate here rather than a polling helper.
func TestSendDataRecordsLatencyInMillis(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	m, err := output.NewMetrics(mp)
	require.NoError(t, err)

	tcp := &TCP{logger: zap.NewNop(), tel: embed.NopTelemetry(), metrics: m}
	require.NoError(t, tcp.sendData(&fakeConn{writeDelay: 20 * time.Millisecond}, "payload"))

	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(context.Background(), &rm))

	var sum float64
	var found bool
	for _, sm := range rm.ScopeMetrics {
		for _, mm := range sm.Metrics {
			if mm.Name != "blitz.output.request_latency" {
				continue
			}
			h, ok := mm.Data.(metricdata.Histogram[float64])
			require.True(t, ok, "request_latency should be a float64 histogram")
			require.NotEmpty(t, h.DataPoints)
			sum = h.DataPoints[0].Sum
			found = true
		}
	}
	require.True(t, found, "request_latency histogram not recorded")
	require.Greaterf(t, sum, 5.0, "a ~20ms send must record ms-scale latency; got %v (a .Seconds() regression records ~0.02)", sum)
}

// drainBuffered with an empty channel must return before attempting to connect.
func TestTCP_drainBuffered_emptyChannelReturnsEarly(t *testing.T) {
	tcp := &TCP{logger: zap.NewNop(), dataChan: make(chan tcpItem, 1)}
	tcp.drainBuffered(context.Background())
}

// drainTo stops at the first send failure, leaving the rest undrained.
func TestTCP_drainTo_stopsOnSendError(t *testing.T) {
	m, err := output.NewMetrics(embed.NopTelemetry().MeterProvider)
	require.NoError(t, err)
	tcp := &TCP{logger: zap.NewNop(), tel: embed.NopTelemetry(), metrics: m, dataChan: make(chan tcpItem, 4)}
	tcp.dataChan <- newTCPItem(context.Background(), "one")
	tcp.dataChan <- newTCPItem(context.Background(), "two")
	close(tcp.dataChan)

	conn := &fakeConn{writeErr: fmt.Errorf("write failed")}
	tcp.drainTo(context.Background(), conn, time.Now().Add(time.Hour))

	require.Equal(t, 1, conn.writes, "drainTo should stop after the first failed send")
}

// drainTo returns without sending when the context is already done.
func TestTCP_drainTo_stopsWhenContextDone(t *testing.T) {
	tcp := &TCP{logger: zap.NewNop(), dataChan: make(chan tcpItem, 4)}
	tcp.dataChan <- newTCPItem(context.Background(), "one")
	close(tcp.dataChan)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	conn := &fakeConn{}
	tcp.drainTo(ctx, conn, time.Now().Add(time.Hour))

	require.Equal(t, 0, conn.writes, "drainTo should not send once the context is done")
}

// TestTCP_StopDrainsBufferedRecords verifies Stop() drains everything already
// buffered before returning, instead of dropping records that are still queued
// when shutdown begins. Unlike the other delivery tests, this one does NOT poll
// for delivery before calling Stop — draining is Stop()'s responsibility.
func TestTCP_StopDrainsBufferedRecords(t *testing.T) {
	logger := zap.NewNop()

	listener, serverAddr := startTestTCPServer(t)
	defer listener.Close()

	host, port, err := net.SplitHostPort(serverAddr)
	require.NoError(t, err)

	tcp, err := New(logger, host, port, 1, nil, embed.NopTelemetry())
	require.NoError(t, err)

	// Queue a backlog of uniquely-identifiable records as fast as possible, so a
	// large number are still buffered when Stop is called, then stop immediately.
	const n = 100
	ctx := context.Background()
	for i := 0; i < n; i++ {
		require.NoError(t, tcp.WriteLog(ctx, output.LogRecord{Message: fmt.Sprintf("drain-msg-%d", i)}))
	}

	require.NoError(t, tcp.Stop(ctx))

	// Once Stop has returned, every record must have been delivered. Poll only to
	// let the test server goroutine finish reading bytes already on the wire; no
	// new records can be sent after Stop returns, so a missing record means it was
	// dropped rather than drained.
	// Once Stop has returned, every record must have been delivered. Poll only to
	// let the test server goroutine finish reading bytes already on the wire; no
	// new records can be sent after Stop returns, so a missing record means it was
	// dropped rather than drained.
	require.Eventually(t, func() bool {
		var all []byte
		for _, d := range getReceivedData(t) {
			all = append(all, d...)
		}
		s := string(all)
		for i := 0; i < n; i++ {
			if !strings.Contains(s, fmt.Sprintf("drain-msg-%d\n", i)) {
				return false
			}
		}
		return true
	}, 3*time.Second, 10*time.Millisecond, "all buffered records should be delivered before Stop returns")
}

// TestTCP_PermitSettlesWhenSent pins that a queued record's permit counts
// only once the record is written to the destination.
func TestTCP_PermitSettlesWhenSent(t *testing.T) {
	listener, serverAddr := startTestTCPServer(t)
	defer listener.Close()
	host, port, err := net.SplitHostPort(serverAddr)
	require.NoError(t, err)
	tcp, err := New(zap.NewNop(), host, port, 1, nil, embed.NopTelemetry())
	require.NoError(t, err)
	defer func() { _ = tcp.Stop(context.Background()) }()

	ctx, p := counttest.Held(t)
	require.NoError(t, tcp.WriteLog(ctx, output.LogRecord{Message: "held"}))
	p.Commit()

	require.True(t, counttest.Settled(p))
	require.True(t, p.Delivered())
}

// refusingPort returns an address that refuses connections for the whole test. The port is
// that of the near end of a connection, so no other program can listen on it.
func refusingPort(t *testing.T) (host, port string) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer func() { _ = l.Close() }()
	near, err := net.Dial("tcp", l.Addr().String())
	require.NoError(t, err)
	t.Cleanup(func() { _ = near.Close() })
	far, err := l.Accept()
	require.NoError(t, err)
	t.Cleanup(func() { _ = far.Close() })
	host, port, err = net.SplitHostPort(near.LocalAddr().String())
	require.NoError(t, err)
	return host, port
}

// TestTCP_UnsentRecordReleasesPermit pins that a record still queued when the
// destination never accepts is not counted: Stop's failed drain returns its
// permit.
func TestTCP_UnsentRecordReleasesPermit(t *testing.T) {
	host, port := refusingPort(t)
	tcp, err := New(zap.NewNop(), host, port, 1, nil, embed.NopTelemetry())
	require.NoError(t, err)

	ctx, p := counttest.Held(t)
	require.NoError(t, tcp.WriteLog(ctx, output.LogRecord{Message: "stranded"}))
	p.Commit()
	counttest.StaysPending(t, p, "the record has not reached the destination, so its permit must still be owed")

	require.NoError(t, tcp.Stop(context.Background()))
	require.True(t, counttest.Settled(p))
	require.False(t, p.Delivered())
}

// TestTCP_drainTo_releasesEveryUnsentRecord pins that a drain that stops early
// settles every record it did not send as failed, not just the first.
func TestTCP_drainTo_releasesEveryUnsentRecord(t *testing.T) {
	m, err := output.NewMetrics(embed.NopTelemetry().MeterProvider)
	require.NoError(t, err)
	tcp := &TCP{logger: zap.NewNop(), tel: embed.NopTelemetry(), metrics: m, dataChan: make(chan tcpItem, 4)}
	ctx1, p1 := counttest.Held(t)
	ctx2, p2 := counttest.Held(t)
	tcp.dataChan <- newTCPItem(ctx1, "one")
	tcp.dataChan <- newTCPItem(ctx2, "two")
	p1.Commit()
	p2.Commit()
	close(tcp.dataChan)

	tcp.drainTo(context.Background(), &fakeConn{writeErr: fmt.Errorf("write failed")}, time.Now().Add(time.Hour))

	for _, p := range []count.Permit{p1, p2} {
		require.True(t, counttest.Settled(p))
		require.False(t, p.Delivered())
	}
}

// TestTCP_deliverReportsSendResult pins the worker's send step: a failed
// write fails the record's permit.
func TestTCP_deliverReportsSendResult(t *testing.T) {
	m, err := output.NewMetrics(embed.NopTelemetry().MeterProvider)
	require.NoError(t, err)
	tcp := &TCP{logger: zap.NewNop(), tel: embed.NopTelemetry(), metrics: m}

	ctx, p := counttest.Held(t)
	item := newTCPItem(ctx, "x")
	p.Commit()
	require.Error(t, tcp.deliver(&fakeConn{writeErr: fmt.Errorf("reset")}, item))
	require.True(t, counttest.Settled(p))
	require.False(t, p.Delivered())
}

// TestTCP_UnqueuedWriteReleasesPermit pins that a record that never reaches
// the queue is released.
func TestTCP_UnqueuedWriteReleasesPermit(t *testing.T) {
	counttest.ReleasesUnqueued(t, func(writeCtx, outputCtx context.Context) error {
		o := &TCP{dataChan: make(chan tcpItem), ctx: outputCtx}
		return o.WriteLog(writeCtx, output.LogRecord{Message: "x"})
	})
}

// TestTCP_serveReturnsOnSendFailure pins that a failed send releases the
// record and returns, so the worker manager reconnects.
func TestTCP_serveReturnsOnSendFailure(t *testing.T) {
	m, err := output.NewMetrics(embed.NopTelemetry().MeterProvider)
	require.NoError(t, err)
	tcp := &TCP{logger: zap.NewNop(), tel: embed.NopTelemetry(), metrics: m, ctx: context.Background(),
		dataChan: make(chan tcpItem, 1)}
	ctx, p := counttest.Held(t)
	tcp.dataChan <- newTCPItem(ctx, "x")
	p.Commit()

	tcp.serve(0, &fakeConn{writeErr: fmt.Errorf("connection reset")})
	require.True(t, counttest.Settled(p))
	require.False(t, p.Delivered())
}

// TestNewKeepsTheTLSConfig pins that New does not write to the config of the caller, which
// may use it for other hosts too.
func TestNewKeepsTheTLSConfig(t *testing.T) {
	cfg := &tls.Config{MinVersion: tls.VersionTLS12}
	tcp, err := New(zap.NewNop(), "127.0.0.1", "1", 1, cfg, embed.NopTelemetry())
	require.NoError(t, err)
	t.Cleanup(func() { _ = tcp.Stop(context.Background()) })
	require.Equal(t, "127.0.0.1", tcp.tlsConfig.ServerName)
	require.Empty(t, cfg.ServerName)

	cfg.ServerName = "blitz.example"
	named, err := New(zap.NewNop(), "127.0.0.1", "1", 1, cfg, embed.NopTelemetry())
	require.NoError(t, err)
	t.Cleanup(func() { _ = named.Stop(context.Background()) })
	require.Equal(t, "blitz.example", named.tlsConfig.ServerName)
}

// TestConnectGivesUpOnASilentServer pins that the handshake has a time limit, so a server
// that never answers cannot hold a worker, or Stop, forever.
func TestConnectGivesUpOnASilentServer(t *testing.T) {
	// The backlog completes the TCP connection, and nothing ever reads or answers.
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = lis.Close() })
	host, port, err := net.SplitHostPort(lis.Addr().String())
	require.NoError(t, err)
	out := &TCP{
		logger:    zap.NewNop(),
		host:      host,
		port:      port,
		tlsConfig: &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12},
		// Long enough for the dial.
		connectTimeout: time.Second,
	}

	done := make(chan error, 1)
	go func() {
		_, err := out.connect(t.Context())
		done <- err
	}()
	select {
	case err := <-done:
		require.ErrorIs(t, err, context.DeadlineExceeded)
	case <-time.After(30 * time.Second):
		t.Fatal("the handshake did not give up")
	}
}
