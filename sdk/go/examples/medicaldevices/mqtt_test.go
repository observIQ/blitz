package main

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"io"
	"log/slog"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eclipse/paho.golang/autopaho"
	mqtt "github.com/mochi-mqtt/server/v2"
	"github.com/mochi-mqtt/server/v2/hooks/auth"
	"github.com/mochi-mqtt/server/v2/listeners"
	"github.com/mochi-mqtt/server/v2/packets"
	"github.com/observiq/blitz/sdk/go/blitzplugin/plugintest"
	"github.com/stretchr/testify/require"
)

const (
	patience = 30 * time.Second // how long a test waits for something that must happen
	often    = 5 * time.Millisecond
)

// waits counts how often the plugin has waited before an attempt to connect.
var waits atomic.Int64

// broker is a real MQTT broker in the test process.
type broker struct {
	address string
	server  *mqtt.Server
	close   func()

	mu       sync.Mutex
	messages []packets.Packet
}

// startBroker runs a broker that lets in only the user blitz with the password hunter2,
// if secured is set, and otherwise everybody.
func startBroker(t *testing.T, secured *tls.Config) *broker {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	b, d := &broker{}, &door{Listener: l}
	b.address = d.Address()
	if secured != nil {
		d.Listener = tls.NewListener(d.Listener, secured)
	}
	b.server = mqtt.New(&mqtt.Options{InlineClient: true, Logger: slog.New(slog.DiscardHandler)})
	require.NoError(t, b.server.AddListener(d))
	if secured == nil {
		require.NoError(t, b.server.AddHook(new(auth.AllowHook), nil))
	} else {
		require.NoError(t, b.server.AddHook(new(auth.Hook), &auth.Options{Ledger: &auth.Ledger{
			Auth: auth.AuthRules{{Username: "blitz", Password: "hunter2", Allow: true}},
		}}))
	}
	require.NoError(t, b.server.Subscribe("#", 1, func(_ *mqtt.Client, _ packets.Subscription, m packets.Packet) {
		if strings.HasPrefix(m.TopicName, "$SYS/") {
			return // The broker talks about itself.
		}
		b.mu.Lock()
		defer b.mu.Unlock()
		b.messages = append(b.messages, m)
	}))
	require.NoError(t, b.server.Serve())
	b.close = sync.OnceFunc(func() { _ = b.server.Close() })
	t.Cleanup(b.close)
	return b
}

// door lets clients in to the broker. The one that the broker library has forgets a
// client that comes while it closes, and then waits for it forever.
type door struct {
	net.Listener

	mu     sync.Mutex
	closed bool
	inside []net.Conn
	busy   sync.WaitGroup
}

func (d *door) Init(*slog.Logger) error { return nil }
func (d *door) ID() string              { return "test" }
func (d *door) Protocol() string        { return "tcp" }
func (d *door) Address() string         { return d.Addr().String() }

func (d *door) Serve(establish listeners.EstablishFn) {
	for {
		conn, err := d.Accept()
		if err != nil {
			return
		}
		d.mu.Lock()
		if d.closed {
			_ = conn.Close()
		} else {
			d.inside = append(d.inside, conn)
			d.busy.Go(func() { _ = establish(d.ID(), conn) })
		}
		d.mu.Unlock()
	}
}

// Close cuts all connections, as when a broker crashes.
func (d *door) Close(listeners.CloseFn) {
	d.mu.Lock()
	d.closed = true
	_ = d.Listener.Close()
	for _, conn := range d.inside {
		_ = conn.Close()
	}
	d.mu.Unlock()
	d.busy.Wait()
}

func (b *broker) received() []packets.Packet {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]packets.Packet(nil), b.messages...)
}

// texts returns the texts of the events that arrived.
func (b *broker) texts(t *testing.T) (texts []string) {
	t.Helper()
	for _, m := range b.received() {
		if strings.HasSuffix(m.TopicName, "/event") {
			var e eventJSON
			require.NoError(t, json.Unmarshal(m.Payload, &e))
			texts = append(texts, e.Text)
		}
	}
	return texts
}

// logged collects the log of the plugin.
type logged struct {
	mu   sync.Mutex
	text bytes.Buffer
}

func (l *logged) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text.Write(p)
}

func (l *logged) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text.String()
}

func (l *logged) eventually(t *testing.T, part string) {
	t.Helper()
	require.Eventually(t, func() bool { return strings.Contains(l.String(), part) }, patience, often, part)
}

// connecting returns a started plugin for a broker, and its log. Everything it waits for
// is short.
func connecting(t *testing.T, config map[string]any) (*plugintest.Host, *logged) {
	t.Helper()
	log, before := &logged{}, slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(log, nil)))
	oldBackoff, oldStart, oldDrain := backoff, startWait, drainWait
	waits.Store(0)
	backoff = func(int) time.Duration { waits.Add(1); return 10 * time.Millisecond }
	startWait, drainWait = 500*time.Millisecond, 500*time.Millisecond
	// The first cleanup runs last, when the plugin is gone.
	t.Cleanup(func() {
		slog.SetDefault(before)
		backoff, startWait, drainWait = oldBackoff, oldStart, oldDrain
	})
	host := plugintest.New(t, plugin())
	require.NoError(t, host.Initialize(map[string]any{"devices": 6, "mqtt": config}))
	require.NoError(t, host.Start())
	return host, log
}

func produce(t *testing.T, host *plugintest.Host, from, to uint64) (texts []string) {
	t.Helper()
	for i := from; i < to; i++ {
		records, err := host.Produce(i)
		require.NoError(t, err)
		for _, log := range logsOf(t, records) {
			texts = append(texts, textOf(log))
		}
	}
	return texts
}

// What the messages of a device look like, with both of its alarms.
func TestMessages(t *testing.T) {
	d := newFleet(1, 1, time.Minute).devices[0]
	d.firmware, d.charge, d.temperature, d.power, d.selfTestPassed = "3.1.0", 20, 31.24, powerBattery, true
	d.connection.on, d.calibration.on, d.fault.on = true, false, true
	r, _ := d.report()
	d.connection.on = false
	gone, _ := d.report()

	const device = `"device": {"id": "infusion-pump-001", "type": {"name": "MDC_DEV_PUMP_INFUS_MDS", "code": 69985},
		"manufacturer": "Example Medical Devices", "model": "Example Infusion Pump", "firmware": "3.1.0"}`
	const start = `{"time": "2024-01-15T09:30:00Z", ` + device
	want := []struct {
		topic   string
		qos     byte
		payload string
	}{
		{"state", 0, start + `, "status": "operating", "power": "onBattery", "battery_percent": 20, "temperature_celsius": 31.2,
			"self_test_passed": true, "calibration_due": false, "alarms": [
			{"name": "MDC_EVT_FLUID_LINE_OCCL", "code": 196940}, {"name": "MDC_EVT_BATT_LO", "code": 196802}]}`},
		{"event", 1, start + `, "event": "connected", "text": "infusion-pump-001 connected", "severity": "INFO",
			"term": {"name": "MDC_EVT_STAT_CONN", "code": 202860}}`},
		{"event", 1, start + `, "event": "self_test", "text": "infusion-pump-001 self-test passed", "severity": "INFO"}`},
		{"event", 1, start + `, "event": "alarm", "text": "infusion-pump-001 alarm start: occlusion", "severity": "ERROR",
			"term": {"name": "MDC_EVT_FLUID_LINE_OCCL", "code": 196940}, "phase": "start", "state": "active", "priority": "PH"}`},
		{"event", 1, start + `, "event": "alarm", "text": "infusion-pump-001 alarm start: low battery", "severity": "WARN",
			"term": {"name": "MDC_EVT_BATT_LO", "code": 196802}, "phase": "start", "state": "active", "priority": "PM"}`},
		{"state", 0, start + `, "status": "disconnected"}`},
		{"event", 1, start + `, "event": "disconnected", "text": "infusion-pump-001 disconnected", "severity": "WARN",
			"term": {"name": "MDC_EVT_STAT_DISCONN", "code": 202864}}`},
	}
	got := messages("ward", time.Date(2024, 1, 15, 9, 30, 0, 0, time.UTC), []report{r, gone})
	require.Len(t, got, len(want))
	for i, m := range got {
		require.Equal(t, "ward/infusion-pump-001/"+want[i].topic, m.topic)
		require.Equal(t, want[i].qos, m.qos)
		require.JSONEq(t, want[i].payload, string(m.payload))
	}
}

// What arrives at the broker is what the records say, message for message.
func TestDelivery(t *testing.T) {
	b := startBroker(t, nil)
	host, log := connecting(t, map[string]any{"url": "mqtt://" + b.address, "topic": "ward/devices"})
	var texts []string
	for i := range uint64(300) {
		texts = append(texts, produce(t, host, i, i+1)...)
		require.Eventually(t, func() bool { return len(b.texts(t)) == len(texts) }, patience, time.Millisecond)
	}
	require.NoError(t, host.Stop())
	require.Greater(t, len(texts), 12)
	require.Equal(t, texts, b.texts(t))

	f := newFleet(host.Seed, 6, time.Minute)
	var want, got []string
	for i := range uint64(300) {
		reports, err := f.tick(t.Context(), i)
		require.NoError(t, err)
		for _, m := range messages("ward/devices", plugintest.Epoch.Add(time.Duration(i)*time.Second), reports) { // #nosec G115 -- small
			want = append(want, m.topic+" "+string(m.payload))
		}
	}
	for _, m := range b.received() {
		require.False(t, m.FixedHeader.Retain)
		got = append(got, m.TopicName+" "+string(m.Payload))
	}
	require.Equal(t, want, got)
	require.NotContains(t, log.String(), "WARN")
}

func TestTLSAndPassword(t *testing.T) {
	certificate, ca := selfSigned(t)
	b := startBroker(t, &tls.Config{Certificates: []tls.Certificate{certificate}, MinVersion: tls.VersionTLS12})
	password := func(text string) string {
		path := filepath.Join(t.TempDir(), "password")
		require.NoError(t, os.WriteFile(path, []byte(text), 0o600))
		return path
	}
	config := func(file string) map[string]any {
		return map[string]any{"url": "mqtts://" + b.address, "username": "blitz", "password_file": file, "ca_file": ca}
	}
	t.Run("right", func(t *testing.T) {
		host, log := connecting(t, config(password("hunter2\n")))
		texts := produce(t, host, 0, 1)
		require.NoError(t, host.Stop())
		require.NotEmpty(t, texts)
		require.Equal(t, texts, b.texts(t))
		require.NotContains(t, log.String(), "hunter2")
	})
	t.Run("wrong", func(t *testing.T) {
		host, log := connecting(t, config(password("hunter3")))
		log.eventually(t, "cannot connect to the MQTT broker, trying again")
		require.NotEmpty(t, produce(t, host, 0, 1), "Blitz goes on")
		require.NoError(t, host.Stop())
		require.NotContains(t, log.String(), "hunter3")
	})
	t.Run("unknown certificate", func(t *testing.T) {
		c := config(password("hunter2"))
		delete(c, "ca_file")
		_, log := connecting(t, c)
		log.eventually(t, "certificate")
	})
	t.Run("another authority", func(t *testing.T) {
		c := config(password("hunter2"))
		_, c["ca_file"] = selfSigned(t)
		_, log := connecting(t, c)
		log.eventually(t, "certificate")
	})
	t.Run("not encrypted", func(t *testing.T) {
		c := config(password("hunter2"))
		c["url"] = "mqtt://" + b.address
		delete(c, "ca_file")
		_, log := connecting(t, c)
		log.eventually(t, "sent without encryption")
		require.NotContains(t, log.String(), "hunter2")
	})
}

// gate is an address that the test keeps while brokers behind it come and go. The port of
// a broker that is gone could go to another program. Without a broker, the gate hangs up.
type gate struct {
	address string
	broker  atomic.Pointer[broker]
}

func startGate(t *testing.T) *gate {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = l.Close() })
	g := &gate{address: l.Addr().String()}
	go func() {
		for {
			client, err := l.Accept()
			if err != nil {
				return
			}
			go g.pass(client)
		}
	}()
	return g
}

func (g *gate) pass(client net.Conn) {
	defer func() { _ = client.Close() }()
	b := g.broker.Load()
	if b == nil {
		return
	}
	inside, err := net.Dial("tcp", b.address)
	if err != nil {
		return
	}
	defer func() { _ = inside.Close() }()
	go func() {
		_, _ = io.Copy(inside, client)
		_ = inside.Close()
	}()
	_, _ = io.Copy(client, inside)
}

// The broker is not there yet when Blitz starts, and it goes away in the middle.
func TestBrokerComesAndGoes(t *testing.T) {
	g := startGate(t)
	host, log := connecting(t, map[string]any{"url": "mqtt://" + g.address})
	require.Contains(t, log.String(), "starting without the MQTT broker")
	require.NotEmpty(t, produce(t, host, 0, 5))

	next := uint64(5)
	arrives := func(b *broker) {
		require.Eventually(t, func() bool {
			produce(t, host, next, next+1)
			next++
			return len(b.received()) > 0
		}, patience, often)
	}
	first := startBroker(t, nil)
	g.broker.Store(first)
	arrives(first)
	log.eventually(t, "messages for the MQTT broker were lost")
	require.Contains(t, log.String(), autopaho.ConnectionDownError.Error())

	g.broker.Store(nil)
	first.close()
	log.eventually(t, "lost the connection to the MQTT broker")
	produce(t, host, next, next+20)
	next += 20
	second := startBroker(t, nil)
	g.broker.Store(second)
	arrives(second)
	require.NoError(t, host.Stop())
}

// A broker that takes a message and never confirms it must not hold up ticks, nor the
// end of Blitz.
func TestBrokerThatHangs(t *testing.T) {
	b := startBroker(t, nil)
	release := make(chan struct{})
	require.NoError(t, b.server.AddHook(&hanging{release: release}, nil))
	defer close(release)
	host, log := connecting(t, map[string]any{"url": "mqtt://" + b.address})
	require.NotEmpty(t, produce(t, host, 0, 3*queuedTicks))
	require.NoError(t, host.Stop())
	require.Contains(t, log.String(), "messages for the MQTT broker were lost")
	produce(t, host, 100, 101) // A tick after Stop does no harm.
}

// A tick may still be under way when Blitz stops the plugin.
func TestSendAfterStop(t *testing.T) {
	b := startBroker(t, nil)
	c := &mqttConfig{URL: "mqtt://" + b.address}
	require.NoError(t, c.check())
	p, err := newPublisher(t.Context(), c)
	require.NoError(t, err)
	require.NoError(t, p.stop(t.Context()))
	require.NotPanics(t, func() { p.send([]message{{topic: "late"}}) })
	require.Empty(t, b.received())
}

type hanging struct {
	mqtt.HookBase
	release <-chan struct{}
}

func (h *hanging) Provides(b byte) bool { return b == mqtt.OnPublish }

func (h *hanging) OnPublish(_ *mqtt.Client, p packets.Packet) (packets.Packet, error) {
	<-h.release
	return p, nil
}

// Something that accepts connections and closes them must not cause a busy loop.
func TestBrokerThatHangsUp(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer func() { _ = listener.Close() }()
	var mu sync.Mutex
	attempts := 0
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			attempts++
			mu.Unlock()
			// The answer to a CONNECT: accepted.
			_, _ = io.ReadFull(conn, make([]byte, 10))
			_, _ = conn.Write([]byte{0x20, 3, 0, 0, 0})
			_ = conn.Close()
		}
	}()
	_, log := connecting(t, map[string]any{"url": "mqtt://" + listener.Addr().String()})
	log.eventually(t, "lost the connection to the MQTT broker")
	require.Eventually(t, func() bool { mu.Lock(); defer mu.Unlock(); return attempts > 3 }, patience, often)
	mu.Lock()
	defer mu.Unlock()
	require.GreaterOrEqual(t, waits.Load(), int64(attempts-1), "it waits before each attempt but the first")
}

func selfSigned(t *testing.T) (certificate tls.Certificate, file string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true,
		IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	require.NoError(t, err)
	file = filepath.Join(t.TempDir(), "ca.pem")
	require.NoError(t, os.WriteFile(file, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600))
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, file
}
