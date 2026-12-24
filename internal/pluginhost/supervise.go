package pluginhost

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	pluginv1 "github.com/observiq/blitz/proto/blitz/plugin/v1"
	"go.uber.org/zap"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

// maxHealthFailures is how many health checks in a row a plugin may miss. One
// alone can be a busy machine.
const maxHealthFailures = 3

// errKilled says that there was no time to stop a plugin in order.
var errKilled = errors.New("the plugin was killed before it had stopped")

// launch starts the first process. The supervisor owns it from then on.
func (p *Plugin) launch(ctx context.Context) error {
	ctx, cancel := p.untilStopped(ctx)
	defer cancel()
	process, desc, err := p.bringUp(ctx)
	if err != nil {
		close(p.done)
		if p.life.Err() != nil {
			return ErrHostStopped // Nobody else has the plugin yet, so the host stopped it.
		}
		return err
	}
	p.mu.Lock()
	if desc.GetName() != "" {
		p.name = desc.GetName()
	}
	p.logger = p.host.opts.Logger.With(zap.String("plugin", p.name))
	p.description, p.process = desc, process
	p.setState(StateStarting, nil)
	p.mu.Unlock()

	go p.supervise(process)
	if p.life.Err() != nil { // Safety net: the host was stopped just now.
		<-p.done
		return ErrHostStopped
	}
	return nil
}

// supervise owns the process of the plugin until the plugin has stopped or
// failed for good.
func (p *Plugin) supervise(process *process) {
	defer p.losePatience()
	for {
		cause := p.watch(process)
		if cause == nil {
			p.finish(StateStopped, nil, p.shutdown(process, nil))
			return
		}
		wasRunning := p.withdraw(cause)
		p.discard(process, cause)
		cause = process.explain(cause)
		if !wasRunning {
			p.finish(StateFailed, cause, nil)
			return
		}
		if process = p.restart(cause); process == nil {
			return
		}
	}
}

// watch returns when the process can no longer be used, with the reason, or
// when the plugin is asked to stop, with nil.
func (p *Plugin) watch(process *process) error {
	ticker := p.host.opts.Clock.NewTicker(p.host.opts.HealthInterval)
	defer ticker.Stop()
	failures := 0
	for {
		select {
		case <-p.life.Done():
			return nil
		case err := <-p.startFailed:
			return err
		case <-process.child.exited:
			if p.life.Err() != nil {
				return nil // Safety net: both happened at once, and select picks at random.
			}
			return errors.New("the process ended")
		case <-ticker.Chan():
		}
		err := process.checkHealth(p.life, p.host.opts.Timeouts.Health)
		if err == nil {
			failures = 0
			continue
		}
		if p.life.Err() != nil || process.child.hasExited() {
			continue // Safety net: it happened during the check. The next round finds out.
		}
		failures++
		p.logger.Warn("plugin health check failed", zap.Int("in_a_row", failures), zap.Error(err))
		if failures == maxHealthFailures {
			return fmt.Errorf("%d health checks in a row failed: %w", failures, err)
		}
	}
}

// restart brings the plugin back, waiting longer before each attempt. It returns
// nil when the plugin is finished instead: stopped in the meantime, or given up
// on.
func (p *Plugin) restart(cause error) *process {
	policy, clock := p.host.opts.Restart, p.host.opts.Clock
	p.mu.Lock()
	if clock.Since(p.runningSince) >= policy.ResetAfter {
		p.failedInARow = 0
	}
	p.mu.Unlock()
	for {
		if p.life.Err() != nil {
			p.finish(StateStopped, nil, nil)
			return nil
		}
		if p.failedInARow >= policy.MaxRestarts {
			p.finish(StateFailed, fmt.Errorf("gave up after %d restarts: %w", p.failedInARow, cause), nil)
			return nil
		}
		delay := restartDelay(policy, p.failedInARow)
		p.failedInARow++
		p.mu.Lock()
		p.setState(StateRestarting, cause)
		p.mu.Unlock()
		p.logger.Warn("plugin failed and will be started again", zap.Duration("delay", delay), zap.Error(cause))

		timer := clock.NewTimer(delay)
		select {
		case <-p.life.Done():
			timer.Stop()
			continue
		case <-timer.Chan():
		}
		p.mu.Lock()
		p.restarts++
		p.host.metrics.BlitzPluginRestartsCounter.Add(context.Background(), 1, p.name)
		p.mu.Unlock()

		process, err := p.relaunch()
		if err == nil {
			p.logger.Info("plugin is running again")
			return process
		}
		cause = err
	}
}

// restartDelay returns the wait before a restart that follows a number of others.
func restartDelay(policy RestartPolicy, before int) time.Duration {
	delay := policy.InitialDelay
	for range before {
		if delay >= policy.MaxDelay {
			break
		}
		delay *= 2
	}
	return min(delay, policy.MaxDelay)
}

// relaunch starts a new process and tells it what the old one knew. It does not
// ask for contributions, because the environment already holds them.
func (p *Plugin) relaunch() (*process, error) {
	process, desc, err := p.bringUp(p.life)
	if err != nil {
		return nil, err
	}
	if !sameCapabilities(p.described(), desc) {
		err = errors.New("the plugin describes itself differently than at the start")
	} else if err = p.lock(p.life); err == nil {
		err = p.start(p.life, process)
		p.unlock()
	}
	if err != nil {
		p.discard(process, err)
		return nil, process.explain(err)
	}
	return process, nil
}

// bringUp starts a process and has the plugin describe itself.
func (p *Plugin) bringUp(ctx context.Context) (*process, *pluginv1.DescribeResponse, error) {
	opts := p.host.opts
	process, err := spawn(ctx, p.spec, opts.Timeouts, p.logger)
	if err != nil {
		return nil, nil, p.failed("start the process", err)
	}
	var desc *pluginv1.DescribeResponse
	err = process.callAlone(ctx, opts.Timeouts.Lifecycle, func(ctx context.Context) (err error) {
		desc, err = process.rpc.Describe(ctx, &pluginv1.DescribeRequest{})
		return err
	})
	if err != nil {
		err = p.failed("describe", err)
	} else if opts.CheckDescription != nil {
		ctx, cancel := context.WithTimeout(ctx, opts.Timeouts.Lifecycle)
		defer cancel()
		if err = opts.CheckDescription(ctx, process.conn, desc); err != nil {
			err = fmt.Errorf("plugin %q (%s): %w", desc.GetName(), p.spec.Path, err)
		}
	}
	if err != nil {
		p.discard(process, err)
		return nil, nil, process.explain(err)
	}
	return process, desc, nil
}

// start runs the calls that make a process ready for others, and lets it take
// them. Call it with the lifecycle lock.
func (p *Plugin) start(ctx context.Context, process *process) error {
	err := p.callLifecycle(ctx, process, func(ctx context.Context) error {
		_, err := process.rpc.Initialize(ctx, p.initialize)
		return err
	})
	if err != nil {
		return p.failed("initialize", err)
	}
	process.revision = p.initialize.GetEnvironmentContext().GetRevision()
	if p.described().GetEffector() != nil {
		process.startAttempted.Store(true)
		err = p.callLifecycle(ctx, process, func(ctx context.Context) error {
			_, err := process.rpc.Start(ctx, &pluginv1.StartRequest{})
			return err
		})
		if err != nil {
			return p.failed("start", err)
		}
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	if p.state != StateRestarting && p.process != process {
		// It ended right after its last answer, and the supervisor may be done with the
		// plugin already. Only a restart brings a process that is not there yet.
		if p.life.Err() != nil {
			return p.notRunningLocked()
		}
		return fmt.Errorf("plugin %q: start: the process ended", p.name)
	}
	p.process = process
	p.runningSince = p.host.opts.Clock.Now()
	p.setState(StateRunning, nil)
	return nil
}

// withdraw takes the process away from callers, and reports whether the plugin
// was running.
func (p *Plugin) withdraw(cause error) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.process = nil
	if p.state != StateRunning {
		return false
	}
	p.setState(StateRestarting, cause)
	return true
}

// discard shuts a process down that has failed with cause.
func (p *Plugin) discard(process *process, cause error) {
	if err := p.shutdown(process, cause); err != nil {
		p.logger.Warn("failed plugin did not stop in order", zap.Error(err))
	}
}

// shutdown ends a process. A nil cause means that the plugin was asked to stop,
// and then the calls in flight may finish first.
func (p *Plugin) shutdown(process *process, cause error) error {
	process.retire()
	if status.Code(cause) == codes.Unavailable {
		process.child.awaitExit() // The connection broke, so it is probably dying.
	}
	timeout := p.host.opts.Timeouts.Stop
	if cause == nil && !process.child.hasExited() {
		ctx, cancel := context.WithTimeout(p.patience, timeout)
		if process.awaitCalls(ctx) != nil {
			p.logger.Warn("plugin still has calls in flight, stopping it anyway")
		}
		cancel()
	}
	var err error
	if process.startAttempted.Load() && !process.child.hasExited() {
		ctx, cancel := context.WithTimeout(p.patience, timeout)
		_, err = process.rpc.Stop(ctx, &pluginv1.StopRequest{})
		err = settle(ctx, err)
		cancel()
		if status.Code(err) == codes.Unavailable {
			process.child.awaitExit()
		}
	}
	process.close(p.patience)
	switch {
	case p.patience.Err() != nil:
		return p.failed("stop", errKilled)
	case err != nil:
		return p.failed("stop", process.explain(err))
	}
	return nil
}

// finish sets the last state of the plugin.
func (p *Plugin) finish(state State, err, stopErr error) {
	if state == StateFailed {
		p.logger.Error("plugin failed for good", zap.Error(err))
	} else {
		p.logger.Info("plugin stopped")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.process, p.stopErr = nil, stopErr
	p.setState(state, err)
	close(p.done)
}

// setState needs p.mu, so that the metric changes in the same order.
func (p *Plugin) setState(state State, err error) {
	gauge, ctx := p.host.metrics.BlitzPluginStateGauge, context.Background()
	if p.state != "" && p.state != state {
		gauge.Record(ctx, 0, p.name, pluginStateValue(p.state))
	}
	gauge.Record(ctx, 1, p.name, pluginStateValue(state))
	p.state, p.err = state, err
}

// sameCapabilities reports whether two descriptions declare the same. The order
// within a list means nothing. The version may differ, since the user can
// replace the program while Blitz runs.
func sameCapabilities(a, b *pluginv1.DescribeResponse) bool {
	return proto.Equal(normalized(a), normalized(b))
}

func normalized(desc *pluginv1.DescribeResponse) *pluginv1.DescribeResponse {
	d := proto.Clone(desc).(*pluginv1.DescribeResponse)
	d.Version, d.InterfaceVersions = "", nil
	slices.Sort(d.GetProducer().GetTypeUrls())
	slices.Sort(d.GetOutput().GetTypeUrls())
	byText := func(a, b proto.Message) int { return strings.Compare(sortKey(a), sortKey(b)) }
	slices.SortFunc(d.GetTranslator().GetTranslations(), func(a, b *pluginv1.Translation) int { return byText(a, b) })
	slices.SortFunc(d.GetDatagenProvider().GetClaims(), func(a, b *pluginv1.SurfaceClaim) int { return byText(a, b) })
	return d
}

func sortKey(m proto.Message) string {
	key, _ := proto.MarshalOptions{Deterministic: true}.Marshal(m) // Only invalid UTF-8 fails, and gRPC refuses that.
	return string(key)
}
