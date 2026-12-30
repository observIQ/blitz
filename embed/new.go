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
// self-telemetry, and returns an error if its consumers do not add the
// attributes in Host.Resource. That takes Config.Wire before the modules are
// constructed.
//
// Returns an error if Modules is empty.
func New(cfg Config) (Runner, error) {
	if len(cfg.Modules) == 0 {
		return nil, errors.New("embed.Config.Modules cannot be empty")
	}
	return &runner{cfg: cfg}, nil
}

// runner is the concrete embed.Runner. The mu Mutex protects the joint
// invariant on (started, rt, host, logger): when started is true, rt and
// logger are non-nil and host is the one passed to Start. Locking across
// Start and Stop also serializes a host that accidentally calls them
// concurrently from different goroutines.
type runner struct {
	cfg Config

	mu      sync.Mutex
	rt      *runtime.Runtime
	host    Host
	logger  *zap.Logger
	started bool
}

func (r *runner) Start(ctx context.Context, host Host) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.started {
		return errors.New("embed runner already started")
	}
	if err := checkResource(host, r.cfg.Modules); err != nil {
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
	if err := rt.Start(ctx); err != nil {
		return err
	}
	r.rt = rt
	r.host = host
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
	rt, host, logger := r.rt, r.host, r.logger
	r.rt, r.host, r.logger = nil, Host{}, nil
	r.started = false
	err := rt.Stop(ctx)
	warnUnused(logger, host, r.cfg.Modules)
	return err
}
