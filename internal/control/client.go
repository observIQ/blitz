package control

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"go.uber.org/zap"

	"github.com/observiq/blitz/internal/config"
)

// The ways in which a request of a Client can fail, next to mistakes in the
// configuration.
var (
	// ErrUnreachable means that no Blitz has answered.
	ErrUnreachable = errors.New("cannot reach blitz")
	// ErrRefused means that Blitz has answered, and does not do it. Nothing has changed.
	ErrRefused = errors.New("blitz refused")
)

const (
	clientTimeout = writeTimeout + 5*time.Second
	maxAnswer     = 16 << 20
)

// Client sends requests to a running Blitz.
type Client struct {
	http  *http.Client
	base  string
	token string
	where string
}

// NewClient returns a client for the controller that cfg describes. Without a directory
// for the socket, the error is ErrUnreachable.
func NewClient(ctx context.Context, cfg config.Control, logger *zap.Logger) (*Client, error) {
	if err := cfg.ValidateAddress(); err != nil {
		return nil, err
	}
	transport := &http.Transport{ // Without a proxy, which would see the token.
		DisableKeepAlives:   true,
		TLSHandshakeTimeout: headerTimeout,
	}
	c := &Client{http: &http.Client{
		Transport: transport,
		Timeout:   clientTimeout,
		// The token is for the configured address alone.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
	var dialer net.Dialer
	if cfg.Transport == config.ControlTransportSocket {
		path, err := SocketPath(cfg)
		if err != nil {
			return nil, err
		}
		if err := checkClient(cfg, path, os.Geteuid()); err != nil {
			return nil, err
		}
		c.base, c.where = "http://blitz", path
		transport.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, "unix", path)
		}
		return c, nil
	}

	var err error
	if c.token, err = readToken(cfg, logger); err != nil {
		return nil, err
	}
	c.base = cfg.Transport + "://" + cfg.Address
	c.where = c.base
	if cfg.Transport == config.ControlTransportHTTPS {
		transport.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
		if cfg.TLS.Certificate != "" {
			transport.TLSClientConfig.RootCAs, err = trusted(cfg.TLS.Certificate)
		}
		return c, err
	}
	host, port, err := net.SplitHostPort(cfg.Address)
	if err != nil {
		return nil, fmt.Errorf("control.address: %w", err) // Safety net: it was checked above.
	}
	ips, err := loopback(ctx, net.DefaultResolver, host)
	if err != nil {
		return nil, err
	}
	transport.DialContext = func(ctx context.Context, _, _ string) (conn net.Conn, err error) {
		for _, ip := range ips { // Not the name, as for the server.
			if conn, err = dialer.DialContext(ctx, "tcp", net.JoinHostPort(ip, port)); err == nil {
				return conn, nil
			}
		}
		return nil, err
	}
	return c, nil
}

// trusted returns the certificates that the system trusts and those of a PEM file.
func trusted(file string) (*x509.CertPool, error) {
	pool, err := x509.SystemCertPool()
	if err != nil {
		pool = x509.NewCertPool() // Safety net: the system has none.
	}
	pem, err := os.ReadFile(file) // #nosec G304 -- the user names the file
	if err != nil {
		return nil, fmt.Errorf("read control.tls.cert: %w", err)
	}
	if !pool.AppendCertsFromPEM(pem) {
		return nil, fmt.Errorf("control.tls.cert: %s has no PEM certificate", file)
	}
	return pool, nil
}

// Status asks for the state of the run.
func (c *Client) Status(ctx context.Context) (json.RawMessage, error) {
	return c.send(ctx, http.MethodGet, pathStatus, nil)
}

// Change asks for changes of the load, such as {"generators[0]": {"workers": 4}}.
func (c *Client) Change(ctx context.Context, changes map[string]map[string]any) (json.RawMessage, error) {
	body, err := json.Marshal(changes)
	if err != nil {
		return nil, err // Safety net: the values are numbers and text.
	}
	return c.send(ctx, http.MethodPost, pathLoad, body)
}

// Restart asks to start all counts over.
func (c *Client) Restart(ctx context.Context) (json.RawMessage, error) {
	return c.send(ctx, http.MethodPost, pathRestart, nil)
}

// Reload asks to take over the load of the configuration.
func (c *Client) Reload(ctx context.Context) (json.RawMessage, error) {
	return c.send(ctx, http.MethodPost, pathReload, nil)
}

func (c *Client) send(ctx context.Context, method, path string, body []byte) (json.RawMessage, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("control.address: %w", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w at %s: %w", ErrUnreachable, c.where, err)
	}
	defer func() { _ = resp.Body.Close() }()
	answer, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer))
	if err != nil {
		return nil, fmt.Errorf("%w at %s: %w", ErrUnreachable, c.where, err)
	}
	if !json.Valid(answer) {
		return nil, fmt.Errorf("%w: what answers at %s is something else", ErrUnreachable, c.where)
	}
	if resp.StatusCode == http.StatusOK {
		return json.RawMessage(c.withoutToken(string(answer))), nil
	}
	var why answerError
	if json.Unmarshal(answer, &why) != nil || why.Error == "" {
		return nil, fmt.Errorf("%w: what answers at %s is something else", ErrUnreachable, c.where)
	}
	return nil, fmt.Errorf("%w: %s", ErrRefused, c.withoutToken(why.Error))
}

// withoutToken removes the token from an answer, which can repeat it when something else
// than Blitz is at the address.
func (c *Client) withoutToken(text string) string {
	if c.token == "" {
		return text
	}
	escaped, _ := json.Marshal(c.token) // As it is inside JSON.
	return strings.NewReplacer(c.token, "[token]", string(escaped[1:len(escaped)-1]), "[token]").Replace(text)
}
