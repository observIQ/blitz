package embed

import (
	"context"
	"errors"
	"sync"

	"github.com/observiq/blitz/internal/runtime"
	"go.uber.org/zap"
)

// New constructs a Runner that operates the configured ProducerModules.
//
// Modules are expected to already have their consumers wired at
// construction time (e.g. apachegen.New(..., host.Logs)). New does not
// re-wire consumers. Runner.Start uses the Host for the runtime's
// self-telemetry, and Runner.Stop delivers what its consumers still have in
// a buffer. Attributes in Host.Resource and a backpressure setting other than
// the default need Config.Wire before the modules are constructed, and Start
// returns an error without it.
//
// Returns an error if Modules is empty or a backpressure setting is invalid.
func New(cfg Config) (Runner, error) {
	if len(cfg.Modules) == 0 {
		return nil, errors.New("embed.Config.Modules cannot be empty")
	}
	if err := cfg.validateBackpressure(); err != nil {
		return nil, err
	}
	return &runner{cfg: cfg}, nil
}

// runner is the concrete embed.Runner. The mu Mutex protects the joint
// invariant on (started, rt, channels, logger): when started is true, rt and
// logger are non-nil and channels are those of the host passed to Start.
// Locking across Start and Stop also serializes a host that accidentally
// calls them concurrently from different goroutines.
type runner struct {
	cfg Config

	mu       sync.Mutex
	rt       *runtime.Runtime
	channels channels // the consumers of the host that Wire made
	logger   *zap.Logger
	started  bool
}

func (r *runner) Start(ctx context.Context, host Host) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.started {
		return errors.New("embed runner already started")
	}
	if err := r.cfg.checkResource(host); err != nil {
		return err
	}
	// Bridge the runtime logger into the host's LoggerProvider the same way
	// every generator does at construction, so session-level logs reach the
	// host as OTel records too. A nil provider yields a plain zap logger.
	tel := host.Telemetry
	logger := tel.BridgedLogger(tel.Logger)
	rtModules := make([]runtime.Module, len(r.cfg.Modules))
	for i, m := range r.cfg.Modules {
		rtModules[i] = m
	}
	rt, err := runtime.New(logger, rtModules, tel.TracerProvider, tel.MeterProvider)
	if err != nil {
		return err
	}
	found, err := r.cfg.claimChannels(host)
	if err != nil {
		return err
	}
	if err := rt.Start(ctx); err != nil {
		if stopErr := found.stop(ctx); stopErr != nil {
			logger.Warn("consumers did not take everything during start rollback", zap.Error(stopErr))
		}
		return err
	}
	r.rt = rt
	r.channels = found
	r.logger = logger
	r.started = true
	return nil
}

func (r *runner) Stop(ctx context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	if !r.started {
		return nil
	}
	rt, found, logger := r.rt, r.channels, r.logger
	r.rt, r.channels, r.logger = nil, nil, nil
	r.started = false
	// The modules first, since they can send until they have stopped.
	err := rt.Stop(ctx)
	found.warnUnused(logger, r.cfg.Modules)
	if stopErr := found.stop(ctx); err == nil {
		err = stopErr
	} else if stopErr != nil {
		logger.Warn("consumers did not take everything", zap.Error(stopErr))
	}
	return err
}
