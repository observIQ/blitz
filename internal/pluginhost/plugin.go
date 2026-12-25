package pluginhost

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/observiq/blitz/internal/pluginhost/handshake"
	pluginv1 "github.com/observiq/blitz/proto/blitz/plugin/v1"
	"go.uber.org/zap"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

// State is what a plugin is doing.
type State string

const (
	// StateStarting is a plugin that has described itself and waits for Run.
	StateStarting = State(pluginStateStarting)
	// StateRunning is a plugin that takes calls.
	StateRunning = State(pluginStateRunning)
	// StateRestarting is a plugin that failed. The host starts it again.
	StateRestarting = State(pluginStateRestarting)
	// StateFailed is a plugin the host has given up on. It stays that way.
	StateFailed = State(pluginStateFailed)
	// StateStopped is a plugin that was asked to stop. It stays that way.
	StateStopped = State(pluginStateStopped)
)

// ErrNotRunning is matched by the error of a call to a plugin that is not in a
// state for it. The error has the gRPC code UNAVAILABLE while the plugin is
// restarting, so that a caller may try again, and FAILED_PRECONDITION otherwise.
//
// The plugin has not seen such a call, unless it was asked to stop. A plugin that goes
// away in the middle of a call gives another error, with the code UNAVAILABLE.
var ErrNotRunning = errors.New("the plugin is not running")

type notRunningError struct {
	plugin string
	state  State
}

func (e *notRunningError) Error() string {
	return fmt.Sprintf("plugin %q is not running: it is %s", e.plugin, e.state)
}

func (e *notRunningError) Is(target error) bool { return target == ErrNotRunning }

// GRPCStatus makes status.Code work on the error.
func (e *notRunningError) GRPCStatus() *status.Status {
	if e.state == StateRestarting {
		return status.New(codes.Unavailable, e.Error())
	}
	return status.New(codes.FailedPrecondition, e.Error())
}

// Status is a snapshot of how a plugin is doing.
type Status struct {
	State State
	// PID is the process ID, or 0 while there is no process that takes calls.
	PID int
	// Restarts counts how often the host has started the plugin again.
	Restarts int
	// Err is why the plugin failed. It is set while State is StateRestarting or
	// StateFailed.
	Err error
}

// Plugin is a plugin the host runs. It is safe for concurrent use: calls wait for
// each other as the contract asks.
type Plugin struct {
	host   *Host
	spec   Spec
	logger *zap.Logger

	// life ends when the plugin is asked to stop, and patience when there is no
	// time left to do that in order.
	life         context.Context
	endLife      context.CancelFunc
	patience     context.Context
	losePatience context.CancelFunc

	startFailed chan error    // Run reports to the supervisor here
	done        chan struct{} // closed when the plugin has failed or stopped

	// lifecycle has one place. Whoever changes what the plugin was told last, the
	// environment above all, holds it. initialize is protected by it.
	lifecycle  chan struct{}
	initialize *pluginv1.InitializeRequest // nil until Run

	mu           sync.Mutex
	name         string
	description  *pluginv1.DescribeResponse
	process      *process // the one that takes calls, or nil
	state        State
	err          error
	stopErr      error
	restarts     int
	runningSince time.Time

	failedInARow int // only for the supervisor
}

func newPlugin(h *Host, spec Spec) *Plugin {
	p := &Plugin{
		host:        h,
		spec:        spec,
		name:        strings.TrimSuffix(filepath.Base(spec.Path), ".exe"),
		startFailed: make(chan error, 1),
		done:        make(chan struct{}),
		lifecycle:   make(chan struct{}, 1),
	}
	p.logger = h.opts.Logger.With(zap.String("plugin", p.name))
	p.life, p.endLife = context.WithCancel(context.Background())
	p.patience, p.losePatience = context.WithCancel(context.Background())
	return p
}

// Name returns the name the plugin gave itself. Without one, it is the name of
// the executable.
func (p *Plugin) Name() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.name
}

// Description returns a copy of what the plugin said about itself. It does not
// change when the plugin restarts.
func (p *Plugin) Description() *pluginv1.DescribeResponse {
	return proto.Clone(p.described()).(*pluginv1.DescribeResponse)
}

// described returns the description itself, which nobody modifies.
func (p *Plugin) described() *pluginv1.DescribeResponse {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.description
}

// Status returns how the plugin is doing.
func (p *Plugin) Status() Status {
	p.mu.Lock()
	defer p.mu.Unlock()
	s := Status{State: p.state, Restarts: p.restarts, Err: p.err}
	if p.process != nil {
		s.PID = p.process.child.startedPID()
	}
	return s
}

// Done returns a channel that is closed when the plugin has failed for good or has
// stopped.
func (p *Plugin) Done() <-chan struct{} { return p.done }

// Contribute asks a DatagenProvider for its part of the environment. It may be
// called any number of times before Run.
func (p *Plugin) Contribute(ctx context.Context, req *pluginv1.ContributeRequest) (*pluginv1.ContributeResponse, error) {
	if p.described().GetDatagenProvider() == nil {
		return nil, p.undeclared("DatagenProvider")
	}
	if err := p.lock(ctx); err != nil {
		return nil, p.failed("contribute", err)
	}
	defer p.unlock()
	process, err := p.starting()
	if err != nil {
		return nil, err
	}
	if err := checkSize(req); err != nil {
		return nil, p.failed("contribute", err)
	}
	var resp *pluginv1.ContributeResponse
	err = p.callLifecycle(ctx, process, func(ctx context.Context) (err error) {
		resp, err = process.rpc.Contribute(ctx, req)
		return err
	})
	if errors.Is(err, errRetired) || status.Code(err) == codes.Unavailable && process.child.awaitExit() {
		<-p.done // A plugin that crashes before Run has failed. Wait to know why.
		err = process.explain(err)
	}
	if err != nil {
		return nil, p.failed("contribute", err)
	}
	return resp, nil
}

// Run hands over the configuration and the environment, and starts the plugin.
// From then on the host restarts it when it fails. When Run fails, the plugin has
// failed for good and its process is gone.
func (p *Plugin) Run(ctx context.Context, req *pluginv1.InitializeRequest) error {
	if err := p.lock(ctx); err != nil {
		return p.failed("run", err)
	}
	process, err := p.starting()
	if err != nil {
		p.unlock()
		return err
	}
	// A restart needs it again, whatever the caller does with it in the meantime.
	p.initialize = proto.Clone(req).(*pluginv1.InitializeRequest)
	if err = checkSize(req); err != nil {
		err = p.failed("initialize", err)
	} else {
		err = p.start(ctx, process)
	}
	p.unlock()
	if err == nil {
		p.logger.Info("plugin is running")
		return nil
	}
	p.startFailed <- err // It has room, because only the first Run gets here.
	<-p.done
	err = process.explain(err)
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.state == StateFailed {
		p.err = err // The supervisor may only have seen that the process ended.
	}
	return err
}

// UpdateEnvironment replaces the environment snapshot. A plugin that is
// restarting gets it when it is back, which is not an error. After an error the
// plugin may still have the old snapshot. It gets the new one, or a later one,
// with the next change or restart, or when the caller tries again. A process gets no
// revision twice, so trying again is safe after a restart too.
func (p *Plugin) UpdateEnvironment(ctx context.Context, env *pluginv1.EnvironmentContext) error {
	const step = "change environment"
	if err := p.lock(ctx); err != nil {
		return p.failed(step, err)
	}
	defer p.unlock()
	process, err := p.running()
	if err != nil && status.Code(err) != codes.Unavailable {
		return err
	}
	// Checked with what a restart sends beside it, which is the larger message.
	last := p.initialize.GetEnvironmentContext()
	p.initialize.EnvironmentContext = proto.Clone(env).(*pluginv1.EnvironmentContext)
	if err := checkSize(p.initialize); err != nil {
		p.initialize.EnvironmentContext = last
		return p.failed(step, err)
	}
	if process == nil || process.revision == env.GetRevision() {
		return nil
	}
	err = p.callLifecycle(ctx, process, func(ctx context.Context) error {
		_, err := process.rpc.OnEnvironmentChange(ctx, &pluginv1.OnEnvironmentChangeRequest{EnvironmentContext: env})
		return err
	})
	if errors.Is(err, errRetired) || status.Code(err) == codes.Unavailable && process.child.awaitExit() {
		return nil // The process is gone, so the restart delivers it.
	}
	if err != nil {
		return p.failed(step, err)
	}
	process.revision = env.GetRevision()
	return nil
}

// Connection returns the connection to the process that runs now, for services that the
// plugin has beside its PluginService. Calls on it fail once that process is gone. They
// are not in the way of the other calls, and Stop does not wait for them.
func (p *Plugin) Connection() (grpc.ClientConnInterface, error) {
	process, err := p.running()
	if err != nil {
		return nil, err
	}
	return process.conn, nil
}

// Generate runs one call to Generate and passes each part of the answer to
// receive. The records it got before an error count. An error of receive ends the
// call and is returned as it is.
func (p *Plugin) Generate(ctx context.Context, req *pluginv1.GenerateRequest, receive func([]*pluginv1.Record) error) error {
	c := producer
	if req.GetTranslation() != nil {
		c = translator
	}
	return p.callData(ctx, c, "generate", func(ctx context.Context, process *process) error {
		// Only the time the plugin takes counts, so the timer stops while receive
		// runs.
		ctx, cancel := context.WithCancelCause(ctx)
		defer cancel(nil)
		left := p.host.opts.Timeouts.Data
		timer := time.AfterFunc(left, func() { cancel(context.DeadlineExceeded) })
		defer timer.Stop()
		since := time.Now()

		stream, err := process.rpc.Generate(ctx, req)
		for err == nil {
			var part *pluginv1.GenerateResponse
			if part, err = stream.Recv(); err != nil {
				break
			}
			timer.Stop()
			left -= time.Since(since)
			if err := receive(part.GetRecords()); err != nil {
				return &callerError{err}
			}
			since = time.Now()
			timer.Reset(left)
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		return settle(ctx, err)
	})
}

// Consume runs one call to Consume. A nil error with rejected records means that
// the plugin took care of all others.
func (p *Plugin) Consume(ctx context.Context, req *pluginv1.ConsumeRequest) (*pluginv1.ConsumeResponse, error) {
	c := output
	if req.GetTranslation() != nil {
		c = translator
	}
	var resp *pluginv1.ConsumeResponse
	err := p.callData(ctx, c, "consume", func(ctx context.Context, process *process) (err error) {
		ctx, cancel := context.WithTimeout(ctx, p.host.opts.Timeouts.Data)
		defer cancel()
		resp, err = process.rpc.Consume(ctx, req)
		return settle(ctx, err)
	})
	return resp, err
}

// Stop lets calls in flight finish, stops the plugin and makes its process exit.
// Every step has a time limit, and when ctx ends the process is killed. The
// process is always gone when Stop returns, also with an error, which says that
// the plugin did not stop in order.
func (p *Plugin) Stop(ctx context.Context) error {
	p.endLife()
	defer context.AfterFunc(ctx, p.losePatience)()
	<-p.done
	p.mu.Lock()
	defer p.mu.Unlock()
	if errors.Is(p.stopErr, errKilled) && ctx.Err() != nil {
		return fmt.Errorf("%w: %w", p.stopErr, ctx.Err())
	}
	return p.stopErr
}

// contextError is the end of a call's context. It has the matching gRPC code,
// which the errors of package context do not have.
type contextError struct{ error }

func (e *contextError) Unwrap() error { return e.error }

// GRPCStatus makes status.Code work on the error.
func (e *contextError) GRPCStatus() *status.Status { return status.FromContextError(e.error) }

// settle returns the error of a call as one that errors.Is and status.Code both
// understand when the reason is the end of ctx.
func settle(ctx context.Context, err error) error {
	switch {
	case err == nil:
		return nil
	case status.Code(err) == codes.DeadlineExceeded || context.Cause(ctx) == context.DeadlineExceeded:
		return &contextError{context.DeadlineExceeded}
	case ctx.Err() != nil:
		return &contextError{ctx.Err()}
	}
	return err
}

// callerError carries an error of the caller's own function out of a call.
type callerError struct{ error }

// callData runs a call that needs a running plugin.
func (p *Plugin) callData(ctx context.Context, c capability, step string, call func(context.Context, *process) error) error {
	desc := p.described()
	declared, name := desc.GetProducer() != nil, "Producer"
	switch c {
	case output:
		declared, name = desc.GetOutput() != nil, "Output"
	case translator:
		declared, name = desc.GetTranslator() != nil, "Translator"
	}
	if !declared {
		return p.undeclared(name)
	}
	process, err := p.running()
	if err != nil {
		return err
	}
	leave, err := process.enter(ctx, c)
	if errors.Is(err, errRetired) {
		return p.notRunning()
	}
	if err != nil {
		return p.failed(step, err)
	}
	defer leave()

	err = call(ctx, process)
	retired := errors.Is(process.blameRetirement(ctx, err), errRetired)
	var own *callerError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &own):
		return own.error
	case retired && p.life.Err() != nil:
		return p.notRunning()
	case ctx.Err() == nil && process.child.hasExited():
		// The code of the error depends on who noticed first, so settle it.
		return p.failed(step, status.Errorf(codes.Unavailable, "the plugin exited during the call: %v", err))
	case retired:
		// Not ErrNotRunning: the plugin may have seen the call, and it may be the reason.
		return p.failed(step, status.Error(codes.Unavailable, "the host gave up on the plugin during the call"))
	}
	return p.failed(step, err)
}

// callLifecycle runs one of the calls that run alone. It ends when the plugin is
// asked to stop.
func (p *Plugin) callLifecycle(ctx context.Context, process *process, call func(context.Context) error) error {
	limited, cancel := p.untilStopped(ctx)
	defer cancel()
	err := process.callAlone(limited, p.host.opts.Timeouts.Lifecycle, call)
	if err != nil && p.life.Err() != nil && ctx.Err() == nil {
		return p.notRunning()
	}
	return err
}

// untilStopped returns ctx with an earlier end when the plugin is asked to stop.
func (p *Plugin) untilStopped(ctx context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(p.life, cancel)
	return ctx, func() { stop(); cancel() }
}

func (p *Plugin) lock(ctx context.Context) error {
	select {
	case p.lifecycle <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (p *Plugin) unlock() { <-p.lifecycle }

// starting returns the process of a plugin that waits for Run. Call it with the
// lifecycle lock.
func (p *Plugin) starting() (*process, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	switch {
	case p.state == StateRunning || p.state == StateRestarting || p.initialize != nil && p.process != nil:
		return nil, fmt.Errorf("plugin %q was already started", p.name)
	case p.process == nil:
		return nil, p.notRunningLocked()
	}
	return p.process, nil
}

// running returns the process that takes calls.
func (p *Plugin) running() (*process, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.state != StateRunning || p.life.Err() != nil {
		return nil, p.notRunningLocked()
	}
	return p.process, nil
}

func (p *Plugin) notRunning() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.notRunningLocked()
}

func (p *Plugin) notRunningLocked() error {
	state := p.state
	if p.life.Err() != nil && state != StateFailed {
		state = StateStopped // Or it will be in a moment.
	}
	return &notRunningError{p.name, state}
}

func (p *Plugin) undeclared(capability string) error {
	return fmt.Errorf("plugin %q does not have the %s capability", p.Name(), capability)
}

// failed names the plugin and the step in an error.
func (p *Plugin) failed(step string, err error) error {
	return fmt.Errorf("plugin %q: %s: %w", p.Name(), step, err)
}

// ErrTooLarge is why an environment cannot be sent to a plugin.
var ErrTooLarge = errors.New("the environment is too large")

// checkSize refuses a message the plugin could not receive. Only the environment
// can make one that large.
func checkSize(m proto.Message) error {
	if size := proto.Size(m); size > handshake.MaxMessageSize {
		return fmt.Errorf("%w: the message takes %d bytes, and the limit is %d MiB",
			ErrTooLarge, size, handshake.MaxMessageSize>>20)
	}
	return nil
}
