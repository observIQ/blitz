package pluginhost

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hashicorp/go-hclog"
	goplugin "github.com/hashicorp/go-plugin"
	"github.com/hashicorp/go-plugin/runner"
	"github.com/observiq/blitz/internal/pluginhost/handshake"
	pluginv1 "github.com/observiq/blitz/proto/blitz/plugin/v1"
	"go.uber.org/zap"
	"golang.org/x/sync/semaphore"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/status"
)

// exitGrace is how long a plugin may take to exit after it was told to.
const exitGrace = 2 * time.Second

// capability is one of the things a plugin can do that has calls of its own
// while Blitz runs.
type capability int

// In the order in which records flow: a call may wait until calls of later
// capabilities, of any plugin, have made room for its records, but never for earlier
// ones. callAlone depends on that.
const (
	producer capability = iota
	translator
	output
	capabilityCount
)

// process is one run of a plugin: the subprocess, the connection to it, and the
// calls in flight. A restart makes a new one.
type process struct {
	client *goplugin.Client
	child  *child
	stderr *tail
	synced [2]*lineWriter
	conn   *grpc.ClientConn
	rpc    pluginv1.PluginServiceClient

	// slots has one place for each capability, since a plugin gets one call per
	// capability at a time. A call that has to run alone takes all of them.
	slots [capabilityCount]*semaphore.Weighted

	// retired ends when the process should get no more calls.
	retired context.Context
	retire  context.CancelFunc

	// revision is that of the environment the process has. It is protected by the
	// lifecycle lock of the plugin.
	revision uint64

	startAttempted atomic.Bool // the plugin may have side effects to stop
	diedEarly      bool        // it ended by itself. Set by close.

	connsMu sync.Mutex
	conns   map[*grpc.ClientConn]struct{}
}

// spawn starts a process and returns it once it is healthy. When it fails it
// leaves nothing behind.
func spawn(ctx context.Context, spec Spec, timeouts Timeouts, logger *zap.Logger) (*process, error) {
	p := &process{
		stderr: &tail{},
		conns:  map[*grpc.ClientConn]struct{}{},
	}
	for i := range p.slots {
		p.slots[i] = semaphore.NewWeighted(1)
	}
	p.retired, p.retire = context.WithCancel(context.Background())

	logStdout := func(line string) { logger.Debug(line, zap.String("source", "plugin stdout")) }
	// Once it serves, a plugin built on go-plugin sends its output over gRPC.
	p.synced = [2]*lineWriter{{emit: logStdout}, {emit: func(line string) {
		logger.Debug(line, zap.String("source", "plugin "+stderrName))
		p.stderr.add(line)
	}}}
	// The child exists before go-plugin asks for it, so that it can be killed at
	// any time. It gets its environment and socket directory in RunnerFunc.
	cmd := &exec.Cmd{Path: spec.Path, Args: append([]string{spec.Path}, spec.Args...)}
	p.child = newChild(cmd, &lineWriter{emit: logStdout})
	p.client = goplugin.NewClient(&goplugin.ClientConfig{
		HandshakeConfig:  handshake.Config(),
		Plugins:          goplugin.PluginSet{},
		AllowedProtocols: []goplugin.Protocol{goplugin.ProtocolGRPC},
		Logger:           newHCLogger(logger),
		SkipHostEnv:      true,
		// The context is what limits the start. This only has to be later.
		StartTimeout: 2 * timeouts.Startup,
		Stderr:       &lineWriter{emit: p.stderr.add},
		SyncStdout:   p.synced[0],
		SyncStderr:   p.synced[1],
		RunnerFunc: func(_ hclog.Logger, template *exec.Cmd, socketDir string) (runner.Runner, error) {
			// The last value of a variable counts, so go-plugin's own win.
			cmd.Env = append(inheritedFrom(os.Environ(), runtime.GOOS == "windows"), spec.Env...)
			cmd.Env = append(cmd.Env, template.Env...)
			cmd.Env = append(cmd.Env, handshake.StdinVariable+"="+handshake.StdinHeld)
			p.child.socketDir = socketDir
			return p.child, nil
		},
		GRPCDialOptions: []grpc.DialOption{
			grpc.WithDefaultCallOptions(
				grpc.MaxCallRecvMsgSize(handshake.MaxMessageSize), grpc.MaxCallSendMsgSize(handshake.MaxMessageSize)),
			grpc.WithStreamInterceptor(p.openStream),
		},
	})

	ctx, cancel := context.WithTimeout(ctx, timeouts.Startup)
	defer cancel()
	stop := context.AfterFunc(ctx, p.child.kill)
	err := p.connect(ctx, timeouts.Health)
	if !stop() { // Whatever connect says, this is why.
		err = fmt.Errorf("the plugin was not ready in time: %w", ctx.Err())
	}
	if err != nil {
		p.close(ctx)
		return nil, p.explain(err)
	}
	return p, nil
}

func (p *process) connect(ctx context.Context, healthTimeout time.Duration) (err error) {
	defer func() {
		// go-plugin panics when a handshake has a certificate it did not ask for.
		if r := recover(); r != nil {
			err = fmt.Errorf("the plugin sent a bad handshake: %v", r)
		}
	}()
	protocol, err := p.client.Client()
	if err != nil {
		return err
	}
	client, ok := protocol.(*goplugin.GRPCClient)
	if !ok {
		return fmt.Errorf("unexpected protocol %T", protocol) // Safety net: only gRPC is allowed.
	}
	p.conn, p.rpc = client.Conn, pluginv1.NewPluginServiceClient(client.Conn)
	return p.checkHealth(ctx, healthTimeout)
}

// openStream opens a stream for go-plugin, and makes up for two problems it has
// when the plugin exits while something else keeps the socket open. It waits for
// the stream while it holds the lock it needs to notice the exit, so this ends the
// wait. And it then forgets the connection, so this remembers it for close.
func (p *process) openStream(ctx context.Context, desc *grpc.StreamDesc, conn *grpc.ClientConn, method string,
	streamer grpc.Streamer, opts ...grpc.CallOption) (grpc.ClientStream, error) {
	p.connsMu.Lock()
	p.conns[conn] = struct{}{}
	p.connsMu.Unlock()

	ctx, cancel := context.WithCancel(ctx)
	opened := make(chan struct{})
	go func() {
		select {
		case <-p.child.exited:
			cancel()
		case <-opened:
		}
	}()
	stream, err := streamer(ctx, desc, conn, method, opts...)
	close(opened)
	if err != nil {
		cancel()
		return nil, err
	}
	context.AfterFunc(stream.Context(), cancel)
	return stream, nil
}

func (p *process) checkHealth(ctx context.Context, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	resp, err := grpc_health_v1.NewHealthClient(p.conn).Check(ctx,
		&grpc_health_v1.HealthCheckRequest{Service: goplugin.GRPCServiceName})
	if err != nil {
		return fmt.Errorf("health check: %w", err)
	}
	if resp.GetStatus() != grpc_health_v1.HealthCheckResponse_SERVING {
		return fmt.Errorf("health check: the plugin is %s", resp.GetStatus())
	}
	return nil
}

// close makes the plugin exit, by force when it takes too long or when ctx ends,
// and cleans up. The process is gone when it returns.
func (p *process) close(ctx context.Context) {
	p.retire()
	p.diedEarly = p.child.died()

	stop := context.AfterFunc(ctx, p.child.kill)
	defer stop()
	// go-plugin waits for the answer to its shutdown call without a limit.
	timer := time.AfterFunc(exitGrace, p.child.kill)
	defer timer.Stop()
	p.child.closeStdin() // A plugin without go-plugin notices this one.
	p.client.Kill()
	p.child.finish()

	p.connsMu.Lock()
	defer p.connsMu.Unlock()
	for conn := range p.conns {
		_ = conn.Close()
	}
	for _, w := range p.synced {
		w.flush()
	}
}

// explain adds to err what is known about the end of a process that ended by
// itself. Call it after close.
func (p *process) explain(err error) error {
	if !p.diedEarly {
		return err
	}
	reason := "exit status 0"
	if p.child.exitErr != nil {
		reason = p.child.exitErr.Error()
	}
	if last := p.stderr.String(); last != "" {
		reason += ", last output:\n" + last
	}
	return fmt.Errorf("%w (the plugin exited: %s)", err, reason)
}

// callAlone runs a call that has to be the only one in flight.
//
// It takes the slots in the order in which records flow. While it waits for Generate to
// end, Consume can still take the records that Generate is waiting to hand over. Closing
// all slots at once would be a deadlock, also between plugins that deliver to each other.
func (p *process) callAlone(ctx context.Context, timeout time.Duration, call func(context.Context) error) error {
	for c := range capabilityCount {
		leave, err := p.enter(ctx, c)
		if err != nil {
			return err
		}
		defer leave()
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return p.blameRetirement(ctx, settle(ctx, call(ctx)))
}

// blameRetirement returns errRetired for a call that failed because the host closed
// the connection of a process it has given up on. gRPC reports that as CANCELED,
// as if the caller had ended the call.
func (p *process) blameRetirement(ctx context.Context, err error) error {
	if status.Code(err) == codes.Canceled && ctx.Err() == nil && p.retired.Err() != nil {
		return errRetired
	}
	return err
}

// awaitCalls waits until no call is in flight. Retire the process first, so that no new
// ones come.
func (p *process) awaitCalls(ctx context.Context) error {
	for _, slot := range p.slots {
		if err := slot.Acquire(ctx, 1); err != nil {
			return err
		}
	}
	return nil
}

// enter waits until the plugin can take a call for a capability. The caller runs
// leave when the call is over.
func (p *process) enter(ctx context.Context, c capability) (leave func(), err error) {
	waiting, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(p.retired, cancel)()
	slot := p.slots[c]
	err = slot.Acquire(waiting, 1)
	switch {
	case p.retired.Err() != nil:
		if err == nil { // Safety net: the process retired just now.
			slot.Release(1)
		}
		return nil, errRetired
	case err != nil:
		return nil, ctx.Err()
	}
	return func() { slot.Release(1) }, nil
}

// errRetired says that the process takes no more calls.
var errRetired = errors.New("the plugin process takes no more calls")
