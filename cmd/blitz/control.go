package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/internal/config"
	"github.com/observiq/blitz/internal/control"
	"github.com/observiq/blitz/internal/generator/pacing"
	"github.com/spf13/cobra"
	"github.com/spf13/viper"
	"go.uber.org/zap"
)

// The exit codes of blitz control, next to 0 and to 1 for a mistake in the command or
// the configuration.
const (
	exitUnreachable = 2
	exitRefused     = 3
)

// onlyHEC is why nothing of the other outputs can change.
const onlyHEC = "of the outputs, only hec can change while Blitz runs. For the others, change the configuration and restart Blitz"

// newController returns the controller of a run. Generators and outputs are those of cfg,
// in the same order. Started is cfg as it was read from path.
func newController(logger *zap.Logger, cfg *config.Config, generators []embed.ProducerModule, outputs *runOutputs, counts *finiteCounts, started *config.Config, path string) *control.Controller {
	opts := control.Options{
		Logger: logger,
		Counts: counts.status,
		Restart: func() error {
			if len(counts.all) == 0 {
				return errors.New("this run has no count that could start over, set generator.count")
			}
			counts.reset()
			return nil
		},
	}
	for i, g := range cfg.EffectiveGenerators() {
		e := control.Entry{Name: entryName("generator", i, len(cfg.Generators)), Type: string(g.Type)}
		if l, ok := generators[i].(interface{ Load() *pacing.Load }); ok {
			e.Target = control.Generator(l.Load())
		} else {
			e.Fixed = "this generator has no load that can change"
		}
		opts.Generators = append(opts.Generators, e)
	}
	if outputs.builtIn != nil {
		for i, o := range cfg.EffectiveOutputs() {
			e := control.Entry{Name: entryName("output", i, len(cfg.Outputs)), Type: string(o.Type)}
			if b, ok := outputs.entry(i).(control.BatchOutput); ok {
				e.Target = control.Output(b)
			} else {
				e.Fixed = onlyHEC
			}
			opts.Outputs = append(opts.Outputs, e)
		}
	}
	opts.Reload = func() (map[string]control.Change, error) { return reload(opts, started, path) }
	return control.New(opts)
}

// entryName returns the name of the entry at i of a list with n entries, or of the only
// one when there is no list.
func entryName(kind string, i, n int) string {
	if n == 0 {
		return kind
	}
	return fmt.Sprintf("%ss[%d]", kind, i)
}

// reload reads the configuration file again. It returns the load for the entries of opts
// that have one, if nothing else differs from what this run was started with.
func reload(opts control.Options, started *config.Config, path string) (map[string]control.Change, error) {
	if path == "" {
		return nil, errors.New("blitz was started without a configuration file")
	}
	cfg, err := loadConfig(viper.GetViper(), path)
	if err != nil {
		return nil, err
	}
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("failed to validate config: %w", err)
	}
	if paths := started.NeedRestart(cfg); len(paths) > 0 {
		return nil, fmt.Errorf("the configuration changes more than the load, which needs a restart of Blitz: %s", strings.Join(paths, ", "))
	}
	changes := map[string]control.Change{}
	for i, g := range cfg.EffectiveGenerators() {
		if e := opts.Generators[i]; e.Target != nil {
			changes[e.Name] = control.ChangeGenerator(g.Load())
		}
	}
	for i, e := range opts.Outputs {
		if e.Target != nil {
			hec := cfg.EffectiveOutputs()[i].HEC
			changes[e.Name] = control.ChangeOutput(hec.Workers, hec.BatchSize)
		}
	}
	return changes, nil
}

// followSignals lets SIGUSR1 restart the counts and SIGUSR2 reload the configuration
// until ctx ends.
func followSignals(ctx context.Context, logger *zap.Logger, ctl *control.Controller, restart, reload <-chan os.Signal) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-restart:
			logger.Info("Received SIGUSR1, resetting generation count")
			_, _ = ctl.Restart() // It logs why, if it refuses.
		case <-reload:
			logger.Info("Received SIGUSR2, reloading the configuration")
			_, _ = ctl.Reload()
		}
	}
}

// exitError is an error with an exit code of its own.
type exitError struct {
	error
	code int
}

func (e exitError) Unwrap() error { return e.error }

func exitCode(err error) int {
	if e := (exitError{}); errors.As(err, &e) {
		return e.code
	}
	return 1
}

// newControlCommand builds the blitz control group, which changes a running Blitz.
func newControlCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "control",
		Short: "Read and change the load of a running blitz",
		Long: `Read and change the load of a running blitz that has control.enabled set.

It finds blitz through the same control.* settings, so give it the same --config, flags
or environment variables. Every command prints the state of the run as JSON.

Exit codes: 0 done, 1 a mistake in the command or its configuration, 2 no blitz answers,
3 blitz refuses, and nothing has changed.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return cmd.Help() },
	}
	type request func(context.Context, *control.Client) (json.RawMessage, error)
	run := func(cmd *cobra.Command, do request) error {
		if _, err := readFile(viper.GetViper(), configFile); err != nil {
			return err
		}
		client, err := control.NewClient(cmd.Context(), config.ReadControl(viper.GetViper()), zap.NewNop())
		var answer json.RawMessage
		if err == nil {
			answer, err = do(cmd.Context(), client)
		}
		switch {
		case errors.Is(err, control.ErrUnreachable):
			return exitError{err, exitUnreachable}
		case errors.Is(err, control.ErrRefused):
			return exitError{err, exitRefused}
		case err != nil:
			return err
		}
		_, err = fmt.Fprintf(cmd.OutOrStdout(), "%s\n", strings.TrimSpace(string(answer)))
		return err
	}
	simple := func(name, short string, do request) *cobra.Command {
		return &cobra.Command{Use: name, Short: short, Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
			return run(cmd, do)
		}}
	}
	set := &cobra.Command{
		Use:   "set ENTRY.SETTING=VALUE...",
		Short: "Change workers and rate of generators, or workers and batchSize of hec outputs",
		Long: `Change the load. All changes of one command happen, or none does.

An entry is generator or output, or with a list generators[0] or outputs[0]. The status
command shows them. Quote the arguments, because brackets mean something to some shells.`,
		Example: `  blitz control set generator.rate=10ms generator.workers=4
  blitz control set 'generators[1].rate=100ms' 'outputs[0].batchSize=500'`,
		Args:              cobra.MinimumNArgs(1),
		ValidArgsFunction: cobra.NoFileCompletions,
		RunE: func(cmd *cobra.Command, args []string) error {
			changes, err := parseChanges(args)
			if err != nil {
				return err
			}
			return run(cmd, func(ctx context.Context, c *control.Client) (json.RawMessage, error) { return c.Change(ctx, changes) })
		},
	}
	cmd.AddCommand(
		simple("status", "Show the load and the counts", func(ctx context.Context, c *control.Client) (json.RawMessage, error) { return c.Status(ctx) }),
		set,
		simple("restart", "Start generator.count over, as SIGUSR1 does", func(ctx context.Context, c *control.Client) (json.RawMessage, error) { return c.Restart(ctx) }),
		simple("reload", "Take over the load of the configuration file, as SIGUSR2 does", func(ctx context.Context, c *control.Client) (json.RawMessage, error) { return c.Reload(ctx) }),
	)
	for _, c := range append(cmd.Commands(), cmd) {
		c.SilenceUsage, c.SilenceErrors = true, true // main prints the error.
	}
	return cmd
}

// parseChanges reads arguments such as generators[1].rate=10ms.
func parseChanges(args []string) (map[string]map[string]any, error) {
	changes := map[string]map[string]any{}
	for _, arg := range args {
		path, value, ok := strings.Cut(arg, "=")
		dot := strings.LastIndex(path, ".")
		if !ok || dot <= 0 || dot == len(path)-1 {
			return nil, fmt.Errorf("%q must be ENTRY.SETTING=VALUE, such as generator.rate=10ms", arg)
		}
		entry, setting := path[:dot], path[dot+1:]
		if changes[entry] == nil {
			changes[entry] = map[string]any{}
		}
		if _, twice := changes[entry][setting]; twice {
			return nil, fmt.Errorf("%s is there twice", path)
		}
		changes[entry][setting] = value
		// Blitz says what is wrong with a value that is no number.
		if n, err := strconv.Atoi(value); err == nil {
			changes[entry][setting] = n
		}
	}
	return changes, nil
}
