//go:build ignore

// Command goplugin is what the end-to-end tests of the Python SDK run plugins with.
// It starts a plugin with a plain hashicorp/go-plugin client, and
// then forwards every gRPC call it gets to that plugin. So the tests can be
// written in Python. It does not decode messages.
//
// Blitz itself does more than a plain client. See blitz.go.
//
// Usage: goplugin [flags] -- program [argument...]
//
// It writes one line of JSON on standard output when the plugin is ready, and
// one after the plugin has ended. The end of standard input makes it stop the
// plugin. go-plugin's log, with the output of the plugin, goes to standard error
// as JSON.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/hashicorp/go-hclog"
	goplugin "github.com/hashicorp/go-plugin"
	"google.golang.org/grpc"
	"google.golang.org/grpc/encoding"
	"google.golang.org/grpc/mem"
)

const (
	maxMessageSize = 64 << 20
	// loggerName is on every line of the log. The output of the plugin has the name
	// of the program after it.
	loggerName = "go-plugin"
)

func main() {
	socketDir := flag.String("socket-dir", "", "directory the plugin has to put its socket in")
	mtls := flag.Bool("mtls", false, "turn on AutoMTLS")
	env := flag.String("env", "", "names of variables to pass on to the plugin, separated by commas")
	flag.Parse()

	// go-plugin passes standard input on to the plugin. Give it an empty one.
	control := os.Stdin
	null, err := os.Open(os.DevNull)
	if err != nil {
		log.Fatal(err)
	}
	os.Stdin = null

	cmd := exec.Command(flag.Arg(0), flag.Args()[1:]...)
	for _, name := range strings.Split(*env, ",") {
		if value, ok := os.LookupEnv(name); ok {
			cmd.Env = append(cmd.Env, name+"="+value)
		}
	}
	if *socketDir != "" {
		cmd.Env = append(cmd.Env, goplugin.EnvUnixSocketDir+"="+*socketDir)
	}
	client := goplugin.NewClient(&goplugin.ClientConfig{
		HandshakeConfig:  goplugin.HandshakeConfig{ProtocolVersion: 1, MagicCookieKey: "TEST_HOST", MagicCookieValue: "1"},
		Plugins:          goplugin.PluginSet{},
		Cmd:              cmd,
		SkipHostEnv:      true,
		AllowedProtocols: []goplugin.Protocol{goplugin.ProtocolGRPC},
		AutoMTLS:         *mtls,
		StartTimeout:     30 * time.Second,
		Logger:           hclog.New(&hclog.LoggerOptions{Name: loggerName, Level: hclog.Trace, Output: os.Stderr, JSONFormat: true}),
	})
	err = run(client, cmd, control)
	start := time.Now()
	client.Kill()
	end := map[string]any{"seconds": time.Since(start).Seconds()}
	if cmd.ProcessState != nil {
		end["exit_code"] = cmd.ProcessState.ExitCode()
	}
	if err != nil {
		end["error"] = err.Error()
	}
	report(end)
}

func run(client *goplugin.Client, cmd *exec.Cmd, control io.Reader) error {
	protocol, err := client.Client()
	if err != nil {
		return err
	}
	if err := protocol.Ping(); err != nil {
		return fmt.Errorf("ping: %w", err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	proxy := grpc.NewServer(
		grpc.ForceServerCodecV2(rawCodec{}),
		grpc.MaxRecvMsgSize(2*maxMessageSize), // The plugin is what has to refuse larger ones.
		grpc.UnknownServiceHandler(forward(protocol.(*goplugin.GRPCClient).Conn)),
	)
	defer proxy.Stop()
	go func() { _ = proxy.Serve(listener) }()
	report(map[string]any{"address": listener.Addr().String(), "pid": cmd.Process.Pid})

	_, err = io.Copy(io.Discard, control)
	return err
}

func report(event map[string]any) {
	_ = json.NewEncoder(os.Stdout).Encode(event)
}

// forward passes a call with one request on to the plugin. The deadline and a
// cancellation travel with the context.
func forward(plugin *grpc.ClientConn) grpc.StreamHandler {
	return func(_ any, caller grpc.ServerStream) error {
		ctx, cancel := context.WithCancel(caller.Context())
		defer cancel()
		method, _ := grpc.MethodFromServerStream(caller)
		var request []byte
		if err := caller.RecvMsg(&request); err != nil {
			return err
		}
		stream, err := plugin.NewStream(ctx, &grpc.StreamDesc{ServerStreams: true}, method,
			grpc.ForceCodecV2(rawCodec{}), grpc.MaxCallRecvMsgSize(maxMessageSize), grpc.MaxCallSendMsgSize(2*maxMessageSize))
		if err != nil {
			return err
		}
		if err := stream.SendMsg(&request); err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		if err := stream.CloseSend(); err != nil {
			return err
		}
		for {
			var response []byte
			if err := stream.RecvMsg(&response); errors.Is(err, io.EOF) {
				return nil
			} else if err != nil {
				return err
			}
			if err := caller.SendMsg(&response); err != nil {
				return err
			}
		}
	}
}

// rawCodec leaves messages as they are.
type rawCodec struct{}

var _ encoding.CodecV2 = rawCodec{}

func (rawCodec) Name() string { return "proto" }

func (rawCodec) Marshal(v any) (mem.BufferSlice, error) {
	return mem.BufferSlice{mem.SliceBuffer(*v.(*[]byte))}, nil
}

func (rawCodec) Unmarshal(data mem.BufferSlice, v any) error {
	*v.(*[]byte) = data.Materialize()
	return nil
}
