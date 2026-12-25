package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	goruntime "runtime"
	"runtime/metrics"
	"strconv"
	"time"

	"github.com/observiq/blitz/internal/capacity"
	"github.com/observiq/blitz/internal/config"
	"github.com/observiq/blitz/internal/control"
	hecout "github.com/observiq/blitz/output/hec"
	"github.com/spf13/cobra"
	"go.uber.org/zap"
)

// maxACKTimeout is how late an acknowledgment can be in a measurement.
const maxACKTimeout = time.Minute

// capacityMode is a run that measures what HEC takes, instead of one at a fixed load.
type capacityMode struct {
	maxData    int64
	maxTime    time.Duration
	maxWorkers int
	step       time.Duration
	json       bool
	out        io.Writer

	meter        *capacity.Meter
	acknowledged bool
	gzip         bool
	report       capacity.Report
}

// newCapacityCommand builds blitz capacity.
func newCapacityCommand() *cobra.Command {
	var maxData string
	c := &capacityMode{}
	cmd := &cobra.Command{
		Use:   "capacity --max-data SIZE",
		Short: "Measure how much a Splunk HEC endpoint takes",
		Long: `Measure how much a Splunk HEC endpoint takes, and recommend settings for about 70% of it.

This loads the endpoint on purpose. It takes the same configuration as a run, with one
generator of logs and the hec output, and output.hec.index has to be set. It raises the
number of workers in steps, and stops when the throughput no longer rises, at the first
failed request, or at a limit. The report goes to stdout, and logs go to stderr.

Exit codes: 0 there is a result, 1 there is none or something failed.`,
		Example: `  blitz capacity --config capacity.yaml --max-data 5GB
  blitz capacity --config capacity.yaml --max-data 500MB --max-time 10m --json`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if maxData == "" {
				return errors.New("--max-data is required: this loads a HEC endpoint on purpose, so say how much it may send, such as 2GB")
			}
			var err error
			if c.maxData, err = capacity.ParseSize(maxData); err != nil {
				return fmt.Errorf("--max-data: %w", err)
			}
			switch {
			case c.step < time.Second:
				return fmt.Errorf("--step must be 1s or longer, got %s", c.step)
			case c.maxTime <= 0:
				return fmt.Errorf("--max-time must be above 0, got %s", c.maxTime)
			case c.maxWorkers < 1:
				return fmt.Errorf("--max-workers must be 1 or greater, got %d", c.maxWorkers)
			}
			c.out = cmd.OutOrStdout()
			return runBlitz(c)
		},
	}
	cmd.Flags().StringVar(&maxData, "max-data", "", "the most data to send, before compression or after it if that is more, such as 500MB or 2GB (required)")
	cmd.Flags().DurationVar(&c.maxTime, "max-time", 30*time.Minute, "the longest time to send")
	cmd.Flags().IntVar(&c.maxWorkers, "max-workers", 64, "the most workers to try, each sends one request at a time")
	cmd.Flags().DurationVar(&c.step, "step", 10*time.Second, "how long to measure each number of workers, at least")
	cmd.Flags().BoolVar(&c.json, "json", false, "print the report as JSON")
	cmd.SilenceUsage, cmd.SilenceErrors = true, true // main prints the error.
	return cmd
}

// prepare checks that cfg can be measured, and sets what a measurement needs.
func (c *capacityMode) prepare(cfg *config.Config) error {
	outs, gens := cfg.EffectiveOutputs(), cfg.EffectiveGenerators()
	switch {
	case len(outs) != 1 || outs[0].Type != config.OutputTypeHEC:
		return errors.New("blitz capacity measures one Splunk HEC endpoint, so output.type must be hec, and the only output")
	case outs[0].HEC.Index == "":
		return errors.New("output.hec.index is not set. blitz capacity sends a lot of data, so name the index that it may go to")
	case len(gens) != 1 || gens[0].Type == config.GeneratorTypeNop:
		return errors.New("blitz capacity needs one generator of logs, set generator.type, such as filegen with a sample file")
	case gens[0].Count > 0 || cfg.Generator.Count > 0:
		return errors.New("blitz capacity ends by itself, so a count of the generator is not possible. Use --max-data")
	case gens[0].Type == config.GeneratorTypeFile && gens[0].Filegen.Mode == config.FileModeReplay:
		return errors.New("a replay ends with its file, so blitz capacity cannot use it. Leave filegen.mode at its default, random")
	case len(cfg.Plugins) > 0:
		return errors.New("blitz capacity does not run plugins")
	case cfg.Coordination.Enabled():
		return errors.New("blitz capacity does not run with coordination")
	case cfg.Control.Enabled:
		return errors.New("blitz capacity changes the load itself, so control.enabled is not possible")
	}
	hec := onlyHECOutput(cfg)
	hec.Workers = 1
	// A batch that is not acknowledged in time ends the measurement. Sending it again
	// would only add to the load.
	hec.MaxRetries = 0
	hec.ACKPollInterval = min(positive(hec.ACKPollInterval, time.Second), max(c.step/10, 100*time.Millisecond))
	hec.ACKTimeout = min(positive(hec.ACKTimeout, maxACKTimeout), maxACKTimeout)
	c.gzip = hec.Compression == config.HECCompressionGzip
	return nil
}

// onlyHECOutput returns the settings of the output, whichever way it is configured.
func onlyHECOutput(cfg *config.Config) *config.HECOutputConfig {
	if len(cfg.Outputs) > 0 {
		return &cfg.Outputs[0].HEC
	}
	return &cfg.Output.HEC
}

// positive returns d, or other if d is not set.
func positive(d, other time.Duration) time.Duration {
	if d <= 0 {
		return other
	}
	return d
}

// askForACK turns acknowledgment on if the token has it, and off if not. A wrong token is
// an error here already, before any data.
func (c *capacityMode) askForACK(ctx context.Context, logger *zap.Logger, cfg *config.Config) error {
	hec := onlyHECOutput(cfg)
	transport, scheme := &http.Transport{DisableKeepAlives: true}, "http"
	if hec.EnableTLS {
		scheme = "https"
		var err error
		if transport.TLSClientConfig, err = hec.TLS.Convert(); err != nil {
			return fmt.Errorf("convert TLS config: %w", err)
		}
	}
	url := scheme + "://" + net.JoinHostPort(hec.Host, strconv.Itoa(hec.Port))
	on, err := hecout.ACKEnabled(ctx, &http.Client{Transport: transport}, url, hec.Token)
	if err != nil {
		return fmt.Errorf("ask HEC about indexer acknowledgment: %w", err)
	}
	hec.EnableACK, c.acknowledged = on, on
	logger.Info("Asked HEC about indexer acknowledgment", zap.Bool("enabled", on))
	return nil
}

// attach makes the output ask the meter before each request. Nothing is sent before it.
func (c *capacityMode) attach(outputs *runOutputs) error {
	hec, ok := outputs.entry(0).(*hecout.HEC)
	if !ok {
		return errors.New("the output is not hec") // Safety net: prepare has checked it.
	}
	c.meter = capacity.NewMeter(c.maxData, runClock)
	hec.Measure(c.meter)
	return nil
}

// measure raises the load until something ends the measurement.
func (c *capacityMode) measure(ctx context.Context, logger *zap.Logger, ctl *control.Controller) error {
	status := ctl.Status()
	generator, out := status.Generators[0], status.Outputs[0].Entry
	pace := func(rate time.Duration, workers *int) error {
		_, err := ctl.Change(map[string]control.Change{generator.Entry: {Rate: &rate, Workers: workers}})
		return err
	}
	// The queue of the output holds the generator back, so its own rate must not.
	var workers *int
	if n := goruntime.GOMAXPROCS(0); generator.Workers != nil && *generator.Workers < n {
		workers = &n
	}
	if err := pace(100*time.Nanosecond, workers); err != nil {
		return fmt.Errorf("this generator cannot be used: %w", err)
	}
	c.report = capacity.Run(ctx, capacity.Options{
		Clock: runClock, Logger: logger, Meter: c.meter, CPU: cpuTime,
		SetWorkers: func(n int) error {
			_, err := ctl.Change(map[string]control.Change{out: {Workers: &n}})
			return err
		},
		Quiet:      func() { _ = pace(time.Hour, nil) }, // It is only to save CPU time.
		MaxWorkers: c.maxWorkers, Step: c.step, MaxTime: c.maxTime,
		Acknowledged: c.acknowledged, Gzip: c.gzip,
	})
	return nil
}

// print writes the report, once the output has stopped and nothing is on its way.
func (c *capacityMode) print() error {
	c.report.Finish(c.meter)
	if c.json {
		enc := json.NewEncoder(c.out)
		enc.SetIndent("", "  ")
		if err := enc.Encode(c.report); err != nil {
			return fmt.Errorf("write the report: %w", err)
		}
	} else if err := c.report.WriteText(c.out); err != nil {
		return fmt.Errorf("write the report: %w", err)
	}
	if c.report.Capacity == nil {
		return errors.New("no step was completed, so there is no result")
	}
	return nil
}

// cpuTime returns the CPU time that Blitz left free, and all that it could have had. The
// runtime updates both at each garbage collection, and Blitz has many under load.
func cpuTime() (idle, total float64) {
	samples := []metrics.Sample{{Name: "/cpu/classes/idle:cpu-seconds"}, {Name: "/cpu/classes/total:cpu-seconds"}}
	metrics.Read(samples)
	for _, s := range samples {
		if s.Value.Kind() != metrics.KindFloat64 {
			return 0, 0 // Safety net: this Go version has both.
		}
	}
	return samples[0].Value.Float64(), samples[1].Value.Float64()
}
