package control

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"sync"
	"time"

	"go.uber.org/zap"

	"github.com/observiq/blitz/internal/config"
)

// The limits of a server. Nobody needs more to change a load.
const (
	maxConnections = 16
	// maxHeader is for the request line and the headers together. Go's server takes
	// goAllows more than its setting says.
	maxHeader     = 8 << 10
	goAllows      = 4 << 10
	headerTimeout = 5 * time.Second
	readTimeout   = 10 * time.Second
	writeTimeout  = 30 * time.Second
)

// stopTimeout is how long Stop waits for the requests in progress. Tests shorten it.
var stopTimeout = 5 * time.Second

// Server listens for the clients of a Controller.
type Server struct {
	logger   *zap.Logger
	listener net.Listener
	guard    func(http.Handler) http.Handler
	// where is what clients connect to, for the log.
	where string

	mu   sync.Mutex
	http *http.Server // nil until Serve
}

// Listen opens the socket or the port that cfg names. Requests wait until Serve. Call Stop
// in any case.
func Listen(ctx context.Context, cfg config.Control, logger *zap.Logger) (*Server, error) {
	s := &Server{logger: logger, guard: func(h http.Handler) http.Handler { return h }}
	var err error
	if cfg.Transport == config.ControlTransportSocket {
		if s.where, err = SocketPath(cfg); err == nil {
			s.listener, err = listenSocket(ctx, s.where)
		}
	} else {
		err = s.listenTCP(ctx, cfg)
	}
	if err != nil {
		return nil, fmt.Errorf("start the controller: %w", err)
	}
	return s, nil
}

func (s *Server) listenTCP(ctx context.Context, cfg config.Control) error {
	token, err := readToken(cfg, s.logger)
	if err != nil {
		return err
	}
	host, port, err := net.SplitHostPort(cfg.Address)
	if err != nil {
		return fmt.Errorf("control.address: %w", err) // Safety net: the configuration was checked.
	}
	address := cfg.Address
	var tlsConfig *tls.Config
	var leaf *x509.Certificate
	if cfg.Transport == config.ControlTransportHTTPS {
		pair, err := tls.LoadX509KeyPair(cfg.TLS.Certificate, cfg.TLS.PrivateKey)
		if err != nil {
			return fmt.Errorf("load control.tls: %w", err)
		}
		leaf = pair.Leaf
		tlsConfig = &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{pair}, NextProtos: []string{"http/1.1"}}
	} else {
		ips, err := loopback(ctx, net.DefaultResolver, host)
		if err != nil {
			return err
		}
		// Not the name, which could resolve to something else the next time.
		address = net.JoinHostPort(ips[0], port)
	}
	l, err := new(net.ListenConfig).Listen(ctx, "tcp", address)
	if err != nil {
		return err
	}
	s.where = cfg.Transport + "://" + l.Addr().String()
	s.listener = &limitListener{Listener: l, free: make(chan struct{}, maxConnections)}
	if tlsConfig != nil {
		s.listener = tls.NewListener(s.listener, tlsConfig)
	}
	s.guard = func(h http.Handler) http.Handler { return newGuard(h, token, host, leaf, s.logger) }
	return nil
}

// Serve answers requests with c until Stop.
func (s *Server) Serve(c *Controller) {
	server := &http.Server{
		Handler:           s.guard(handler(c)),
		ReadHeaderTimeout: headerTimeout,
		ReadTimeout:       readTimeout,
		WriteTimeout:      writeTimeout,
		MaxHeaderBytes:    maxHeader - goAllows,
		// What a client sends must not get into the log, and Go's server quotes it.
		ErrorLog: log.New(io.Discard, "", 0),
	}
	// One request for each connection, so that an idle client does not hold one of the few.
	server.SetKeepAlivesEnabled(false)
	s.mu.Lock()
	s.http = server
	s.mu.Unlock()
	s.logger.Info("The controller takes requests", zap.String("address", s.where))
	go func() {
		if err := server.Serve(s.listener); !errors.Is(err, http.ErrServerClosed) {
			s.logger.Error("The controller has failed", zap.Error(err))
		}
	}()
}

// Stop answers the requests in progress and closes the listener.
func (s *Server) Stop() {
	s.mu.Lock()
	server := s.http
	s.mu.Unlock()
	if server == nil {
		_ = s.listener.Close()
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), stopTimeout)
	defer cancel()
	if err := server.Shutdown(ctx); err != nil {
		_ = server.Close()
	}
	_ = s.listener.Close() // In case Shutdown came before the goroutine of Serve.
}

// limitListener accepts no further connection while it has too many.
type limitListener struct {
	net.Listener
	free chan struct{}
}

func (l *limitListener) Accept() (net.Conn, error) {
	// A close does not end this wait, but the timeouts of the connections do.
	l.free <- struct{}{}
	conn, err := l.Listener.Accept()
	if err != nil {
		<-l.free
		return nil, err
	}
	return &limitedConn{Conn: conn, release: sync.OnceFunc(func() { <-l.free })}, nil
}

type limitedConn struct {
	net.Conn
	release func()
}

func (c *limitedConn) Close() error {
	defer c.release()
	return c.Conn.Close()
}

type resolver interface {
	LookupIPAddr(ctx context.Context, host string) ([]net.IPAddr, error)
}

// loopback returns the addresses of host, or an error if one of them leads out of this
// machine.
func loopback(ctx context.Context, r resolver, host string) ([]string, error) {
	ips, err := r.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, fmt.Errorf("control.address: %w", err)
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("control.address: %s has no address", host) // Safety net: the lookup fails then.
	}
	all := make([]string, 0, len(ips))
	for _, ip := range ips {
		if !ip.IP.IsLoopback() {
			return nil, fmt.Errorf("control.transport http is only for this machine, but %s is %s. Use https, or a loopback address such as 127.0.0.1", host, ip.IP)
		}
		all = append(all, ip.String())
	}
	return all, nil
}
