// Package main is the main package for the Bindplane Loader.
package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/observiq/blitz/coordination"
	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/generator/count"
	"github.com/observiq/blitz/generator/filegen/embeddedlibrary"
	gennop "github.com/observiq/blitz/generator/nop"
	"github.com/observiq/blitz/generator/winevt"
	"github.com/observiq/blitz/internal/build"
	"github.com/observiq/blitz/internal/config"
	"github.com/observiq/blitz/internal/control"
	"github.com/observiq/blitz/internal/datagen"
	"github.com/observiq/blitz/internal/dispatch"
	"github.com/observiq/blitz/internal/envshare"
	"github.com/observiq/blitz/internal/logging"
	"github.com/observiq/blitz/internal/plugins"
	"github.com/observiq/blitz/internal/runtime"
	"github.com/observiq/blitz/internal/service"
	"github.com/observiq/blitz/internal/telemetry/logs"
	"github.com/observiq/blitz/internal/telemetry/metrics"
	"github.com/observiq/blitz/internal/telemetry/traces"
	"github.com/observiq/blitz/output"
	fileout "github.com/observiq/blitz/output/file"
	flowout "github.com/observiq/blitz/output/flow"
	hecout "github.com/observiq/blitz/output/hec"
	"github.com/observiq/blitz/output/nop"
	otlpgrpc "github.com/observiq/blitz/output/otlp_grpc"
	promrw "github.com/observiq/blitz/output/promrw"
	"github.com/observiq/blitz/output/promscrape"
	sseout "github.com/observiq/blitz/output/sse"
	stdoutout "github.com/observiq/blitz/output/stdout"
	syslogout "github.com/observiq/blitz/output/syslog"
	"github.com/observiq/blitz/output/tcp"
	"github.com/observiq/blitz/output/udp"
	"github.com/observiq/blitz/telemetry"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"github.com/spf13/viper"
	"go.uber.org/zap"
)

var (
	configFile string
	// cliFlags is rootCmd's flag set, held apart so run can read it without
	// an initialization cycle through rootCmd.
	cliFlags *pflag.FlagSet
	rootCmd  = &cobra.Command{
		Use:   "blitz",
		Short: "The last, best, most magnificent telemetry generation/simulation tool anyone will ever need",
		Long:  "Blitz is the last, best, most magnificent telemetry generation/simulation tool anyone will ever need.",
		RunE:  run,
	}
)

func init() {
	cliFlags = rootCmd.PersistentFlags()

	// Add config file flag
	rootCmd.PersistentFlags().StringVar(&configFile, "config", "", "path to configuration file")

	// Bind all configuration overrides to flags
	for _, override := range config.DefaultOverrides() {
		if err := override.Bind(rootCmd.PersistentFlags()); err != nil {
			fmt.Printf("Failed to bind override %s: %s", override.Field, err.Error())
			os.Exit(1)
		}
	}

	// Add version command
	rootCmd.AddCommand(&cobra.Command{
		Use:   "version",
		Short: "Print version information",
		Run: func(cmd *cobra.Command, args []string) {
			info := build.GetInfo()
			jsonData, err := json.MarshalIndent(info, "", "  ")
			if err != nil {
				fmt.Printf("Failed to marshal version info: %s\n", err.Error())
				os.Exit(1)
			}
			fmt.Println(string(jsonData))
		},
	})

	// Add completion command. The value lists are registered on the root,
	// since TAB runs the hidden __complete command, not this one.
	rootCmd.AddCommand(newCompletionCommand())
	registerFlagCompletions(rootCmd)

	// Add library command group
	rootCmd.AddCommand(newLibraryCommand())

	// Add the command group for a running blitz
	rootCmd.AddCommand(newControlCommand())

	// Add the command that measures how much a target takes
	rootCmd.AddCommand(newCapacityCommand())
}

func main() {
	if err := rootCmd.Execute(); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(exitCode(err))
	}
}

func run(*cobra.Command, []string) error { return runBlitz(nil) }

// runBlitz runs until the configuration, a signal or the measurement ends it. Measured
// is nil for a run at the configured load.
func runBlitz(measured *capacityMode) (failure error) {
	// Mark process start so the blitz.startup.duration metric can measure the
	// full standalone startup: config load, provider construction, output
	// wiring, and bringing every generator up.
	startTime := time.Now()
	launched := runClock.Now() // when the simulated machines boot

	path := configFile
	cfg, err := loadConfig(viper.GetViper(), path)
	if err != nil {
		return err
	}
	// A reload compares with this, so it has to stay as the file has it.
	started := *cfg
	started.Generators = slices.Clone(cfg.Generators)
	cfg.ResolveExpandedSeeds()
	newLogger := logging.NewLogger
	if measured != nil {
		if err := measured.prepare(cfg); err != nil {
			return err
		}
		newLogger = logging.NewStderrLogger // Stdout is for the report.
	}

	if err := cfg.Validate(); err != nil {
		return fmt.Errorf("failed to validate config: %w", err)
	}
	if measured != nil {
		defer measured.closeReport()
		if err := measured.openReport(); err != nil {
			return err
		}
	}

	logger, err := newLogger(cfg.Logging)
	if err != nil {
		return fmt.Errorf("failed to initialize logger: %w", err)
	}
	defer func() { _ = logger.Sync() }()

	restartSignal, reloadSignal, stopSignals := catchSignals(logger)
	defer stopSignals()

	// Create signal context for graceful shutdown.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Build blitz's self-telemetry bundle. The log provider is constructed and
	// the logger bridged FIRST, before any startup logging, so every line from
	// here on is exported when log export is enabled. blitz bridges the logger
	// once, here at the process entry point, and shares the bridged logger with
	// every component; components do not re-bridge, since a bridged zap logger
	// propagates to the child loggers they derive. Metrics leave the provider
	// nil so they fall back to the process-global Prometheus provider that
	// setupMetrics installs.
	tel := embed.TelemetrySettings{PerBatchSpans: cfg.Telemetry.Traces.PerBatchSpans}
	logExportEnabled := cfg.Telemetry.Logs.OTLPEndpoint != ""
	if logExportEnabled {
		otlpLogs, lerr := logs.NewOTLP(ctx, cfg.Telemetry.Logs.OTLPEndpoint, cfg.Telemetry.Logs.Insecure)
		if lerr != nil {
			logger.Error("Failed to enable self-telemetry log export", zap.Error(lerr))
			return lerr
		}
		defer func() { _ = otlpLogs.Shutdown(context.Background()) }()
		tel.LoggerProvider = otlpLogs.Provider()
	}
	logger = tel.BridgedLogger(logger)
	tel.Logger = logger

	logger.Info("blitz started")
	if logExportEnabled {
		logger.Info("self-telemetry log export enabled",
			zap.String("endpoint", cfg.Telemetry.Logs.OTLPEndpoint))
	}

	// Emit Warn-level banners for any deprecated generator types
	// configured by the user. Fires once per startup, not per record.
	config.LogGeneratorDeprecations(logger, cfg)
	config.LogRemovedSettings(logger, cfg)

	stopMetrics, err := setupMetrics(ctx, cfg, logger)
	if err != nil {
		logger.Error("Failed to setup metrics", zap.Error(err))
		return err
	}
	defer stopMetrics()

	// Listen for OS signals
	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		sig := <-sigChan
		logger.Info("Received signal, initiating graceful shutdown", zap.String("signal", sig.String()))
		cancel()
	}()

	// Trace export is opt-in via the telemetry.traces config: when an OTLP
	// endpoint is set, spans export there; otherwise the nil TracerProvider
	// means spans are created but dropped by the global no-op provider.
	if cfg.Telemetry.Traces.OTLPEndpoint != "" {
		otlpTraces, terr := traces.NewOTLP(ctx, cfg.Telemetry.Traces.OTLPEndpoint, cfg.Telemetry.Traces.Insecure)
		if terr != nil {
			logger.Error("Failed to enable self-telemetry trace export", zap.Error(terr))
			return terr
		}
		defer func() { _ = otlpTraces.Shutdown(context.Background()) }()
		tel.TracerProvider = otlpTraces.Provider()
		logger.Info("self-telemetry trace export enabled",
			zap.String("endpoint", cfg.Telemetry.Traces.OTLPEndpoint))
	}

	// Take the socket or the port of the controller now, so that a run that cannot have
	// it fails before it does anything. Requests wait until the generators run.
	var controller *control.Server
	if cfg.Control.Enabled {
		if controller, err = control.Listen(ctx, cfg.Control, logger); err != nil {
			logger.Error("Failed to start the controller", zap.Error(err))
			return err
		}
		defer controller.Stop()
	}

	// Plugins start before there is an environment, because one can contribute to
	// it. They stop last, because outputs can still have records for them.
	var settled map[string]string
	if buildsEnvironment(cfg) { // the settings of the others are not used
		settled = cfg.Environment.Settled()
	}
	loaded, err := plugins.Launch(ctx, cfg.Plugins, plugins.Options{
		Logger: logger, MeterProvider: tel.MeterProvider, SharedSeed: pluginSeed(cfg), Settled: settled,
		Restart: pluginRestarts, Clock: runClock,
	})
	if err != nil {
		return pluginError(ctx, logger, nil, err)
	}
	stopPlugins := sync.OnceFunc(func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer stopCancel()
		if stopErr := loaded.Stop(stopCtx); stopErr != nil {
			logger.Warn("plugins did not stop in order", zap.Error(stopErr))
		}
	})
	defer stopPlugins()

	if measured != nil {
		if err := measured.askForACK(ctx, logger, cfg); err != nil {
			return err
		}
	}

	// Build outputs; fan out to all when more than one is configured.
	outputs, err := newRunOutputs(logger, cfg, loaded, tel)
	if err != nil {
		return err
	}
	// Until the service starts and owns the outputs, a failed startup step
	// stops them here, so no connection or fan-out goroutine outlives it.
	serviceOwnsOutputs := false
	defer func() {
		if serviceOwnsOutputs {
			return
		}
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer stopCancel()
		if stopErr := outputs.Stop(stopCtx); stopErr != nil {
			logger.Warn("failed to stop outputs after startup failure", zap.Error(stopErr))
		}
	}()

	if measured != nil {
		if err := measured.attach(outputs, len(cfg.Plugins) > 0); err != nil {
			return err
		}
	}

	// Build the simulated identity environment once, up front, so every
	// generator resolves its host identity from the same fleet.
	// A coordinated instance takes the one its simulation shares, so it first
	// joins the others. It leaves them once its generators have stopped.
	node, err := dispatch.NewCoordination(logger, cfg.Coordination, tel)
	if err != nil {
		logger.Error("Failed to set up coordination", zap.Error(err))
		return err
	}
	var env *datagen.Environment
	load := envshare.NewLoad(node) // nil without coordination
	if load != nil {
		load.Clock = runClock
	}
	contributions := loaded.Contributor(ctx)
	var contributor datagen.Contributor // stays nil without contributions
	if contributions != nil {
		contributor = contributions
	}
	if node == nil {
		env, err = dispatch.BuildEnvironmentWith(ctx, logger, cfg.Environment, cfg.EffectiveGenerators(), contributor)
	} else {
		defer stopCoordination(logger, node)
		defer func() { failure = withReason(node, failure) }()
		err = node.Start(ctx)
		if err == nil {
			// The node ends by itself when an earlier process turns out to have
			// this instance's name. Two of them must not generate.
			go func() {
				<-node.Done()
				cancel()
			}()
			env, err = dispatch.SharedEnvironment(ctx, logger, load, cfg, launched, contributor)
		} else {
			err = fmt.Errorf("join the simulation: %w", err)
		}
	}
	if err != nil && ctx.Err() != nil && (node == nil || node.Err() == nil) {
		logger.Info("blitz was stopped before it had a simulated environment")
		return nil
	}
	if err != nil {
		logger.Error("Failed to build simulated environment", zap.Error(err))
		return err
	}
	dispatch.SetLaunched(env, node != nil, launched)
	outputs.SetLaunched(env.Booted())

	if contributions != nil && !contributions.Used() {
		logger.Warn("the simulated environment comes from another instance or an earlier run, so it does not have what this instance's plugins contribute to it. "+
			"Every plugin still gets the whole environment",
			zap.String("provider", cfg.Coordination.EnvironmentProvider))
	}

	conds, err := dispatch.ConditionsOf(logger, runClock, env)
	if err != nil { // safety net: building the environment checks the same
		logger.Error("Failed to follow the simulated machines", zap.Error(err))
		return err
	}
	if load != nil {
		conds.ShareRates(ctx, logger, load, cfg.Coordination.Instance)
		if err := load.TakeOver(); err != nil {
			logger.Error("Failed to take part in the simulation", zap.Error(err))
			return err
		}
	}

	producers, err := newProducers(loaded, outputs, tel)
	if err != nil {
		return fmt.Errorf("connect plugins: %w", err)
	}
	var pluginSignals []telemetry.Type
	if producers != nil {
		pluginSignals = producers.Signals()
	}
	if outputs.translators != nil {
		pluginSignals = append(pluginSignals, outputs.translators.Signals()...)
	}

	// Configure generators
	effectiveGens := cfg.EffectiveGenerators()

	// Fail fast on a signal mismatch, reporting every orphan at once: a
	// generated signal with no accepting output, or an output that accepts no
	// generated signal.
	genTypes := make([]config.GeneratorType, 0, len(effectiveGens))
	for _, g := range effectiveGens {
		genTypes = append(genTypes, g.Type)
	}
	if err := dispatch.ValidateSignalCompat(genTypes, outputs.signals, pluginSignals...); err != nil {
		logger.Error("output/generator signal mismatch", zap.Error(err))
		return fmt.Errorf("signal compatibility: %w", err)
	}

	var made []telemetry.Type // by the generators
	for _, t := range genTypes {
		made = append(made, dispatch.SignalsFor(t)...)
	}
	if outputs.plugins != nil {
		if err := outputs.plugins.CheckUse(made, producers); err != nil {
			logger.Error("An output plugin has nothing to do", zap.Error(err))
			return err
		}
	}

	var generators []embed.ProducerModule
	var counts finiteCounts
	// generator.count is run-level: next to a generators: list it bounds the
	// whole run and takes precedence over entry counts.
	if len(cfg.Generators) > 0 && cfg.Generator.Count > 0 {
		counts.limitRun(cfg.Generator.Count)
		logger.Info("Finite generation enabled",
			zap.Int("count", cfg.Generator.Count),
			zap.String("onFinish", cfg.OnFinish))
	}

	ordinals := map[config.GeneratorType]int{}
	for i, genCfg := range effectiveGens {
		// Same-type entries take successive ordinals so each describes its own host.
		gen, genErr := createGenerator(logger, genCfg, ordinals[genCfg.Type], outputs.consumers(string(genCfg.Type), tel), env, conds, tel)
		ordinal := ordinals[genCfg.Type]
		ordinals[genCfg.Type]++
		if genErr != nil {
			logger.Error("Failed to create generator",
				zap.String("type", string(genCfg.Type)),
				zap.Error(genErr))
			return genErr
		}

		// A replay is finite: bound it to its line count, or to its count
		// when that is lower, so the run ends at the end of the input. A
		// run-level count takes precedence over the entry's, as for any
		// generator, so only the line count can lower it.
		// Validation keeps a replay the only generator, so it owns the run.
		entryCount := genCfg.Count
		if r, ok := gen.(interface{ ReplayCount() (int, error) }); ok {
			lines, err := r.ReplayCount()
			if err != nil {
				return fmt.Errorf("resolve replay input: %w", err)
			}
			if lines > 0 && producers != nil {
				return errors.New("filegen replay must be the only source of records, and a plugin makes some too")
			}
			if lines > 0 && (entryCount <= 0 || lines < entryCount) {
				entryCount = lines
			}
			if lines > 0 && counts.run != nil && lines < cfg.Generator.Count {
				counts.limitRun(lines)
				logger.Info("Replay lowers the run's count to its line count",
					zap.Int("from", cfg.Generator.Count), zap.Int("count", lines))
			}
			if lines > 0 {
				waitForClient(gen, outputs.builtIn)
			}
		}

		// Set up finite generation count tracker
		entry, entryField := "", zap.Skip()
		if len(effectiveGens) > 1 {
			entry = fmt.Sprintf("generators[%d] (%s)", i, genCfg.Type)
			entryField = zap.String("entry", entry)
		}
		if c := counts.forEntry(entry, entryCount); c != nil {
			if c != counts.run {
				logger.Info("Finite generation enabled",
					entryField,
					zap.Int("count", entryCount),
					zap.String("onFinish", cfg.OnFinish))
			}
			if s, ok := gen.(interface{ SetCountTracker(*count.Tracker) }); ok {
				s.SetCountTracker(c.tracker)
				canGoOn := conds.CanGoOn(genCfg, ordinal)
				for _, signal := range dispatch.SignalsFor(genCfg.Type) {
					c.sources.Add(func() error {
						if !canGoOn() {
							return errMachinesDown
						}
						return outputs.plugins.Stuck(signal)
					})
				}
				c.drawn = true
			}
		}

		generators = append(generators, gen)
	}
	if producers != nil {
		// Plugins share the count of the run, which is also that of a singular
		// generator. The count of an entry in generators: is for that entry alone.
		shared := counts.run
		if len(cfg.Generators) == 0 && len(counts.all) > 0 {
			shared = counts.all[0]
		}
		if shared != nil {
			shared.drawn = true
			producers.SetCountTracker(shared.tracker)
		}
		if err := producers.CheckCount(len(made) > 0); err != nil {
			logger.Error("The run could never end", zap.Error(err))
			return err
		}
		if shared != nil {
			producers.JoinCount(shared.sources)
		}
		generators = append(generators, producers)
	}

	counts.dropUnused(logger)

	svc, err := service.New(logger, generators, outputs, tel)
	if err != nil {
		logger.Error("Failed to create service", zap.Error(err))
		return err
	}

	if err := runPlugins(ctx, loaded, env, node); err != nil {
		return pluginError(ctx, logger, node, err)
	}

	if err := svc.Start(); err != nil {
		logger.Error("Failed to start service", zap.Error(err))
		return err
	}
	serviceOwnsOutputs = true

	ctl := newController(logger, cfg, generators, outputs, &counts, &started, path)
	if measured == nil { // Otherwise a reload would change the load in the middle of it.
		go followSignals(ctx, logger, ctl, restartSignal, reloadSignal)
	}
	if controller != nil {
		controller.Serve(ctl)
	}

	// Record process-level startup latency (best effort; a metric-build failure
	// must not fail startup). Per-module and session startup are recorded by the
	// runtime.
	if lifecycleMetrics, merr := runtime.NewMetrics(tel.MeterProvider); merr == nil {
		lifecycleMetrics.BlitzStartupDurationHistogram.Record(ctx, runtime.DurationMillis(time.Since(startTime)))
	}

	var runErr error
	if measured != nil {
		runErr = measured.measure(ctx, logger, ctl)
	} else if runErr = waitForFinish(ctx, logger, runClock, &counts, cfg.OnFinish, nil); runErr != nil {
		logger.Error("Generation count can never be reached, exiting", zap.Error(runErr))
	}

	if controller != nil {
		controller.Stop() // Before what it changes.
	}
	stopErr := svc.Stop()
	stopPlugins()
	if measured != nil && runErr == nil {
		runErr = measured.print()
	}
	if stopErr != nil {
		logger.Error("Failed to stop service", zap.Error(stopErr))
		return errors.Join(runErr, stopErr)
	}

	if len(counts.all) > 0 && runErr == nil {
		logger.Info("Telemetry generation completed",
			zap.Any("generators", genTypes),
			zap.Int64("records_delivered", counts.delivered()))
	}

	if node == nil || node.Err() == nil {
		logger.Info("blitz shutdown complete")
	}
	return runErr
}

// withReason returns err, with which a run ended, together with why the node ended by
// itself, if it did. That stops the run, so err is often only what followed from it.
func withReason(node *coordination.Node, err error) error {
	reason := node.Err()
	if reason == nil || errors.Is(err, coordination.ErrDuplicateInstance) {
		return err
	}
	return errors.Join(fmt.Errorf("stopped generating: %w", reason), err)
}

// errMachinesDown is why a generator can never send again.
var errMachinesDown = errors.New("every machine is down for good")

func stopCoordination(logger *zap.Logger, node *coordination.Node) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := node.Stop(ctx); err != nil {
		logger.Warn("failed to leave the simulation cleanly", zap.Error(err))
	}
}

// buildsEnvironment reports whether the environment settings of this instance count.
func buildsEnvironment(cfg *config.Config) bool {
	c := cfg.Coordination
	return !c.Enabled() || c.Instance == c.EnvironmentProvider
}

// pluginSeed returns the seed that plugins derive their own from. It is the one of
// the environment, unless another instance builds that.
func pluginSeed(cfg *config.Config) int64 {
	if buildsEnvironment(cfg) {
		return cfg.Environment.ResolveSharedSeed()
	}
	env := cfg.Environment // A copy, since the settings of this instance are not used.
	return env.ResolveSharedSeed()
}

// runPlugins gives the plugins the finished environment and starts them. Node is nil
// for an instance that runs alone.
func runPlugins(ctx context.Context, loaded *plugins.Set, env *datagen.Environment, node *coordination.Node) error {
	if len(loaded.Plugins()) == 0 {
		return nil
	}
	snapshot, err := plugins.Context(env)
	if err != nil {
		return err // Safety net: the wire carries every environment that Build returns.
	}
	if node == nil {
		return loaded.Run(ctx, snapshot, nil) // Not node, which would be a Mesh that is not nil.
	}
	return loaded.Run(ctx, snapshot, node)
}

// pluginError reports why plugins did not start. A request to stop in the
// meantime is no failure, or systemd would count one. A node that ended by itself
// is one, although it cancels ctx too. Node is nil without coordination.
func pluginError(ctx context.Context, logger *zap.Logger, node *coordination.Node, err error) error {
	if node != nil && node.Err() != nil {
		err = errors.Join(node.Err(), err)
	} else if ctx.Err() != nil {
		logger.Info("blitz was stopped while plugins were starting")
		return nil
	}
	logger.Error("Failed to start plugins", zap.Error(err))
	return fmt.Errorf("start plugins: %w", err)
}

func createGenerator(logger *zap.Logger, genCfg config.Generator, ordinal int, consumers dispatch.EmbedConsumers, env *datagen.Environment, conds *dispatch.Conditions, tel embed.TelemetrySettings) (embed.ProducerModule, error) {
	// Standalone-CLI-only generator types that dispatch.ForEmbed does not
	// construct (winevt is deprecated for embed; nop yields no records).
	// All other generators delegate to dispatch.ForEmbed so the
	// construction logic lives in exactly one place.
	switch genCfg.Type {
	case config.GeneratorTypeNop:
		gen, err := gennop.New(logger)
		return nilOnError(gen, err)
	case config.GeneratorTypeWinevt:
		gen, err := winevt.New(logger, genCfg.Winevt.Workers, genCfg.Winevt.Rate, consumers.LogConsumer, tel)
		return nilOnError(gen, err)
	}

	// All remaining (embed-eligible) types go through the canonical
	// dispatch.ForEmbed path; ForEmbed rejects with a clear message when an
	// output doesn't support a signal the configured generator needs.
	// Pass the embedded library so an embed_library build resolves package
	// sources; without the tag FS() is empty and resolution uses disk.
	return dispatch.ForEmbedAt(logger, genCfg, ordinal, consumers, embeddedlibrary.FS(), env, conds, tel)
}

// waitForClient lets a replay wait for the first client if clients connect to out. Next to
// others, such an output is behind a fan-out, and there is no wait.
func waitForClient(replay embed.ProducerModule, out output.Output) {
	server, serves := out.(interface {
		Connected() (bool, <-chan struct{})
	})
	waiter, waits := replay.(interface {
		WaitForClient(func() (bool, <-chan struct{}))
	})
	if serves && waits {
		waiter.WaitForClient(server.Connected)
	}
}

// nilOnError returns a just-constructed generator, or nil on error, so that a nil
// pointer never looks like a generator.
func nilOnError[T embed.ProducerModule](gen T, err error) (embed.ProducerModule, error) {
	if err != nil {
		return nil, err
	}
	return gen, nil
}

// setupMetrics serves the metrics until stop is called.
func setupMetrics(ctx context.Context, cfg *config.Config, logger *zap.Logger) (stop func(), err error) {
	addr := net.JoinHostPort("0.0.0.0", strconv.Itoa(cfg.Metrics.Port))
	logger.Info("starting metrics server", zap.String("addr", addr))

	// Listen here and not in the goroutine, so that a port that is taken ends the run
	// before it generates anything.
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		if portTaken(err) {
			return nil, fmt.Errorf("something else uses the port of the metrics endpoint %s, so set another one with metrics.port: %w", addr, err)
		}
		return nil, fmt.Errorf("listen on %s for the metrics endpoint (metrics.port): %w", addr, err)
	}
	server := &http.Server{
		Handler:           promhttp.Handler(),
		IdleTimeout:       5 * time.Second,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       5 * time.Second,
		WriteTimeout:      5 * time.Second,
	}
	stop = func() {
		_ = server.Close()
		_ = listener.Close() // The server knows it only once it serves.
	}

	prometheus, err := metrics.NewPrometheus()
	if err != nil {
		stop()
		return nil, fmt.Errorf("new prometheus: %w", err)
	}

	if err := prometheus.Start(ctx); err != nil {
		stop()
		return nil, fmt.Errorf("start prometheus exporter: %w", err)
	}

	go func() {
		if err := server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
			logger.Error("http server", zap.Error(err))
		}
	}()

	logger.Info("metrics server started")

	return stop, nil
}

// portTaken reports whether err says that another socket has the port. Windows has a
// number of its own for that, WSAEADDRINUSE.
func portTaken(err error) bool {
	return errors.Is(err, syscall.EADDRINUSE) || errors.Is(err, syscall.Errno(10048))
}

// buildOutput constructs a single output from its config.
func buildOutput(logger *zap.Logger, out config.Output, tel embed.TelemetrySettings) (output.Output, error) {
	var inst output.Output
	var err error
	switch out.Type {
	case config.OutputTypeNop:
		inst, err = nop.New(logger, tel)
		if err != nil {
			logger.Error("Failed to create NOP output", zap.Error(err))
			return nil, err
		}
	case config.OutputTypeStdout:
		inst, err = stdoutout.New(logger,
			stdoutout.WithFlushInterval(out.Stdout.FlushInterval),
			stdoutout.WithTelemetry(tel),
		)
		if err != nil {
			logger.Error("Failed to create stdout output", zap.Error(err))
			return nil, err
		}
	case config.OutputTypeTCP:
		var tlsConfig *tls.Config
		if out.TCP.EnableTLS {
			var tlsErr error
			tlsConfig, tlsErr = out.TCP.TLS.Convert()
			if tlsErr != nil {
				logger.Error("Failed to convert TLS config for TCP output", zap.Error(tlsErr))
				return nil, tlsErr
			}
		}
		inst, err = tcp.New(
			logger,
			out.TCP.Host,
			strconv.Itoa(out.TCP.Port),
			out.TCP.Workers,
			tlsConfig,
			tel,
		)
		if err != nil {
			logger.Error("Failed to create TCP output", zap.Error(err))
			return nil, err
		}
	case config.OutputTypeUDP:
		inst, err = udp.New(
			logger,
			out.UDP.Host,
			strconv.Itoa(out.UDP.Port),
			out.UDP.Workers,
			tel,
		)
		if err != nil {
			logger.Error("Failed to create UDP output", zap.Error(err))
			return nil, err
		}
	case config.OutputTypeSyslog:
		var tlsConfig *tls.Config
		if out.Syslog.EnableTLS {
			tlsSettings := out.Syslog.TLS
			if strings.ToLower(string(out.Syslog.Transport)) != string(config.SyslogTransportTCP) && tlsSettings.MinTLSVersion == "" {
				// An unset version means TLS 1.3, which DTLS does not have.
				tlsSettings.MinTLSVersion = config.TLSVersion12
			}
			var tlsErr error
			tlsConfig, tlsErr = tlsSettings.Convert()
			if tlsErr != nil {
				logger.Error("Failed to convert TLS config for Syslog output", zap.Error(tlsErr))
				return nil, tlsErr
			}
		}
		sysCfg := syslogout.Config{
			Host:             out.Syslog.Host,
			Port:             out.Syslog.Port,
			Transport:        syslogout.Transport(strings.ToLower(string(out.Syslog.Transport))),
			RFC:              syslogout.RFCMode(out.Syslog.RFC),
			Workers:          out.Syslog.Workers,
			Facility:         out.Syslog.Facility,
			AppName:          out.Syslog.AppName,
			Hostname:         out.Syslog.Hostname,
			ProcID:           out.Syslog.ProcID,
			MsgID:            out.Syslog.MsgID,
			MaxDatagramBytes: out.Syslog.MaxDatagramBytes,
			TLSConfig:        tlsConfig,
			Telemetry:        tel,
		}
		inst, err = syslogout.New(logger, sysCfg)
		if err != nil {
			logger.Error("Failed to create Syslog output", zap.Error(err))
			return nil, err
		}
	case config.OutputTypeOTLPGrpc:
		opts := []otlpgrpc.OTLPGrpcOption{
			otlpgrpc.WithHost(out.OTLPGrpc.Host),
			otlpgrpc.WithPort(strconv.Itoa(out.OTLPGrpc.Port)),
			otlpgrpc.WithWorkers(out.OTLPGrpc.Workers),
			otlpgrpc.WithBatchTimeout(out.OTLPGrpc.BatchTimeout),
		}
		if out.OTLPGrpc.RequestTimeout > 0 {
			opts = append(opts, otlpgrpc.WithRequestTimeout(out.OTLPGrpc.RequestTimeout))
		}
		if out.OTLPGrpc.MaxQueueSize > 0 {
			opts = append(opts, otlpgrpc.WithMaxQueueSize(out.OTLPGrpc.MaxQueueSize))
		}
		if out.OTLPGrpc.MaxExportBatchSize > 0 {
			opts = append(opts, otlpgrpc.WithMaxExportBatchSize(out.OTLPGrpc.MaxExportBatchSize))
		}
		opts = append(opts, otlpgrpc.WithTelemetry(tel))
		if out.OTLPGrpc.EnableTLS {
			var tlsConfig *tls.Config
			tlsConfig, err = out.OTLPGrpc.TLS.Convert()
			if err != nil {
				logger.Error("Failed to convert TLS config for OTLP gRPC output", zap.Error(err))
				return nil, err
			}
			opts = append(opts, otlpgrpc.WithTLSConfig(tlsConfig))
		}
		inst, err = otlpgrpc.New(logger, opts...)
		if err != nil {
			logger.Error("Failed to create OTLP gRPC output", zap.Error(err))
			return nil, err
		}
	case config.OutputTypeFile:
		rot := fileout.RotationOptions{
			MaxSizeMB:  out.File.Rotation.MaxSizeMB,
			MaxBackups: out.File.Rotation.MaxBackups,
			MaxAgeDays: out.File.Rotation.MaxAgeDays,
			Compress:   out.File.Rotation.Compress,
			LocalTime:  out.File.Rotation.LocalTime,
		}
		inst, err = fileout.New(
			logger,
			out.File.Path,
			out.File.Workers,
			rot,
			tel,
		)
		if err != nil {
			logger.Error("Failed to create File output", zap.Error(err))
			return nil, err
		}
	case config.OutputTypeHEC:
		hecOpts := []hecout.Option{
			hecout.WithHost(out.HEC.Host),
			hecout.WithPort(strconv.Itoa(out.HEC.Port)),
			hecout.WithToken(out.HEC.Token),
			hecout.WithWorkers(out.HEC.Workers),
			hecout.WithBatchSize(out.HEC.BatchSize),
			hecout.WithBatchTimeout(out.HEC.BatchTimeout),
			hecout.WithEventFormat(out.HEC.EventFormat),
			hecout.WithEnableACK(out.HEC.EnableACK),
			hecout.WithACKPollInterval(out.HEC.ACKPollInterval),
			hecout.WithACKTimeout(out.HEC.ACKTimeout),
			hecout.WithMaxRetries(out.HEC.MaxRetries),
			hecout.WithSource(out.HEC.Source),
			hecout.WithSourceType(out.HEC.SourceType),
			hecout.WithIndex(out.HEC.Index),
			hecout.WithCompression(out.HEC.Compression),
			hecout.WithMaxContentLength(out.HEC.MaxContentLength),
			hecout.WithEnableTLS(out.HEC.EnableTLS),
			hecout.WithTelemetry(tel),
		}
		if out.HEC.EnableTLS {
			var tlsConfig *tls.Config
			tlsConfig, err = out.HEC.TLS.Convert()
			if err != nil {
				logger.Error("Failed to convert TLS config for HEC output", zap.Error(err))
				return nil, err
			}
			hecOpts = append(hecOpts, hecout.WithTLSConfig(tlsConfig))
		}
		inst, err = hecout.New(logger, hecOpts...)
		if err != nil {
			logger.Error("Failed to create HEC output", zap.Error(err))
			return nil, err
		}
	case config.OutputTypeFlow:
		f := out.Flow
		inst, err = flowout.New(logger, f.Host, strconv.Itoa(f.Port), flowout.Protocol(f.Protocol), f.Vendor, f.AgentIP, tel)
		if err != nil {
			logger.Error("Failed to create flow output", zap.Error(err))
			return nil, err
		}
	case config.OutputTypePrometheusRemoteWrite:
		rw := out.PrometheusRemoteWrite
		inst, err = promrw.New(rw.Endpoint, rw.Version, rw.BatchSize, rw.MaxBufferedSeries, rw.BatchTimeout, rw.Timeout, rw.Headers, tel, logger)
		if err != nil { // safety net: config validation rejects what New does
			logger.Error("Failed to create prometheus-remote-write output", zap.Error(err))
			return nil, err
		}
	case config.OutputTypePrometheusScrape:
		ps := out.PrometheusScrape
		inst, err = promscrape.New(ps.ListenAddress, ps.MetricsPath, ps.EmitTimestamps, ps.MetricExpiration, tel, logger)
		if err != nil {
			logger.Error("Failed to create prometheus-scrape output", zap.Error(err))
			return nil, err
		}
	case config.OutputTypeSSE:
		inst, err = sseout.New(context.Background(), out.SSE.ListenAddress, out.SSE.Path, tel)
		if err != nil {
			logger.Error("Failed to create sse output", zap.Error(err))
			return nil, err
		}
	default:
		logger.Error("Invalid output type", zap.String("type", string(out.Type)))
		return nil, fmt.Errorf("invalid output type: %s", out.Type)
	}
	return inst, nil
}

// buildOneOutput builds a single output; a var so tests can observe
// buildOutputs' cleanup of already-built outputs.
var buildOneOutput = buildOutput

// buildOutputs builds each output; wraps in MultiOutput when >1 (fan-out).
// It also returns per-output signals so validation sees each destination
// individually, catching an output that would receive nothing. In fan-out
// each is named by its list position, e.g. "outputs[1] (file)". If any build
// fails, the outputs already built are stopped before returning the error.
func buildOutputs(logger *zap.Logger, outs []config.Output, tel embed.TelemetrySettings) (output.Output, []dispatch.OutputSignals, error) {
	built := make([]output.FanOutChild, 0, len(outs))
	signals := make([]dispatch.OutputSignals, 0, len(outs))
	fail := func(err error) (output.Output, []dispatch.OutputSignals, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		for _, c := range built {
			if stopErr := c.Output.Stop(ctx); stopErr != nil {
				logger.Warn("failed to stop output after build failure", zap.Error(stopErr))
			}
		}
		return nil, nil, err
	}
	for i, oc := range outs {
		childTel := tel
		if len(outs) > 1 {
			childTel.MeterProvider = output.WithOutputPosition(tel.MeterProvider, fmt.Sprintf("outputs[%d]", i))
		}
		o, err := buildOneOutput(logger, oc, childTel)
		if err != nil {
			return fail(err)
		}
		built = append(built, output.FanOutChild{Type: string(oc.Type), Output: o})
		name := string(oc.Type)
		if len(outs) > 1 {
			name = fmt.Sprintf("outputs[%d] (%s)", i, oc.Type)
		}
		signals = append(signals, dispatch.OutputSignals{Name: name, Signals: o.SupportedTelemetry()})
	}
	if len(built) == 1 {
		return built[0].Output, signals, nil
	}
	logger.Info("multi-output fan-out enabled", zap.Int("outputs", len(built)))
	m, err := output.NewMultiOutput(logger, tel, built...)
	if err != nil {
		return fail(err)
	}
	return m, signals, nil
}

// consumersFor wraps an output's writers as the consumers ForEmbed takes, so
// metric-yielding (hostmetrics) and trace-yielding (traces) generators work
// standalone.
func consumersFor(out output.Output, tel embed.TelemetrySettings) dispatch.EmbedConsumers {
	consumers := dispatch.EmbedConsumers{}
	// The flow output implements FlowConsumer directly (it UDP-encodes flows),
	// so wire it through when the configured output supports flows.
	if fc, ok := out.(embed.FlowConsumer); ok {
		consumers.FlowConsumer = fc
	}
	// A fan-out takes whole batches, so one generator batch (a hostmetrics
	// scrape) is one queue slot per child and a burst never drops points on a
	// healthy output.
	if m, ok := out.(*output.MultiOutput); ok {
		consumers.LogConsumer, consumers.MetricConsumer, consumers.TraceConsumer = m, m, m
		return consumers
	}
	if lw, ok := out.(output.LogWriter); ok {
		consumers.LogConsumer = output.WriterAsLogConsumer(lw, tel)
	}
	if mw, ok := out.(output.MetricWriter); ok {
		consumers.MetricConsumer = output.WriterAsMetricConsumer(mw, tel)
	}
	if tw, ok := out.(output.TraceWriter); ok {
		consumers.TraceConsumer = output.WriterAsTraceConsumer(tw, tel)
	}
	return consumers
}

// readFile reads the config file at path into v, if there is one, and lets the BLITZ_
// env vars override it. It returns the content of the file.
func readFile(v *viper.Viper, path string) ([]byte, error) {
	// Configure Viper to handle env overrides. Only BLITZ_ env vars count, so
	// an unrelated variable such as OUTPUTS cannot replace or break the config.
	v.SetConfigType("yaml")
	v.SetEnvPrefix("BLITZ")
	v.SetEnvKeyReplacer(strings.NewReplacer(".", "_"))
	v.AutomaticEnv()

	// Read configuration file if provided. It is read once for both decoders, so
	// that they cannot see different versions of it.
	var raw []byte
	if path != "" {
		var err error
		if raw, err = os.ReadFile(path); err == nil { // #nosec G304 -- the user names the file
			err = v.ReadConfig(bytes.NewReader(raw))
		}
		if err != nil {
			return nil, fmt.Errorf("failed to read config file %s: %w", path, err)
		}
	}
	return raw, nil
}

// loadConfig decodes the CLI config from v (the config file at path,
// BLITZ_ env vars, and the flags init binds) with deprecated keys migrated
// and list entries given their type defaults. It can be called again to see
// what has changed, so it leaves the random seeds that ResolveExpandedSeeds
// picks to the caller.
func loadConfig(v *viper.Viper, path string) (*config.Config, error) {
	raw, err := readFile(v, path)
	if err != nil {
		return nil, err
	}

	config.MigrateDeprecatedKeys(v)

	if err := config.ValidateExclusiveOutputConfig(v, config.CLIExplicit(cliFlags)); err != nil {
		return nil, err
	}

	if err := config.ValidateExclusiveGeneratorConfig(v, config.CLIExplicit(cliFlags)); err != nil {
		return nil, err
	}

	cfg := config.NewConfig()
	if err := v.Unmarshal(cfg); err != nil {
		return nil, fmt.Errorf("failed to unmarshal config: %w", err)
	}

	if err := config.ApplyListDefaults(v, cfg); err != nil {
		return nil, fmt.Errorf("failed to apply list defaults: %w", err)
	}
	if err := config.ApplyPlugins(v, raw, cfg); err != nil {
		return nil, err
	}
	return cfg, nil
}
