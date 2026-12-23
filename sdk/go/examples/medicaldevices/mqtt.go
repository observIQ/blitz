package main

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"log/slog"
	"net"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/eclipse/paho.golang/autopaho"
	"github.com/eclipse/paho.golang/paho"
	"github.com/observiq/blitz/sdk/go/blitzplugin"
)

// mqttConfig is the setting mqtt.
type mqttConfig struct {
	URL          string `json:"url"`
	Topic        string `json:"topic"`
	Username     string `json:"username"`
	PasswordFile string `json:"password_file"`
	CAFile       string `json:"ca_file"`

	server   *url.URL
	password []byte
	tls      *tls.Config
}

// check finds mistakes in the configuration while Blitz starts, and reads the files.
// Its errors never quote the URL or a file, because either may hold a password.
func (c *mqttConfig) check() error {
	server, err := url.Parse(c.URL)
	if err != nil || server.Hostname() == "" || server.Scheme != "mqtt" && server.Scheme != "mqtts" {
		return blitzplugin.ConfigErrorf("mqtt.url has to be a URL such as mqtts://broker.example.com:8883")
	}
	if server.User != nil {
		return blitzplugin.ConfigErrorf("mqtt.url must not have a user or password, use mqtt.username and mqtt.password_file")
	}
	if strings.Trim(server.Path, "/") != "" || server.RawQuery != "" {
		return blitzplugin.ConfigErrorf("mqtt.url must end after the port, and the topic belongs in mqtt.topic")
	}
	if c.Topic == "" {
		c.Topic = "medical-devices"
	}
	if strings.ContainsAny(c.Topic, "+#\x00") {
		return blitzplugin.ConfigErrorf("mqtt.topic must not have the wildcards + and #")
	}
	port := server.Port()
	if port == "" {
		port = map[string]string{"mqtt": "1883", "mqtts": "8883"}[server.Scheme]
	}
	c.server = &url.URL{Scheme: server.Scheme, Host: net.JoinHostPort(server.Hostname(), port)}

	if c.PasswordFile != "" {
		password, err := os.ReadFile(c.PasswordFile)
		if err != nil {
			return blitzplugin.ConfigErrorf("mqtt.password_file: %w", err)
		}
		c.password = []byte(strings.TrimRight(string(password), "\r\n"))
		if server.Scheme == "mqtt" {
			slog.Warn("the password for the MQTT broker is sent without encryption, use an mqtts URL")
		}
	}
	c.tls = &tls.Config{MinVersion: tls.VersionTLS12}
	if c.CAFile != "" {
		if server.Scheme == "mqtt" {
			return blitzplugin.ConfigErrorf("mqtt.ca_file needs an mqtts URL")
		}
		certificates, err := os.ReadFile(c.CAFile)
		if err != nil {
			return blitzplugin.ConfigErrorf("mqtt.ca_file: %w", err)
		}
		c.tls.RootCAs = x509.NewCertPool()
		if !c.tls.RootCAs.AppendCertsFromPEM(certificates) {
			return blitzplugin.ConfigErrorf("mqtt.ca_file has no certificate in PEM format")
		}
	}
	return nil
}

const queuedTicks = 10 // how many ticks may wait for a slow broker

// How long to wait for the broker. These are variables so that tests can shorten them.
var (
	startWait = 3 * time.Second // for the first connection
	drainWait = 5 * time.Second // for the last messages, half of what Blitz gives Stop
	// backoff is the wait before each attempt to connect.
	backoff = autopaho.NewExponentialBackoff(time.Second, time.Minute, 2*time.Second, 2)
)

// publisher sends messages in the background. A broker that is slow or down costs
// messages, and never time in a tick.
type publisher struct {
	connection *autopaho.ConnectionManager
	ctx        context.Context // of everything it sends
	cancel     context.CancelFunc
	done       chan struct{} // closed once the queue is empty for good
	lost       atomic.Int64  // messages, since the last time one arrived

	mu     sync.Mutex // guards the end of queue
	queue  chan []message
	closed bool
}

// newPublisher starts to connect, and goes on trying until stop. It only waits a moment
// for the first connection, because Blitz should run without a broker too.
func newPublisher(ctx context.Context, c *mqttConfig) (*publisher, error) {
	first := true
	config := autopaho.ClientConfig{
		ServerUrls:                    []*url.URL{c.server},
		TlsCfg:                        c.tls,
		KeepAlive:                     30,
		CleanStartOnInitialConnection: true,
		ConnectUsername:               c.Username,
		ConnectPassword:               c.password,
		ReconnectBackoff: func(attempt int) time.Duration {
			if first {
				first = false
				return 0
			}
			// The library counts from 0 after each connection. Waiting then too avoids a
			// busy loop with a broker that accepts connections and closes them at once.
			return backoff(max(1, attempt))
		},
		OnConnectionUp: func(*autopaho.ConnectionManager, *paho.Connack) {
			slog.Info("connected to the MQTT broker", "broker", c.server.Host)
		},
		OnConnectionDown: func() bool {
			slog.Warn("lost the connection to the MQTT broker, connecting again", "broker", c.server.Host)
			return true
		},
		OnConnectError: func(err error) {
			slog.Warn("cannot connect to the MQTT broker, trying again", "broker", c.server.Host, "error", err)
		},
		// Two clients with the same ID would push each other out.
		ClientConfig: paho.ClientConfig{ClientID: "blitz-" + rand.Text()[:12]},
	}
	// The context of the call to Start ends with the call, so the work needs its own.
	p := &publisher{queue: make(chan []message, queuedTicks), done: make(chan struct{})}
	p.ctx, p.cancel = context.WithCancel(context.Background())
	var err error
	if p.connection, err = autopaho.NewConnection(p.ctx, config); err != nil {
		p.cancel() // Safety net: it only fails without a URL.
		return nil, err
	}
	go p.run()

	waiting, cancel := context.WithTimeout(ctx, startWait)
	defer cancel()
	if err := p.connection.AwaitConnection(waiting); err != nil {
		slog.Warn("starting without the MQTT broker")
	}
	return p, nil
}

// send queues the messages of a tick, or drops them if the queue is full.
func (p *publisher) send(tick []message) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return
	}
	select {
	case p.queue <- tick:
	default:
		p.lost.Add(int64(len(tick)))
	}
}

func (p *publisher) run() {
	defer close(p.done)
	var reason error // why the last message was lost, or nil if the queue was full
	for tick := range p.queue {
		for _, m := range tick {
			// Without a connection this fails at once. The message is lost then, because
			// old states are of no use once the broker is back.
			_, err := p.connection.Publish(p.ctx, &paho.Publish{
				Topic: m.topic, Payload: m.payload, QoS: m.qos,
				Properties: &paho.PublishProperties{ContentType: "application/json"},
			})
			if err != nil {
				reason = err
				p.lost.Add(1)
			} else {
				p.reportLost(reason)
				reason = nil
			}
		}
	}
	p.reportLost(reason)
}

func (p *publisher) reportLost(reason error) {
	if lost := p.lost.Swap(0); lost > 0 {
		slog.Warn("messages for the MQTT broker were lost", "messages", lost, "reason", reason)
	}
}

// stop sends what is queued and disconnects.
func (p *publisher) stop(ctx context.Context) error {
	p.mu.Lock()
	p.closed = true
	close(p.queue)
	p.mu.Unlock()

	draining, cancel := context.WithTimeout(ctx, drainWait)
	defer cancel()
	select {
	case <-p.done:
	case <-draining.Done():
	}
	err := p.connection.Disconnect(ctx)
	p.cancel() // This ends a call that still waits for the broker.
	select {
	case <-p.done:
		return err
	case <-ctx.Done():
		return ctx.Err() // Safety net: cancel ends the work above at once.
	}
}
