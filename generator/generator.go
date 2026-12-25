package generator

import (
	"time"

	"github.com/observiq/blitz/internal/condition"
	"github.com/observiq/blitz/internal/datagen"
	"github.com/observiq/blitz/internal/traffic"
)

// Option configures a log generator at construction.
type Option func(*Options)

// Options holds the construction-time settings shared by the log generators.
type Options struct {
	// Identity is the simulated host every emitted record describes. Nil
	// falls back to the process hostname.
	Identity *datagen.SystemIdentity
	// Appliance is the simulated network device an appliance generator (Palo
	// Alto) describes. Nil falls back to the generator's own device name.
	Appliance *datagen.NetworkSystemIdentity
	// Hook tells the state of the host that Identity is, or of the program on it
	// that the generator speaks for. ApplianceHook is the one for Appliance. Nil
	// means that nothing ever happens to them.
	Hook, ApplianceHook *condition.Hook
	// Launched is when Blitz was launched, which is when a machine booted that has
	// not rebooted since.
	Launched time.Time
	// LocalUsers is set when the environment has no domain.
	LocalUsers bool
	// Flows are the connections that go through Appliance, Requests the ones that
	// a web server answers, and Sessions the ones that a database has. Nil means
	// that the generator makes them up.
	Flows    *traffic.Exporter
	Requests *traffic.Requests
	Sessions *traffic.Sessions
}

// WithIdentity sets the simulated host identity. A generator resolves its one
// hostname from it at construction and uses that hostname everywhere: in the
// resource and in any hostname it writes inside the message.
func WithIdentity(id *datagen.SystemIdentity) Option {
	return func(o *Options) { o.Identity = id }
}

// WithAppliance sets the simulated network appliance. Its hostname is the one
// name the generator uses, in the resource and inside the message.
func WithAppliance(n *datagen.NetworkSystemIdentity) Option {
	return func(o *Options) { o.Appliance = n }
}

// WithHook sets the hook that tells the state of the generator's host, or of its
// program there.
func WithHook(h *condition.Hook) Option {
	return func(o *Options) { o.Hook = h }
}

// WithApplianceHook sets the hook that tells the state of the appliance.
func WithApplianceHook(h *condition.Hook) Option {
	return func(o *Options) { o.ApplianceHook = h }
}

// WithLaunched sets when Blitz was launched. Zero, or no call, means when the
// generator was made.
func WithLaunched(t time.Time) Option {
	return func(o *Options) { o.Launched = t }
}

// WithLocalUsers tells that the environment has no domain, so that no user name can
// have one.
func WithLocalUsers(local bool) Option {
	return func(o *Options) { o.LocalUsers = local }
}

// WithFlows sets the connections that go through the appliance.
func WithFlows(x *traffic.Exporter) Option {
	return func(o *Options) { o.Flows = x }
}

// WithRequests sets the requests that a web server answers.
func WithRequests(q *traffic.Requests) Option {
	return func(o *Options) { o.Requests = q }
}

// WithSessions sets the connections that a database has.
func WithSessions(s *traffic.Sessions) Option {
	return func(o *Options) { o.Sessions = s }
}

// NewOptions applies opts over the zero Options.
func NewOptions(opts ...Option) Options {
	var o Options
	for _, opt := range opts {
		opt(&o)
	}
	if o.Launched.IsZero() {
		o.Launched = time.Now()
	}
	return o
}
