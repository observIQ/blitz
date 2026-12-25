package control

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	"github.com/observiq/blitz/internal/config"
)

const token = "do-not-log-this-token"

// writeFile returns the path of a new file that only the user can read.
func writeFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "file")
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	return path
}

// certificate returns the files of one for localhost and blitz.example.
func certificate(t *testing.T) config.ControlTLS {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "blitz"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		DNSNames: []string{"localhost", "blitz.example"}, IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	require.NoError(t, err)
	private, err := x509.MarshalPKCS8PrivateKey(key)
	require.NoError(t, err)
	return config.ControlTLS{
		Certificate: writeFile(t, string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))),
		PrivateKey:  writeFile(t, string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: private}))),
	}
}

func socketConfig(t *testing.T) config.Control {
	t.Helper()
	dir, err := os.MkdirTemp("", "ctl") // t.TempDir is too long for a socket on macOS.
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return config.Control{Enabled: true, Transport: "socket", Socket: filepath.Join(dir, "own", "c.sock")}
}

func httpConfig(t *testing.T) config.Control {
	t.Helper()
	return config.Control{Enabled: true, Transport: "http", Address: "127.0.0.1:0", TokenFile: writeFile(t, token+"\n")}
}

func httpsConfig(t *testing.T) config.Control {
	t.Helper()
	cfg := httpConfig(t)
	cfg.Transport, cfg.TLS = "https", certificate(t)
	return cfg
}

// serve runs a server for r, and returns cfg with the port that it has.
func serve(t *testing.T, r *run, cfg config.Control) (config.Control, *observer.ObservedLogs) {
	t.Helper()
	core, logs := observer.New(zap.DebugLevel)
	s, err := Listen(context.Background(), cfg, zap.New(core))
	require.NoError(t, err)
	t.Cleanup(s.Stop)
	if cfg.Transport != "socket" {
		host, _, err := net.SplitHostPort(cfg.Address)
		require.NoError(t, err)
		_, port, err := net.SplitHostPort(s.listener.Addr().String())
		require.NoError(t, err)
		cfg.Address = net.JoinHostPort(host, port)
	}
	s.Serve(r.Controller)
	return cfg, logs
}

func client(t *testing.T, cfg config.Control) *Client {
	t.Helper()
	c, err := NewClient(context.Background(), cfg, zap.NewNop())
	require.NoError(t, err)
	return c
}

func TestEveryTransportServesEveryRequest(t *testing.T) {
	localhost := httpsConfig(t)
	localhost.Address = "localhost:0"
	for name, cfg := range map[string]config.Control{
		"socket": socketConfig(t), "http": httpConfig(t), "https": httpsConfig(t), "https by name": localhost,
	} {
		t.Run(name, func(t *testing.T) {
			r := newRun()
			cfg, logs := serve(t, r, cfg)
			c := client(t, cfg)
			ctx := context.Background()

			answer, err := c.Status(ctx)
			require.NoError(t, err)
			var status Status
			require.NoError(t, json.Unmarshal(answer, &status))
			require.Equal(t, r.Status(), status)

			answer, err = c.Change(ctx, map[string]map[string]any{
				"generators[0]": {"rate": "10ms", "workers": 3}, "outputs[0]": {"workers": 2, "batchSize": 9}})
			require.NoError(t, err)
			require.Contains(t, string(answer), `"rate":"10ms"`)
			r.requireLoad(t, 3, 10*time.Millisecond, 2, 9)

			_, err = c.Restart(ctx)
			require.NoError(t, err)
			require.Equal(t, 1, r.restarts)

			r.file = map[string]Change{"generators[0]": ChangeGenerator(1, time.Minute)}
			_, err = c.Reload(ctx)
			require.NoError(t, err)
			r.requireLoad(t, 1, time.Minute, 2, 9)

			r.fileErr = errors.New("bad file")
			_, err = c.Reload(ctx)
			require.ErrorIs(t, err, ErrRefused)
			require.EqualError(t, err, "blitz refused: bad file")
			require.NotContains(t, fmt.Sprint(logs.All(), r.logs.All()), token)
		})
	}
}

// Something else at the address can repeat the request, and what the client returns goes
// to a terminal or a log.
func TestAnAnswerIsReturnedWithoutTheToken(t *testing.T) {
	status := http.StatusOK
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "got " + r.Header.Get("Authorization")})
	}))
	defer other.Close()
	cfg := httpConfig(t)
	cfg.Address = strings.TrimPrefix(other.URL, "http://")
	for _, secret := range []string{token, `a-"quoted"&<long>-token`} {
		cfg.TokenFile = writeFile(t, secret)
		status = http.StatusOK
		answer, err := client(t, cfg).Status(t.Context())
		require.NoError(t, err)
		require.JSONEq(t, `{"error": "got Bearer [token]"}`, string(answer))
		status = http.StatusBadRequest
		_, err = client(t, cfg).Status(t.Context())
		require.EqualError(t, err, "blitz refused: got Bearer [token]")
	}
}

// request sends one on a plain connection and returns the status code and the body.
func request(t *testing.T, cfg config.Control, method, path, body string, header map[string]string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(method, "http://"+cfg.Address+path, strings.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	for k, v := range header {
		if req.Header.Set(k, v); k == "Host" {
			req.Host = v
		}
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	answer, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Equal(t, "application/json", resp.Header.Get("Content-Type"))
	require.True(t, json.Valid(answer))
	return resp.StatusCode, string(answer)
}

func TestMalformedRequests(t *testing.T) {
	r := newRun()
	cfg, _ := serve(t, r, httpConfig(t))
	for _, tc := range []struct {
		method, path, body string
		code               int
		want               string
	}{
		{"GET", "/", "", 404, "no such request"},
		{"GET", "/v1/load", "", 405, "/v1/load needs POST"},
		{"POST", "/v1/status", "", 405, "/v1/status needs GET"},
		{"GET", "/v1/restart", "", 405, "needs POST"},
		{"POST", "/v1/load", "", 400, "must be JSON such as"},
		{"POST", "/v1/load", `[]`, 400, "must be JSON such as"},
		{"POST", "/v1/load", `{"generators[0]": {"workers": 3}} {}`, 400, "something after"},
		{"POST", "/v1/load", `{"generators[0]": {"workers": 3.5}}`, 400, "generators[0]: workers must be a whole number"},
		{"POST", "/v1/load", `{"generators[0]": {"workers": null}}`, 400, "generators[0]: workers must be a whole number"},
		{"POST", "/v1/load", `{"outputs[0]": {"batchSize": "3"}}`, 400, "outputs[0]: batchSize must be a whole number"},
		{"POST", "/v1/load", `{"generators[0]": {"rate": 10}}`, 400, `generators[0]: rate must be a duration such as \"10ms\"`},
		{"POST", "/v1/load", `{"generators[0]": {"rate": "10"}}`, 400, "must be a duration"},
		{"POST", "/v1/load", `{"generators[0]": {"workers": 3, "format": "x"}}`, 409, `generators[0]: \"format\" cannot change while Blitz runs, only workers, rate and batchSize can`},
		{"POST", "/v1/load", `{"generators[0]": null}`, 409, "names no setting"},
		{"POST", "/v1/load", `{}`, 409, "names no entry"},
		{"POST", "/v1/load", `{"` + strings.Repeat("x", maxBody) + `": {}}`, 413, "larger than 65536 bytes"},
	} {
		code, answer := request(t, cfg, tc.method, tc.path, tc.body, nil)
		require.Equal(t, tc.code, code, "%s %s %.50s", tc.method, tc.path, tc.body)
		require.Contains(t, answer, tc.want)
	}
	code, _ := request(t, cfg, "POST", "/v1/load", `{"generators[0]": {"workers": 3}}`, map[string]string{"Content-Type": "text/plain"})
	require.Equal(t, 415, code)
	r.requireLoad(t, 2, time.Second, 1, 100)

	conn, err := net.Dial("tcp", cfg.Address)
	require.NoError(t, err)
	_, err = fmt.Fprintf(conn, "POST /v1/load HTTP/1.1\r\nHost: localhost\r\nAuthorization: Bearer %s\r\nContent-Type: application/json\r\nContent-Length: 100\r\n\r\n{", token)
	require.NoError(t, err)
	require.NoError(t, conn.(*net.TCPConn).CloseWrite())
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	require.NoError(t, err)
	require.Equal(t, 400, resp.StatusCode)
	require.NoError(t, resp.Body.Close())
}

func TestWhoMayAsk(t *testing.T) {
	r := newRun()
	named := httpConfig(t)
	named.Address = "localhost:0"
	plain, logs := serve(t, r, named)
	for _, tc := range []struct {
		header map[string]string
		code   int
	}{
		{nil, 200},
		{map[string]string{"Authorization": ""}, 401},
		{map[string]string{"Authorization": "Bearer"}, 401},
		{map[string]string{"Authorization": "Bearer " + token + "x"}, 401},
		{map[string]string{"Authorization": "Bearer " + token[1:]}, 401},
		{map[string]string{"Authorization": "Basic " + token}, 401},
		{map[string]string{"Authorization": "bearer " + token}, 200},
		{map[string]string{"Host": "evil.example"}, 403},
		{map[string]string{"Host": "blitz.example"}, 403},
		{map[string]string{"Host": "LOCALHOST.:1"}, 200},
		{map[string]string{"Host": "[::1]:80"}, 200},
		{map[string]string{"Host": ":80"}, 403},
		{map[string]string{"Origin": "http://" + plain.Address}, 403},
		{map[string]string{"Origin": "null"}, 403},
		{map[string]string{"Sec-Fetch-Site": "cross-site"}, 403},
		{map[string]string{"Sec-Fetch-Site": "same-origin"}, 403},
		{map[string]string{"Sec-Fetch-Site": "none"}, 200},
	} {
		code, answer := request(t, plain, "GET", "/v1/status", "", tc.header)
		require.Equal(t, tc.code, code, "%v", tc.header)
		require.NotContains(t, answer, token)
	}
	refused := logs.FilterMessage("Refused a request to the controller")
	require.Equal(t, 1, refused.Len(), "the log is sampled")
	require.NotContains(t, fmt.Sprint(logs.All()), token[1:])

	// A request without the token does not get as far as its body.
	code, _ := request(t, plain, "POST", "/v1/restart", "", map[string]string{"Authorization": "Bearer wrong"})
	require.Equal(t, 401, code)
	require.Zero(t, r.restarts)
}

func TestHostOfTheCertificate(t *testing.T) {
	pair, err := tls.LoadX509KeyPair(func() (string, string) { c := certificate(t); return c.Certificate, c.PrivateKey }())
	require.NoError(t, err)
	g := newGuard(nil, token, "blitz.internal", pair.Leaf, zap.NewNop())
	for host, want := range map[string]bool{
		"blitz.example:443": true, "blitz.internal": true, "10.0.0.1:443": true, "localhost": true, "evil.example": false, "": false,
	} {
		require.Equal(t, want, g.allowedHost(host), host)
	}
}

func TestToken(t *testing.T) {
	read := func(cfg config.Control) (string, error) { return readToken(cfg, zap.NewNop()) }
	t.Setenv(config.ControlTokenEnv, "")
	_, err := read(config.Control{})
	require.ErrorContains(t, err, "need a token, from the file control.tokenFile or the environment variable BLITZ_CONTROL_TOKEN")
	t.Setenv(config.ControlTokenEnv, token+" \n")
	got, err := read(config.Control{})
	require.NoError(t, err)
	require.Equal(t, token, got)
	got, err = read(config.Control{TokenFile: writeFile(t, "0123456789abcdef")})
	require.NoError(t, err)
	require.Equal(t, "0123456789abcdef", got, "the file comes first")
	for content, want := range map[string]string{
		"\n": "is empty", "0123456789abcde": "must have at least 16 characters",
		"secret with some spaces": "can only have visible ASCII characters", "secret-with-an-ümlaut": "can only have visible ASCII characters",
	} {
		_, err := read(config.Control{TokenFile: writeFile(t, content)})
		require.ErrorContains(t, err, want)
		require.NotContains(t, err.Error(), "secret")
	}
	_, err = read(config.Control{TokenFile: filepath.Join(t.TempDir(), "none")})
	require.ErrorIs(t, err, os.ErrNotExist)
}

type names map[string][]net.IPAddr

func (n names) LookupIPAddr(_ context.Context, host string) ([]net.IPAddr, error) {
	if ips, ok := n[host]; ok {
		return ips, nil
	}
	return nil, errors.New("no such host")
}

func TestPlainHTTPStaysOnThisMachine(t *testing.T) {
	local, away := net.IPAddr{IP: net.IPv4(127, 0, 0, 1)}, net.IPAddr{IP: net.IPv4(192, 0, 2, 1)}
	r := names{"local": {local, {IP: net.IPv6loopback}}, "away": {away}, "both": {local, away}, "nowhere": {}}
	ips, err := loopback(context.Background(), r, "local")
	require.NoError(t, err)
	require.Equal(t, []string{"127.0.0.1", "::1"}, ips)
	for _, host := range []string{"away", "both"} {
		_, err := loopback(context.Background(), r, host)
		require.EqualError(t, err, "control.transport http is only for this machine, but "+host+" is 192.0.2.1. Use https, or a loopback address such as 127.0.0.1")
	}
	_, err = loopback(context.Background(), r, "nowhere")
	require.Error(t, err)
	_, err = loopback(context.Background(), r, "unknown")
	require.Error(t, err)

	for _, address := range []string{"0.0.0.0:0", "[::]:0", "192.0.2.1:0"} {
		cfg := httpConfig(t)
		cfg.Address = address
		_, err := Listen(context.Background(), cfg, zap.NewNop())
		require.ErrorContains(t, err, "control.transport http is only for this machine", address)
		_, err = NewClient(context.Background(), cfg, zap.NewNop())
		require.ErrorContains(t, err, "control.transport http is only for this machine", "the token stays here")
	}
}

func TestListenFails(t *testing.T) {
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer func() { _ = taken.Close() }()
	for want, change := range map[string]func(c *config.Control){
		"load control.tls":       func(c *config.Control) { c.TLS.Certificate = c.TokenFile },
		"read control.tokenFile": func(c *config.Control) { c.TokenFile = "none" },
		"in use":                 func(c *config.Control) { c.Address = taken.Addr().String() },
	} {
		cfg := httpsConfig(t)
		change(&cfg)
		_, err := Listen(context.Background(), cfg, zap.NewNop())
		if want == "in use" {
			require.Error(t, err) // Each system has its own words.
			continue
		}
		require.ErrorContains(t, err, want)
		require.NotContains(t, err.Error(), token)
	}
}

func TestConnectionsAreLimited(t *testing.T) {
	cfg, _ := serve(t, newRun(), httpConfig(t))
	var idle []net.Conn
	for range maxConnections {
		conn, err := net.Dial("tcp", cfg.Address)
		require.NoError(t, err)
		defer func() { _ = conn.Close() }()
		idle = append(idle, conn)
	}
	c := client(t, cfg)
	c.http.Timeout = 100 * time.Millisecond
	_, err := c.Status(context.Background())
	require.ErrorIs(t, err, ErrUnreachable)
	require.NoError(t, idle[0].Close())
	c.http.Timeout = 10 * time.Second
	_, err = c.Status(context.Background())
	require.NoError(t, err)
}

func TestLimits(t *testing.T) {
	core, _ := observer.New(zap.InfoLevel)
	s, err := Listen(context.Background(), httpConfig(t), zap.New(core))
	require.NoError(t, err)
	s.Serve(newRun().Controller)
	defer s.Stop()
	require.Equal(t, 5*time.Second, s.http.ReadHeaderTimeout)
	require.Equal(t, 10*time.Second, s.http.ReadTimeout)
	require.Equal(t, 30*time.Second, s.http.WriteTimeout)
}

// TestTheHeaderIsLimited sends a request line and headers of 8 KiB, and one byte more.
func TestTheHeaderIsLimited(t *testing.T) {
	cfg, _ := serve(t, newRun(), httpConfig(t))
	for size, tooLarge := range map[int]bool{8 << 10: false, 8<<10 + 1: true} {
		conn, err := net.Dial("tcp", cfg.Address)
		require.NoError(t, err)
		defer func() { _ = conn.Close() }()
		begin, end := "GET / HTTP/1.1\r\nHost: x\r\nX: ", "\r\n\r\n"
		_, _ = io.WriteString(conn, begin+strings.Repeat("x", size-len(begin)-len(end))+end)
		answer, err := bufio.NewReader(conn).ReadString('\n')
		require.NoError(t, err)
		require.Equal(t, tooLarge, strings.Contains(answer, " 431 "), "%d bytes: %s", size, answer)
	}
}

func TestStop(t *testing.T) {
	cfg := httpConfig(t)
	s, err := Listen(context.Background(), cfg, zap.NewNop())
	require.NoError(t, err)
	s.Stop() // Without Serve, as after a failed start.
	cfg.Address = s.listener.Addr().String()
	_, err = client(t, cfg).Status(context.Background())
	require.ErrorIs(t, err, ErrUnreachable)

	socket := socketConfig(t)
	s, err = Listen(context.Background(), socket, zap.NewNop())
	require.NoError(t, err)
	s.Serve(newRun().Controller)
	s.Stop()
	s.Stop()
	require.NoFileExists(t, socket.Socket)
	_, err = client(t, socket).Status(context.Background())
	require.ErrorIs(t, err, ErrUnreachable)
	require.ErrorContains(t, err, socket.Socket)
}

// TestStopDoesNotWaitForever pins that a client that sends slowly cannot hold the end of
// a run.
func TestStopDoesNotWaitForever(t *testing.T) {
	defer func(d time.Duration) { stopTimeout = d }(stopTimeout)
	stopTimeout = 10 * time.Millisecond
	s, err := Listen(context.Background(), httpConfig(t), zap.NewNop())
	require.NoError(t, err)
	s.Serve(newRun().Controller)
	conn, err := net.Dial("tcp", s.listener.Addr().String())
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()
	_, err = fmt.Fprintf(conn, "POST /v1/load HTTP/1.1\r\nHost: localhost\r\nAuthorization: Bearer %s\r\n"+
		"Content-Type: application/json\r\nExpect: 100-continue\r\nContent-Length: 100\r\n\r\n", token)
	require.NoError(t, err)
	_, err = conn.Read(make([]byte, 1)) // It now waits for the body.
	require.NoError(t, err)
	before := time.Now()
	s.Stop()
	require.Less(t, time.Since(before), readTimeout/2)
}

func TestServeSaysWhyItEnds(t *testing.T) {
	core, logs := observer.New(zap.InfoLevel)
	s, err := Listen(context.Background(), httpConfig(t), zap.New(core))
	require.NoError(t, err)
	require.NoError(t, s.listener.Close())
	s.Serve(newRun().Controller)
	defer s.Stop()
	require.Eventually(t, func() bool { return logs.FilterMessage("The controller has failed").Len() == 1 }, 5*time.Second, time.Millisecond)
}

// leaveSocket leaves a socket at path on which nobody answers, as a crash does.
func leaveSocket(t *testing.T, path string) {
	t.Helper()
	require.NoError(t, makePrivate(filepath.Dir(path)))
	l, err := net.Listen("unix", path)
	require.NoError(t, err)
	l.(*net.UnixListener).SetUnlinkOnClose(false)
	require.NoError(t, l.Close())
}

// TestStartsAtOnce pins that of several starts at one moment only one gets the socket, and
// that the others do not take it away again, whether or not a crash has left one behind.
func TestStartsAtOnce(t *testing.T) {
	const starts = 8
	for round := range 200 {
		path := socketConfig(t).Socket
		if round%2 == 0 {
			leaveSocket(t, path)
		}
		var ready, done sync.WaitGroup
		begin := make(chan struct{})
		listeners, errs := make([]net.Listener, starts), make([]error, starts)
		for i := range starts {
			ready.Add(1)
			done.Go(func() {
				ready.Done()
				<-begin
				listeners[i], errs[i] = listenSocket(context.Background(), path)
			})
		}
		ready.Wait()
		close(begin)
		done.Wait()

		winners := 0
		for _, l := range listeners {
			if l != nil {
				winners++
				t.Cleanup(func() { _ = l.Close() })
			}
		}
		require.Equal(t, 1, winners, "round %d", round)
		conn, err := net.Dial("unix", path)
		require.NoError(t, err, "the winner still has its socket")
		require.NoError(t, conn.Close())
		for i, l := range listeners {
			if l == nil {
				require.ErrorContains(t, errs[i], "another process")
			}
		}
	}
}

// TestOneStartAtATime pins that a start leaves the socket alone while another one looks
// at it.
func TestOneStartAtATime(t *testing.T) {
	cfg := socketConfig(t)
	leaveSocket(t, cfg.Socket)
	unlock, err := lockSocket(cfg.Socket)
	require.NoError(t, err)
	_, err = Listen(context.Background(), cfg, zap.NewNop())
	require.ErrorContains(t, err, "another process is starting at")
	_, err = os.Lstat(cfg.Socket)
	require.NoError(t, err, "it is still there")
	unlock()
	serve(t, newRun(), cfg)

	blocked := socketConfig(t)
	require.NoError(t, os.MkdirAll(filepath.Dir(blocked.Socket), 0o700))
	require.NoError(t, os.Mkdir(blocked.Socket+".lock", 0o700))
	_, err = Listen(context.Background(), blocked, zap.NewNop())
	require.ErrorContains(t, err, "control.socket: open")
}

func TestLeftOverSocket(t *testing.T) {
	cfg := socketConfig(t)
	leaveSocket(t, cfg.Socket)
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := Listen(cancelled, cfg, zap.NewNop())
	require.ErrorContains(t, err, "find out whether somebody uses")
	_, err = os.Lstat(cfg.Socket)
	require.NoError(t, err, "in doubt it stays")
	cfg, _ = serve(t, newRun(), cfg)
	_, err = client(t, cfg).Status(context.Background())
	require.NoError(t, err)

	_, err = Listen(context.Background(), cfg, zap.NewNop())
	require.ErrorContains(t, err, "another process answers at")
	_, err = client(t, cfg).Status(context.Background())
	require.NoError(t, err, "the first one keeps its socket")

	file := socketConfig(t)
	require.NoError(t, makePrivate(filepath.Dir(file.Socket)))
	require.NoError(t, os.WriteFile(file.Socket, []byte("mine"), 0o600))
	_, err = Listen(context.Background(), file, zap.NewNop())
	require.ErrorContains(t, err, "exists and is not a socket")
	require.FileExists(t, file.Socket)
}

func TestSocketPath(t *testing.T) {
	path, err := SocketPath(config.Control{})
	require.NoError(t, err)
	require.True(t, filepath.IsAbs(path))
	require.Equal(t, "control.sock", filepath.Base(path))
	path, err = SocketPath(config.Control{Socket: "x"})
	require.NoError(t, err)
	require.True(t, filepath.IsAbs(path))

	long := config.Control{Transport: "socket", Socket: string(filepath.Separator) + strings.Repeat("x", maxSocketPath)}
	_, err = Listen(context.Background(), long, zap.NewNop())
	require.ErrorContains(t, err, "at most 103 characters")
	_, err = NewClient(context.Background(), long, zap.NewNop())
	require.ErrorContains(t, err, "at most 103 characters")
}

func TestSocketNeedsADirectory(t *testing.T) {
	_, err := Listen(context.Background(), config.Control{Transport: "socket", Socket: filepath.Join(writeFile(t, ""), "c.sock")}, zap.NewNop())
	require.ErrorContains(t, err, "create the directory of control.socket")
}

func TestClientRefusesWhatIsNotBlitz(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	var answers http.ServeMux
	answers.HandleFunc("GET /v1/status", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("<html>")) })
	answers.HandleFunc("POST /v1/restart", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTeapot)
		_, _ = w.Write([]byte("{}"))
	})
	answers.HandleFunc("POST /v1/reload", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/elsewhere", http.StatusTemporaryRedirect)
	})
	answers.HandleFunc("POST /v1/load", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "10")
		_, _ = w.Write([]byte("{"))
	})
	followed := false
	answers.HandleFunc("/elsewhere", func(http.ResponseWriter, *http.Request) { followed = true })
	server := &http.Server{Handler: &answers, ReadHeaderTimeout: time.Second}
	go func() { _ = server.Serve(l) }()
	defer func() { _ = server.Close() }()

	cfg := httpConfig(t)
	cfg.Address = l.Addr().String()
	c := client(t, cfg)
	for _, do := range []func(context.Context) (json.RawMessage, error){
		c.Status, c.Restart, c.Reload,
		func(ctx context.Context) (json.RawMessage, error) { return c.Change(ctx, nil) },
	} {
		_, err := do(context.Background())
		require.ErrorIs(t, err, ErrUnreachable)
		require.NotContains(t, err.Error(), token)
	}
	require.False(t, followed)
}

func TestNewClientFails(t *testing.T) {
	https := httpsConfig(t)
	for want, change := range map[string]func(c *config.Control){
		"control.transport must be one of": func(c *config.Control) { c.Transport = "tcp" },
		"read control.tokenFile":           func(c *config.Control) { c.TokenFile = "none" },
		"read control.tls.cert":            func(c *config.Control) { c.TLS.Certificate = "none" },
		"has no PEM certificate":           func(c *config.Control) { c.TLS.Certificate = c.TokenFile },
	} {
		cfg := https
		change(&cfg)
		_, err := NewClient(context.Background(), cfg, zap.NewNop())
		require.ErrorContains(t, err, want)
	}
	odd := https
	odd.Address = "a b:1"
	_, err := client(t, odd).Status(context.Background())
	require.ErrorContains(t, err, "control.address")

	// Without the certificate, the client does not trust the server.
	served, _ := serve(t, newRun(), https)
	served.TLS = config.ControlTLS{}
	_, err = client(t, served).Status(context.Background())
	require.ErrorIs(t, err, ErrUnreachable)
}
