package blitzplugin

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/hashicorp/go-hclog"
	goplugin "github.com/hashicorp/go-plugin"
	"github.com/observiq/blitz/internal/pluginhost/handshake"
	pluginv1 "github.com/observiq/blitz/proto/blitz/plugin/v1"
	"google.golang.org/grpc"
)

// shutdownGrace is how long the plugin has to end when it is told to exit. The
// host kills it after two seconds.
const shutdownGrace = 1500 * time.Millisecond

// What Go set up before main ran. It tells whether the author chose something else.
var (
	initialLogger    = slog.Default()
	initialLogOutput = log.Writer()
)

// Serve runs a plugin until Blitz stops it. Call it once, in main. It ends the
// program with an error if the plugin declares something wrong, or if it was not
// started by Blitz.
//
// While it runs, Blitz logs what the plugin prints. What the packages log/slog and
// log write keeps its level, unless the program has set up its own logger.
//
// It returns when Blitz has gone, after a last call to Effector.Stop if side
// effects are still running. If the plugin has not ended all calls after 1.5
// seconds, it ends the program instead.
func Serve(p Plugin) {
	config := handshake.Config()
	if os.Getenv(config.MagicCookieKey) != config.MagicCookieValue {
		fmt.Fprintln(os.Stderr, "This program is a Blitz plugin. Blitz starts it, so it does nothing by itself.")
		os.Exit(1)
	}
	service, err := NewService(p)
	if err != nil {
		fmt.Fprintf(os.Stderr, "The plugin does not declare correctly what it does:\n%v\n", err)
		os.Exit(1)
	}

	stdout, stderr := os.Stdout, os.Stderr
	logger := hclog.New(&hclog.LoggerOptions{Level: hclog.Trace, Output: stderr, JSONFormat: true})
	useLogger(logger)
	if err := divertStdout(); err != nil {
		slog.Warn("a write to the standard output that bypasses os.Stdout may reach Blitz unexpectedly", "error", err) // Safety net.
	}
	// Without a handler, writing to the closed pipes of a Blitz that crashed would
	// kill the plugin before it can stop its side effects.
	signal.Notify(make(chan os.Signal, 1), syscall.SIGPIPE)

	served := false
	finished := make(chan struct{})
	goplugin.Serve(&goplugin.ServeConfig{
		HandshakeConfig: config,
		Plugins:         goplugin.PluginSet{"blitz": &servedPlugin{service: service}},
		Logger:          logger,
		GRPCServer: func(options []grpc.ServerOption) *grpc.Server {
			served = true
			connection := &connection{gone: make(chan struct{})}
			server := grpc.NewServer(append(options,
				grpc.MaxRecvMsgSize(handshake.MaxMessageSize),
				grpc.ChainStreamInterceptor(connection.watch))...)
			go stopWhenTold(server, connection.gone, finished)
			return server
		},
	})
	close(finished)
	if !served {
		os.Exit(1) // go-plugin has logged why.
	}

	ctx, cancel := context.WithTimeout(context.Background(), shutdownGrace)
	defer cancel()
	if err := service.Close(ctx); err != nil {
		slog.Error("the plugin did not end cleanly", "error", err)
	}
	if ctx.Err() != nil {
		os.Exit(1) // Something still runs, and Blitz is about to kill the process.
	}
	os.Stdout, os.Stderr = stdout, stderr // Nobody reads what go-plugin put there anymore.
}

// stopWhenTold stops the server for every reason to exit other than go-plugin's
// own shutdown call.
func stopWhenTold(server *grpc.Server, gone, finished <-chan struct{}) {
	terminated := make(chan os.Signal, 1)
	signal.Notify(terminated, syscall.SIGTERM)
	defer signal.Stop(terminated)
	select {
	case <-terminated:
	case <-gone:
	case <-heldInputEnds():
	case <-finished:
		return
	}
	server.Stop()
}

// heldInputEnds returns a channel that closes when standard input ends, if the host
// promised to hold it open. Otherwise the end means nothing.
func heldInputEnds() <-chan struct{} {
	if os.Getenv(handshake.StdinVariable) != handshake.StdinHeld {
		return nil
	}
	ended := make(chan struct{})
	go func() {
		_, _ = io.Copy(io.Discard, os.Stdin)
		close(ended)
	}()
	return ended
}

// connection notices when Blitz goes away. go-plugin's client reads the output of
// a plugin over one stream for as long as it lives.
type connection struct {
	gone chan struct{}
	once sync.Once
}

func (c *connection) watch(service any, stream grpc.ServerStream, info *grpc.StreamServerInfo, handle grpc.StreamHandler) error {
	if info.FullMethod == "/plugin.GRPCStdio/StreamStdio" {
		defer c.once.Do(func() { close(c.gone) })
	}
	return handle(service, stream)
}

// servedPlugin is how go-plugin wants to be given a service.
type servedPlugin struct {
	goplugin.NetRPCUnsupportedPlugin
	service *Service
}

func (s *servedPlugin) GRPCServer(_ *goplugin.GRPCBroker, server *grpc.Server) error {
	pluginv1.RegisterPluginServiceServer(server, s.service)
	return nil
}

// GRPCClient is a safety net: only a host calls it, and it uses its own types.
func (s *servedPlugin) GRPCClient(context.Context, *goplugin.GRPCBroker, *grpc.ClientConn) (any, error) {
	return nil, errors.New("this is the side of the plugin")
}
