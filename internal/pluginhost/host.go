// Package pluginhost runs plugins: it starts each one as a subprocess, talks to
// it over local gRPC, starts it again when it fails, and stops it.
// docs/plugin-interface.md is the contract it keeps.
//
// Nothing here looks for plugins. The only code that runs is the binary a caller
// names in Launch.
package pluginhost

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jonboulle/clockwork"
	pluginv1 "github.com/observiq/blitz/proto/blitz/plugin/v1"
	"go.opentelemetry.io/otel/metric"
	"go.uber.org/zap"
	"google.golang.org/grpc"
)

// Defaults for the zero values in Options.
const (
	defaultStartupTimeout   = 30 * time.Second
	defaultLifecycleTimeout = 30 * time.Second
	defaultDataTimeout      = time.Minute
	defaultStopTimeout      = 10 * time.Second
	defaultHealthTimeout    = 5 * time.Second
	defaultHealthInterval   = 10 * time.Second

	defaultMaxRestarts  = 5
	defaultInitialDelay = time.Second
	defaultMaxDelay     = 30 * time.Second
	defaultResetAfter   = time.Minute
)

// ErrHostStopped is returned by Launch once Stop has been called.
var ErrHostStopped = errors.New("plugin host is stopped")

// Options configures a Host. Every zero value has a default.
type Options struct {
	// Logger receives the host's own messages, go-plugin's, and whatever plugins
	// write to their standard output and error. Nil discards them.
	Logger *zap.Logger
	// MeterProvider is where the plugin metrics go. Nil is the process global.
	MeterProvider metric.MeterProvider
	// Clock times restarts and health checks. Deadlines of calls run on real
	// time, because gRPC passes them on to the plugin.
	Clock clockwork.Clock
	// Timeouts limit how long the host waits for a plugin.
	Timeouts Timeouts
	// Restart says what happens after a plugin fails.
	Restart RestartPolicy
	// HealthInterval is the time between health checks.
	HealthInterval time.Duration
	// CheckDescription, if set, sees every answer to Describe, also after a
	// restart, and refuses the plugin by returning an error. This is the place to
	// negotiate the interface version. conn reaches the plugin, for the Describe
	// of a later version. Calls may come from several goroutines.
	CheckDescription func(ctx context.Context, conn grpc.ClientConnInterface, desc *pluginv1.DescribeResponse) error
}

// Timeouts are deadlines for one step each. A caller's context can only shorten
// them.
type Timeouts struct {
	// Startup covers starting the process, the handshake and the first health
	// check.
	Startup time.Duration
	// Lifecycle covers each Describe, Contribute, Initialize,
	// OnEnvironmentChange and Start.
	Lifecycle time.Duration
	// Data covers each Generate and Consume. Time that Generate spends in the
	// caller's function does not count.
	Data time.Duration
	// Stop covers waiting for calls in flight, and then the plugin's Stop.
	Stop time.Duration
	// Health covers each health check.
	Health time.Duration
}

// RestartPolicy bounds the restarts of a failing plugin.
type RestartPolicy struct {
	// MaxRestarts is how many times in a row the host starts a plugin again
	// before it gives up. A negative number means never.
	MaxRestarts int
	// InitialDelay is the wait before the first restart. It doubles each time.
	InitialDelay time.Duration
	// MaxDelay is the longest wait.
	MaxDelay time.Duration
	// ResetAfter is how long a plugin has to run before its earlier failures are
	// forgotten. A successful start alone does not clear them, or a plugin that
	// crashes right after each start would be restarted forever.
	ResetAfter time.Duration
}

// Spec names the program to run.
type Spec struct {
	// Path is the absolute path of the executable. It is run as it is, without a
	// shell and without a search through PATH.
	Path string
	// Args are its arguments.
	Args []string
	// Env has further environment variables as "KEY=value". A plugin does not
	// inherit Blitz's environment, apart from a few variables that programs need
	// to run at all.
	Env []string
}

// Host runs plugins. It is safe for concurrent use.
type Host struct {
	opts    Options
	metrics *Metrics

	mu      sync.Mutex
	stopped bool
	plugins []*Plugin
}

// New returns a Host. It starts nothing.
func New(opts Options) (*Host, error) {
	metrics, err := NewMetrics(opts.MeterProvider)
	if err != nil {
		return nil, fmt.Errorf("build plugin metrics: %w", err)
	}
	if opts.Logger == nil {
		opts.Logger = zap.NewNop()
	}
	if opts.Clock == nil {
		opts.Clock = clockwork.NewRealClock()
	}
	opts.HealthInterval = cmp.Or(opts.HealthInterval, defaultHealthInterval)
	t := &opts.Timeouts
	t.Startup = cmp.Or(t.Startup, defaultStartupTimeout)
	t.Lifecycle = cmp.Or(t.Lifecycle, defaultLifecycleTimeout)
	t.Data = cmp.Or(t.Data, defaultDataTimeout)
	t.Stop = cmp.Or(t.Stop, defaultStopTimeout)
	t.Health = cmp.Or(t.Health, defaultHealthTimeout)
	r := &opts.Restart
	r.MaxRestarts = cmp.Or(r.MaxRestarts, defaultMaxRestarts)
	r.InitialDelay = cmp.Or(r.InitialDelay, defaultInitialDelay)
	r.MaxDelay = cmp.Or(r.MaxDelay, defaultMaxDelay)
	r.ResetAfter = cmp.Or(r.ResetAfter, defaultResetAfter)
	return &Host{opts: opts, metrics: metrics}, nil
}

// Launch runs the program that spec names and returns once the plugin is healthy
// and has described itself. ctx is for the launch alone: the plugin then lives
// until Stop. When Launch fails, nothing keeps running.
//
// The caller then collects contributions with Contribute, if it wants any, and
// calls Run.
func (h *Host) Launch(ctx context.Context, spec Spec) (*Plugin, error) {
	if !filepath.IsAbs(spec.Path) {
		return nil, fmt.Errorf("the path of a plugin has to be absolute: %q", spec.Path)
	}
	for _, entry := range spec.Env {
		if !strings.Contains(entry, "=") {
			return nil, fmt.Errorf("environment variable %q of plugin %s has no value", entry, spec.Path)
		}
	}
	spec.Args, spec.Env = slices.Clone(spec.Args), slices.Clone(spec.Env)

	p := newPlugin(h, spec)
	if !h.add(p) {
		return nil, ErrHostStopped
	}
	if err := p.launch(ctx); err != nil {
		h.remove(p)
		return nil, err
	}
	return p, nil
}

func (h *Host) add(p *Plugin) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.stopped {
		h.plugins = append(h.plugins, p)
	}
	return !h.stopped
}

func (h *Host) remove(p *Plugin) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.plugins = slices.DeleteFunc(h.plugins, func(other *Plugin) bool { return other == p })
}

// Stop stops all plugins at the same time, as Plugin.Stop does, and refuses new
// ones. It returns once every process is gone.
func (h *Host) Stop(ctx context.Context) error {
	h.mu.Lock()
	h.stopped = true
	plugins := slices.Clone(h.plugins)
	h.mu.Unlock()

	errs := make([]error, len(plugins))
	var wg sync.WaitGroup
	for i, p := range plugins {
		wg.Go(func() { errs[i] = p.Stop(ctx) })
	}
	wg.Wait()
	return errors.Join(errs...)
}
