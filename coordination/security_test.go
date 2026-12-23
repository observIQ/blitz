package coordination

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/jwt/v2"
	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/require"
)

func TestAuthentication(t *testing.T) {
	password := func(o *server.Options) { o.Username, o.Password = "blitz", "s3cret" }
	token := func(o *server.Options) { o.Authorization = "t0ken" }
	creds, operator := credentials(t)
	for name, tc := range map[string]struct {
		server func(*server.Options)
		edit   func(*Config)
		ok     bool
	}{
		"password":       {password, func(c *Config) { c.Username, c.Password = "blitz", "s3cret" }, true},
		"wrong password": {password, func(c *Config) { c.Username, c.Password = "blitz", "wr0ng" }, false},
		"none":           {password, func(*Config) {}, false},
		"token":          {token, func(c *Config) { c.Token = "t0ken" }, true},
		"wrong token":    {token, func(c *Config) { c.Token = "wr0ng" }, false},
		"credentials":    {operator, func(c *Config) { c.CredentialsFile = creds }, true},
		"no credentials": {operator, func(*Config) {}, false},
	} {
		t.Run(name, func(t *testing.T) {
			srv := startServer(t, tc.server)
			cfg := testConfig(srv.ClientURL(), "a")
			tc.edit(&cfg)
			logger, logs := observedLogger()
			n, err := New(cfg, Options{Logger: logger})
			require.NoError(t, err)
			begin := time.Now()
			err = n.Start(context.Background())
			if tc.ok {
				require.NoError(t, err)
				stopNode(t, n)
			} else {
				require.Error(t, err)
				require.Less(t, time.Since(begin), cfg.StartTimeout, "bad credentials fail at once")
			}
			var out strings.Builder
			if err != nil {
				out.WriteString(err.Error())
			}
			for _, e := range logs.All() {
				out.WriteString(e.Message)
				for _, v := range e.ContextMap() {
					if s, ok := v.(string); ok {
						out.WriteString(s)
					}
				}
			}
			for _, secret := range []string{"s3cret", "t0ken", "wr0ng", "BEGIN"} {
				require.NotContains(t, out.String(), secret)
			}
		})
	}
}

// TestMissingPermissionFailsStart pins that a user who may not read the
// simulation's subjects gets an error rather than an empty simulation.
func TestMissingPermissionFailsStart(t *testing.T) {
	srv := startServer(t, func(o *server.Options) {
		o.Users = []*server.User{{Username: "u", Password: "p", Permissions: &server.Permissions{
			Subscribe: &server.SubjectPermission{Allow: []string{"_INBOX.>"}},
		}}}
	})
	cfg := testConfig(srv.ClientURL(), "a")
	cfg.Username, cfg.Password = "u", "p"
	n, err := New(cfg, Options{})
	require.NoError(t, err)
	require.ErrorContains(t, n.Start(context.Background()), "permissions")
}

func TestTLS(t *testing.T) {
	cert, pool := newTestCert(t)
	srv := startServer(t, func(o *server.Options) {
		o.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{cert}, ClientCAs: pool, ClientAuth: tls.RequireAndVerifyClientCert}
		o.TLSTimeout = 5
	})
	url := "nats://" + srv.Addr().String()
	cfg := testConfig(url, "a")
	cfg.TLS = &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: pool, Certificates: []tls.Certificate{cert}}
	a := startNode(t, cfg, Options{})
	cfg.Instance = "b"
	startNode(t, cfg, Options{})
	requireInstances(t, a, "a", "b")

	cfg.Instance, cfg.StartTimeout = "c", 300*time.Millisecond
	cfg.TLS = &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{cert}}
	n, err := New(cfg, Options{})
	require.NoError(t, err)
	require.ErrorContains(t, n.Start(context.Background()), "certificate", "an untrusted server is refused")
}

// TestTLSIsNotDowngraded pins that enabling TLS never falls back to plaintext.
func TestTLSIsNotDowngraded(t *testing.T) {
	srv := startServer(t, nil)
	cfg := testConfig(srv.ClientURL(), "a")
	cfg.StartTimeout = 300 * time.Millisecond
	cfg.TLS = &tls.Config{MinVersion: tls.VersionTLS12}
	n, err := New(cfg, Options{})
	require.NoError(t, err)
	require.Error(t, n.Start(context.Background()))
}

func TestConfigValidate(t *testing.T) {
	valid := testConfig("nats://127.0.0.1:4222", "a")
	require.NoError(t, valid.Validate())
	for want, edit := range map[string]func(*Config){
		"at least one server":             func(c *Config) { c.Servers = nil },
		"servers[1]: must be a URL":       func(c *Config) { c.Servers = append(c.Servers, "localhost:4222") },
		"servers[0]: must be a URL":       func(c *Config) { c.Servers = []string{"nats://"} },
		"servers[0]: must not contain":    func(c *Config) { c.Servers = []string{"nats://u:hunter2@h:1"} },
		"simulation is required":          func(c *Config) { c.Simulation = "" },
		"simulation must be at most":      func(c *Config) { c.Simulation = "a.b" },
		"instance is required":            func(c *Config) { c.Instance = "" },
		"instance must be at most":        func(c *Config) { c.Instance = "*" },
		"heartbeatInterval must be":       func(c *Config) { c.HeartbeatInterval = 0 },
		"memberTimeout must be at least":  func(c *Config) { c.MemberTimeout = 2*c.HeartbeatInterval - 1 },
		"startTimeout must be":            func(c *Config) { c.StartTimeout = 0 },
		"username and password must":      func(c *Config) { c.Password = "hunter2" },
		"set only one of":                 func(c *Config) { c.Token, c.CredentialsFile = "hunter2", "f" },
		"memberTimeout must be at least ": func(c *Config) { c.HeartbeatInterval = 1<<63 - 1 },
	} {
		cfg := valid
		edit(&cfg)
		err := cfg.Validate()
		require.ErrorContains(t, err, want)
		require.NotContains(t, err.Error(), "hunter2")
	}
	// url.Parse quotes the URL in its error.
	cfg := valid
	cfg.Servers = []string{"nats://u:hunter2%zz@h:1"}
	require.NotContains(t, cfg.Validate().Error(), "hunter2")
}

func newTestCert(t *testing.T) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "localhost"},
		NotBefore:    time.Now().Add(-time.Minute),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
		IPAddresses:  []net.IP{net.IPv4(127, 0, 0, 1)},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	require.NoError(t, err)
	leaf, err := x509.ParseCertificate(der)
	require.NoError(t, err)
	pool := x509.NewCertPool()
	pool.AddCert(leaf)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}, pool
}

// credentials writes a .creds file and returns it with the server setup that
// trusts it.
func credentials(t *testing.T) (string, func(*server.Options)) {
	t.Helper()
	pair := func(create func() (nkeys.KeyPair, error)) (nkeys.KeyPair, string) {
		kp, err := create()
		require.NoError(t, err)
		pub, err := kp.PublicKey()
		require.NoError(t, err)
		return kp, pub
	}
	operatorKey, operatorPub := pair(nkeys.CreateOperator)
	accountKey, accountPub := pair(nkeys.CreateAccount)
	userKey, userPub := pair(nkeys.CreateUser)

	operator := jwt.NewOperatorClaims(operatorPub)
	accountJWT, err := jwt.NewAccountClaims(accountPub).Encode(operatorKey)
	require.NoError(t, err)
	userJWT, err := jwt.NewUserClaims(userPub).Encode(accountKey)
	require.NoError(t, err)
	seed, err := userKey.Seed()
	require.NoError(t, err)
	creds, err := jwt.FormatUserConfig(userJWT, seed)
	require.NoError(t, err)
	path := filepath.Join(t.TempDir(), "blitz.creds")
	require.NoError(t, os.WriteFile(path, creds, 0o600))

	return path, func(o *server.Options) {
		resolver := &server.MemAccResolver{}
		require.NoError(t, resolver.Store(accountPub, accountJWT))
		o.TrustedOperators = []*jwt.OperatorClaims{operator}
		o.AccountResolver = resolver
	}
}
