package routing

import (
	"context"
	"errors"
	"time"

	"github.com/observiq/blitz/internal/capacity"
	"github.com/observiq/blitz/internal/pluginhost"
	pluginv1 "github.com/observiq/blitz/proto/blitz/plugin/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

var _ capacity.Output = (*pluginOutput)(nil)

// crashPatience is how long it can take until Blitz knows that a plugin has crashed,
// after a call to it has failed.
const crashPatience = time.Second

// Measure implements capacity.Output.
func (o *pluginOutput) Measure(m *capacity.Meter) { o.probe.Measure(m) }

// CapacityTraits implements capacity.Output. A plugin takes one call at a time, so the
// load rises with the rate of the generator.
func (o *pluginOutput) CapacityTraits() capacity.Traits {
	return capacity.Traits{
		Title: "Output plugin", Load: capacity.ByRate, Proof: capacity.ProofConfirmed, Records: "records",
		Meaning: "records that the plugin accepted. What that says about the target behind it depends on the plugin",
	}
}

// sendMeasured calls the plugin once. Sending a batch again would hide that the plugin
// has refused it, and the time of a restart is no rate.
func (o *pluginOutput) sendMeasured(ctx context.Context, m *capacity.Meter, req *pluginv1.ConsumeRequest, size int, results *results) (map[int]string, error) {
	if err := o.awaitPlugin(ctx); err != nil {
		m.Stop(capacity.StopError, err.Error())
		return nil, err
	}
	v := capacity.Volume{Events: int64(len(req.GetRecords())), Bytes: int64(size), WireBytes: int64(size)}
	if !m.Begin(v) {
		return nil, capacity.ErrEnded
	}
	restarts := o.plugin.Status().Restarts
	rejected, err := o.call(ctx, req, results)
	switch {
	case err != nil:
		if o.crashed(ctx, restarts, err) {
			m.Fail(false, "the plugin has ended during the measurement: "+err.Error())
			break
		}
		code := status.Code(err)
		m.Fail(code == codes.Unavailable || code == codes.ResourceExhausted || code == codes.DeadlineExceeded, err.Error())
	case len(rejected) > 0:
		for _, reason := range rejected {
			m.Fail(true, "the plugin rejected a record: "+reason)
			break
		}
	default:
		m.Accept(v)(nil)
	}
	return rejected, err
}

// crashed reports whether a call failed because the process of the plugin has ended.
func (o *pluginOutput) crashed(ctx context.Context, restarts int, err error) bool {
	if errors.Is(err, pluginhost.ErrNotRunning) {
		return true
	}
	if status.Code(err) != codes.Unavailable {
		return false
	}
	for end := o.clock.Now().Add(crashPatience); ; o.pause(ctx, restartPoll) {
		if s := o.plugin.Status(); s.State != pluginhost.StateRunning || s.Restarts != restarts {
			return true
		}
		if ctx.Err() != nil || !o.clock.Now().Before(end) {
			return false
		}
	}
}
