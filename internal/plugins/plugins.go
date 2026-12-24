// Package plugins loads the plugins that a configuration lists: it finds their
// programs, starts them through internal/pluginhost, agrees on an interface
// version, and hands each one its seed and its settings.
//
// This is where a configuration turns into running programs, so it is a security
// boundary. Nothing runs that the configuration does not list, and find.go refuses
// a program that another user could have put there.
package plugins

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync"

	"github.com/jonboulle/clockwork"
	"github.com/observiq/blitz/internal/config"
	"github.com/observiq/blitz/internal/pluginhost"
	pluginv1 "github.com/observiq/blitz/proto/blitz/plugin/v1"
	"go.opentelemetry.io/otel/metric"
	"go.uber.org/zap"
	"google.golang.org/grpc"
)

// interfaceVersions are the versions of the plugin interface that Blitz speaks.
// None is ever removed.
var interfaceVersions = []uint32{1}

// Options configures Launch.
type Options struct {
	// Logger receives everything about plugins, and what they print. Nil discards it.
	Logger *zap.Logger
	// MeterProvider is where the plugin metrics go. Nil is the process global.
	MeterProvider metric.MeterProvider
	// SharedSeed is what the seed of a plugin without one of its own is derived
	// from. See config.EnvironmentConfig.ResolveSharedSeed.
	SharedSeed int64
	// Settled holds the surfaces that the user has set a value for elsewhere in the
	// configuration, with the name of the setting. A plugin that overrides one is an
	// error. See config.EnvironmentConfig.Settled.
	Settled map[string]string
	// Restart says what happens after a plugin fails. The zero value is the policy
	// that docs/plugin-interface.md promises.
	Restart pluginhost.RestartPolicy
	// Clock times the health checks and restarts. Nil is the real one.
	Clock clockwork.Clock
}

// Plugin is a plugin that has been started, together with its configuration.
type Plugin struct {
	*pluginhost.Plugin
	// Config is the entry of the plugins: list.
	Config config.Plugin
	// Seed is the seed for Contribute and Initialize.
	Seed int64
	// InterfaceVersion is the version that governs all calls.
	InterfaceVersion uint32
}

// Set is the plugins of a run, in the order of the configuration.
type Set struct {
	host     *pluginhost.Host // nil without plugins
	logger   *zap.Logger
	plugins  []*Plugin
	surfaces []Surface
	clock    clockwork.Clock

	// background holds the goroutines that tell plugins about the mesh. They run
	// until endLife.
	background sync.WaitGroup
	life       context.Context
	endLife    context.CancelFunc
}

// Launch finds and starts the plugins of a validated configuration and has each
// one describe itself. It returns once all of them have answered. When it fails,
// nothing keeps running, and the error covers every plugin that has a problem and
// every conflict between plugins. The same problems always give the same text.
//
// Between Launch and Run, the caller collects contributions to the environment.
func Launch(ctx context.Context, entries []config.Plugin, opts Options) (*Set, error) {
	if len(entries) == 0 {
		return &Set{}, nil
	}
	if opts.Logger == nil {
		opts.Logger = zap.NewNop()
	}
	if opts.Clock == nil {
		opts.Clock = clockwork.NewRealClock()
	}
	find, err := newFinder()
	if err != nil {
		return nil, err // Safety net, see newFinder.
	}
	// Every program is looked up before the first one runs.
	paths := make([]string, len(entries))
	err = each(entries, func(i int) (err error) {
		paths[i], err = find.find(entries[i].Name, entries[i].Path)
		return err
	})
	if err != nil {
		return nil, err
	}

	host, err := pluginhost.New(pluginhost.Options{
		Logger: opts.Logger, MeterProvider: opts.MeterProvider, CheckDescription: checkVersion, Restart: opts.Restart, Clock: opts.Clock,
	})
	if err != nil {
		return nil, err // Safety net: only a broken meter provider gets here.
	}
	s := &Set{host: host, logger: opts.Logger, clock: opts.Clock, plugins: make([]*Plugin, len(entries))}
	s.life, s.endLife = context.WithCancel(context.Background())
	err = each(entries, func(i int) error {
		launched, err := host.Launch(ctx, pluginhost.Spec{Path: paths[i], Args: entries[i].Args})
		if err != nil {
			return err
		}
		version, err := negotiate(interfaceVersions, launched.Description().GetInterfaceVersions())
		if err != nil {
			return err // Safety net: checkVersion has seen the same answer.
		}
		s.plugins[i] = &Plugin{
			Plugin: launched, Config: entries[i], Seed: pluginSeed(entries[i], opts.SharedSeed), InterfaceVersion: version,
		}
		return nil
	})
	// The surfaces are settled even after a failure, so that the user sees all
	// problems at once.
	candidates := make([]candidate, len(entries))
	for i, p := range s.plugins {
		candidates[i] = candidate{config: entries[i], plugin: p}
		if p != nil {
			candidates[i].desc = p.Description()
		}
	}
	surfaces, conflicts := resolve(candidates, opts.Settled)
	s.surfaces = surfaces
	if err = errors.Join(err, conflicts); err != nil {
		// Errors of this Stop would only hide why the launch failed.
		_ = s.Stop(context.WithoutCancel(ctx))
		return nil, err
	}

	for i, p := range s.plugins {
		opts.Logger.Info("plugin loaded",
			zap.String("plugin", p.Name()), zap.String("path", paths[i]),
			zap.String("version", p.Description().GetVersion()), zap.Uint32("interface_version", p.InterfaceVersion),
			zap.Int64("seed", p.Seed))
	}
	return s, nil
}

// each calls do for all entries at the same time. The errors come back in the
// order of the configuration, whichever happened first.
func each(entries []config.Plugin, do func(i int) error) error {
	errs := make([]error, len(entries))
	var wg sync.WaitGroup
	for i := range entries {
		wg.Go(func() {
			if err := do(i); err != nil {
				errs[i] = fmt.Errorf("plugins[%d] %q: %w", i, entries[i].Name, err)
			}
		})
	}
	wg.Wait()
	return errors.Join(errs...)
}

// Surfaces returns who contributes to which surface of the simulated environment,
// sorted by name. Surfaces that no plugin claims are not there.
func (s *Set) Surfaces() []Surface { return s.surfaces }

// Plugins returns the plugins in the order of the configuration.
func (s *Set) Plugins() []*Plugin { return s.plugins }

// Run initializes and starts the plugins with the finished environment, whose
// revision is 1. From then on it tells them when the other instances in mesh change,
// until Stop. Mesh is nil for an instance that runs alone. The caller leaves env as it
// is from now on.
//
// After an error some plugins may be running, so the caller calls Stop either way.
func (s *Set) Run(ctx context.Context, env *pluginv1.EnvironmentContext, mesh Mesh) error {
	entries := make([]config.Plugin, len(s.plugins))
	for i, p := range s.plugins {
		entries[i] = p.Config
	}
	if len(entries) == 0 {
		return nil
	}
	contexts := s.watch(env, mesh)
	first, _ := contexts.now()
	return each(entries, func(i int) error {
		p := s.plugins[i]
		err := p.Run(ctx, &pluginv1.InitializeRequest{
			EnvironmentContext: first, Config: p.Config.Settings.Struct(), Seed: p.Seed,
		})
		if err == nil && mesh != nil {
			s.background.Go(func() { s.follow(p, contexts, first.GetRevision()) })
		}
		return err
	})
}

// Stop stops all plugins, as pluginhost.Host.Stop does. Call it after everything
// that sends records to plugins or gets them from there has stopped, and after Run
// has returned.
func (s *Set) Stop(ctx context.Context) error {
	if s.host == nil {
		return nil
	}
	s.endLife()
	s.background.Wait() // Not for long, since the calls to plugins end with life.
	return s.host.Stop(ctx)
}

// pluginSeed returns the seed of an entry. Without one it follows from the shared
// seed and the name, so that plugins get different seeds, and each keeps its own
// when entries are added, removed or moved. It is never negative, because a
// negative seed in the configuration means "derive one".
func pluginSeed(entry config.Plugin, shared int64) int64 {
	if entry.Seed != nil && *entry.Seed >= 0 {
		return *entry.Seed
	}
	hash := sha256.Sum256(fmt.Appendf(nil, "blitz plugin seed %d %s", shared, entry.Name))
	return int64(binary.BigEndian.Uint64(hash[:]) & math.MaxInt64) // #nosec G115 -- the sign bit is cleared
}

// checkVersion refuses a plugin that speaks no version Blitz knows. It runs again
// after each restart, because the program may have been replaced.
func checkVersion(_ context.Context, _ grpc.ClientConnInterface, desc *pluginv1.DescribeResponse) error {
	_, err := negotiate(interfaceVersions, desc.GetInterfaceVersions())
	return err
}

// negotiate returns the highest version in both lists.
func negotiate(ours, theirs []uint32) (uint32, error) {
	if len(theirs) == 0 {
		return 0, errors.New("the plugin does not say which interface versions it supports")
	}
	best, found := uint32(0), false
	for _, version := range theirs {
		if slices.Contains(ours, version) && (!found || version > best) {
			best, found = version, true
		}
	}
	if found {
		return best, nil
	}
	advice := "use a newer plugin"
	if slices.Max(theirs) > slices.Max(ours) {
		advice = "use a newer Blitz"
	}
	return 0, fmt.Errorf("the plugin supports %s and this Blitz supports %s: %s", versions(theirs), versions(ours), advice)
}

func versions(list []uint32) string {
	list = slices.Compact(slices.Sorted(slices.Values(list)))
	text := strings.Trim(strings.ReplaceAll(fmt.Sprint(list), " ", ", "), "[]")
	if len(list) == 1 {
		return "interface version " + text
	}
	return "interface versions " + text
}
