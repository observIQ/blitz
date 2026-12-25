package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	goruntime "runtime"
	"runtime/metrics"
	"strconv"
	"syscall"
	"time"

	"github.com/observiq/blitz/internal/capacity"
	"github.com/observiq/blitz/internal/config"
	"github.com/observiq/blitz/internal/control"
	hecout "github.com/observiq/blitz/output/hec"
	"github.com/spf13/cobra"
	"go.uber.org/zap"
)

// maxDiskShare is the part of the free disk space that a measurement can use.
const maxDiskShare = 0.90

// maxACKTimeout is how late an acknowledgment can be in a measurement.
const maxACKTimeout = time.Minute

// capacityMode is a run that measures what the target of its output takes, instead of one
// at a fixed load.
type capacityMode struct {
	maxData    int64
	maxTime    time.Duration
	maxWorkers int
	step       time.Duration
	json       bool
	out        io.Writer
	reportPath string // empty for out

	reportFile *os.File // for reportPath
	unwritten  bool     // this run made reportFile, and it has no report yet

	outputName   string
	output       capacity.Output
	traits       capacity.Traits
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
		Short: "Measure how much the target of an output takes",
		Long: `Measure how much the target of an output takes, and recommend settings for about 70%
of it.

This loads the target on purpose. It takes the same configuration as a run, with one
generator and one output of any type, or one output plugin. It raises the load in steps,
and stops when the throughput no longer rises, at the first sign of overload, or at a
limit. The report says whether the target confirmed what it counts, or whether Blitz has
only written or sent it. It goes to stdout, and logs go to stderr. With the output stdout
the report needs a file, see --report.

Exit codes: 0 there is a result, 1 there is none or something failed.`,
		Example: `  blitz capacity --config capacity.yaml --max-data 5GB
  blitz capacity --config capacity.yaml --max-data 500MB --max-time 10m --json
  blitz capacity --config stdout.yaml --max-data 1GB --report report.txt | consumer`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if maxData == "" {
				return errors.New("--max-data is required: this loads the target on purpose, so say how much it may send, such as 2GB")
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
			// Otherwise a reader of stdout that goes away ends Blitz without a report.
			signal.Ignore(syscall.SIGPIPE)
			return runBlitz(c)
		},
	}
	cmd.Flags().StringVar(&maxData, "max-data", "", "the most data to send, before compression or after it if that is more, such as 500MB or 2GB (required)")
	cmd.Flags().DurationVar(&c.maxTime, "max-time", 30*time.Minute, "the longest time to send")
	cmd.Flags().IntVar(&c.maxWorkers, "max-workers", 64, "the most workers to try, for an output that has them. Each sends one request at a time")
	cmd.Flags().DurationVar(&c.step, "step", 10*time.Second, "how long to measure each load, at least. With the output prometheus-scrape it is one scrape instead")
	cmd.Flags().BoolVar(&c.json, "json", false, "print the report as JSON")
	cmd.Flags().StringVar(&c.reportPath, "report", "", "write the report to this file instead of stdout")
	cmd.SilenceUsage, cmd.SilenceErrors = true, true // main prints the error.
	return cmd
}

// prepare checks that cfg can be measured, and sets what a measurement needs.
func (c *capacityMode) prepare(cfg *config.Config) error {
	gens, out := cfg.EffectiveGenerators(), onlyOutput(cfg)
	switch {
	case len(cfg.EffectiveOutputs()) != 1:
		// They would share the generator, so the slowest would set the pace of all.
		return errors.New("blitz capacity measures one target, so output.type has to be the only output. Measure several one after the other")
	case out.Type == config.OutputTypeHEC && out.HEC.Index == "":
		return errors.New("output.hec.index is not set. blitz capacity sends a lot of data, so name the index that it may go to")
	case out.Type == config.OutputTypeStdout && c.reportPath == "":
		return errors.New("the data goes to stdout, so name a file for the report with --report")
	case len(gens) != 1 || gens[0].Type == config.GeneratorTypeNop:
		return errors.New("blitz capacity needs one generator, set generator.type, such as filegen with a sample file")
	case gens[0].Count > 0 || cfg.Generator.Count > 0:
		return errors.New("blitz capacity ends by itself, so a count of the generator is not possible. Use --max-data")
	case gens[0].Type == config.GeneratorTypeFile && gens[0].Filegen.Mode == config.FileModeReplay:
		return errors.New("a replay ends with its file, so blitz capacity cannot use it. Leave filegen.mode at its default, random")
	case len(cfg.Plugins) > 0 && (len(cfg.Plugins) > 1 || len(cfg.Outputs) > 0 || out.Type != config.OutputTypeNop):
		return errors.New("blitz capacity runs plugins only to measure one that is an output, so that has to be the only plugin and the only output")
	case cfg.Coordination.Enabled():
		return errors.New("blitz capacity does not run with coordination")
	case cfg.Control.Enabled:
		return errors.New("blitz capacity changes the load itself, so control.enabled is not possible")
	}
	c.outputName = string(out.Type)
	// The measurement begins with one worker.
	switch out.Type {
	case config.OutputTypeHEC:
		c.prepareHEC(&out.HEC)
	case config.OutputTypeTCP:
		out.TCP.Workers = 1
	case config.OutputTypeUDP:
		out.UDP.Workers = 1
	case config.OutputTypeSyslog:
		out.Syslog.Workers = 1
	case config.OutputTypeOTLPGrpc:
		out.OTLPGrpc.Workers = 1
	case config.OutputTypePrometheusRemoteWrite:
		// A low load does not fill a request, and a step has to see some.
		out.PrometheusRemoteWrite.BatchTimeout = min(positive(out.PrometheusRemoteWrite.BatchTimeout, time.Second), max(c.step/10, 100*time.Millisecond))
	case config.OutputTypeFile:
		out.File.Workers = 1
		return c.checkDisk(out.File.Path)
	}
	return nil
}

func (c *capacityMode) prepareHEC(hec *config.HECOutputConfig) {
	hec.Workers = 1
	// A batch that is not acknowledged in time ends the measurement. Sending it again
	// would only add to the load.
	hec.MaxRetries = 0
	hec.ACKPollInterval = min(positive(hec.ACKPollInterval, time.Second), max(c.step/10, 100*time.Millisecond))
	hec.ACKTimeout = min(positive(hec.ACKTimeout, maxACKTimeout), maxACKTimeout)
	c.gzip = hec.Compression == config.HECCompressionGzip
}

// checkDisk returns an error if the data limit could fill the disk. Rotated files that
// are deleted make room again, but not in every configuration.
func (c *capacityMode) checkDisk(path string) error {
	if info, err := os.Stat(path); err == nil && !info.Mode().IsRegular() {
		return nil // Such as a named pipe.
	}
	dir := filepath.Dir(path)
	for {
		if _, err := os.Stat(dir); err == nil || dir == filepath.Dir(dir) {
			break
		}
		dir = filepath.Dir(dir) // The output makes the missing ones.
	}
	free, known := freeSpace(dir)
	if known && float64(c.maxData) > maxDiskShare*float64(free) {
		return fmt.Errorf("--max-data is more than %.0f%% of the %d MB that are free for output.file.path, so the disk could fill up", maxDiskShare*100, free/1e6)
	}
	return nil
}

// onlyOutput returns the settings of the first output, whichever way it is configured.
func onlyOutput(cfg *config.Config) *config.Output {
	if len(cfg.Outputs) > 0 {
		return &cfg.Outputs[0]
	}
	return &cfg.Output
}

// positive returns d, or other if d is not set.
func positive(d, other time.Duration) time.Duration {
	if d <= 0 {
		return other
	}
	return d
}

// askForACK turns acknowledgment of the hec output on if the token has it, and off if
// not. A wrong token is an error here already, before any data.
func (c *capacityMode) askForACK(ctx context.Context, logger *zap.Logger, cfg *config.Config) error {
	out := onlyOutput(cfg)
	if out.Type != config.OutputTypeHEC {
		return nil
	}
	hec := &out.HEC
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
// With a plugin, that has to be the output.
func (c *capacityMode) attach(outputs *runOutputs, withPlugin bool) error {
	var out any = outputs.builtIn
	if withPlugin {
		// Without a plugin that is an output, the data would go to the output nop.
		plugin, name := outputs.plugins.Measurable()
		if plugin == nil {
			return errors.New("blitz capacity measures a plugin only if it is an output and nothing else")
		}
		out, c.outputName = plugin, "plugin "+name
	}
	var ok bool
	if c.output, ok = out.(capacity.Output); !ok {
		return fmt.Errorf("output.type %s cannot be measured", c.outputName) // Safety net: a test keeps every type measurable.
	}
	c.traits = c.output.CapacityTraits()
	c.meter = capacity.NewMeter(c.maxData, runClock)
	c.output.Measure(c.meter)
	return nil
}

// measure raises the load until something ends the measurement.
func (c *capacityMode) measure(ctx context.Context, logger *zap.Logger, ctl *control.Controller) error {
	generator := generatorLoad{ctl: ctl, status: ctl.Status().Generators[0]}
	o := capacity.Options{
		Clock: runClock, Logger: logger, Meter: c.meter, CPU: cpuTime, Output: c.traits,
		SetRate:    generator.setRate,
		Quiet:      func() { _ = generator.set(time.Hour, nil) }, // It is only to save CPU time.
		MaxWorkers: c.maxWorkers, Step: c.step, MaxTime: c.maxTime,
		Acknowledged: c.acknowledged, Gzip: c.gzip,
	}
	if raiser, ok := c.output.(capacity.Raiser); ok {
		o.SetWorkers = raiser.RaiseLoad
	}
	var err error
	switch c.traits.Load {
	case capacity.ByWorkers:
		// The queue of the output holds the generator back, so its own rate must not.
		err = generator.unleash()
	case capacity.ByRate:
		err = generator.set(time.Second, nil) // Until the first step.
	case capacity.ByScrape:
		// It only has to keep the series up to date.
		err = generator.set(time.Second, nil)
	}
	if err != nil {
		return fmt.Errorf("this generator cannot be used: %w", err)
	}
	c.report = capacity.Run(ctx, o)
	c.report.Output = c.outputName
	return nil
}

const (
	// fastest is a rate that no generator reaches.
	fastest = 100 * time.Nanosecond
	// rateInterval is about the time between two records of a worker of the generator
	// when it has to keep a rate. Timers are exact enough for that.
	rateInterval = 5 * time.Millisecond
	// maxRateWorkers limits the workers for that.
	maxRateWorkers = 1000
	// minInterval is the least time between two records that a worker can keep.
	minInterval = time.Millisecond
)

// generatorLoad changes the load of the generator.
type generatorLoad struct {
	ctl    *control.Controller
	status control.EntryStatus
}

func (g generatorLoad) set(rate time.Duration, workers *int) error {
	_, err := g.ctl.Change(map[string]control.Change{g.status.Entry: {Rate: &rate, Workers: workers}})
	return err
}

// unleash makes the generator as fast as this machine allows, or as fast as it can if
// it has only one worker.
func (g generatorLoad) unleash() error {
	n := goruntime.GOMAXPROCS(0)
	if g.status.Workers != nil {
		n = max(n, *g.status.Workers)
	}
	if g.set(fastest, &n) == nil {
		return nil
	}
	return g.set(fastest, nil)
}

// setRate makes the generator send so many records in a second.
func (g generatorLoad) setRate(perSecond float64) (paced bool, err error) {
	workers := int(min(max(math.Ceil(perSecond*rateInterval.Seconds()), 1), maxRateWorkers))
	interval := time.Duration(float64(workers) / perSecond * float64(time.Second))
	if interval >= minInterval && g.set(interval, &workers) == nil {
		return true, nil
	}
	if alone := time.Duration(float64(time.Second) / perSecond); alone >= minInterval {
		// The number of workers cannot change.
		return true, g.set(alone, nil)
	}
	return false, g.unleash()
}

// openReport opens the file for the report before anything is sent, so that a wrong path
// costs no measurement. A file that is there already keeps its content until print.
func (c *capacityMode) openReport() error {
	if c.reportPath == "" {
		return nil
	}
	_, err := os.Lstat(c.reportPath)
	c.unwritten = errors.Is(err, os.ErrNotExist)
	if c.reportFile, err = os.OpenFile(c.reportPath, os.O_WRONLY|os.O_CREATE, 0o666); err != nil { // #nosec G302 G304 -- a file of the user, with the usual permissions
		return fmt.Errorf("--report: %w", err)
	}
	return nil
}

// closeReport closes the file for the report, and removes one that this run has made if
// there is no report in it.
func (c *capacityMode) closeReport() {
	if c.reportFile == nil {
		return
	}
	_ = c.reportFile.Close() // print has done it before, unless something failed.
	if c.unwritten {
		_ = os.Remove(c.reportPath)
	}
}

// print writes the report, once the output has stopped and nothing is on its way.
func (c *capacityMode) print() error {
	c.report.Finish(c.meter)
	var err error
	if c.reportFile == nil {
		err = c.write(c.out)
	} else if err = c.save(); err != nil {
		// The measurement must not be lost.
		console := c.out
		if c.outputName == string(config.OutputTypeStdout) {
			console = os.Stderr // Stdout has the data.
		}
		_ = c.write(console)
	}
	if err != nil {
		err = fmt.Errorf("write the report: %w", err)
	}
	if c.report.Capacity == nil {
		err = errors.Join(err, errors.New("no step was completed, so there is no result"))
	}
	return err
}

// save writes the report to its file.
func (c *capacityMode) save() error {
	info, err := c.reportFile.Stat()
	if err != nil {
		return err // Safety net: the file is open.
	}
	if info.Mode().IsRegular() {
		if err := c.reportFile.Truncate(0); err != nil {
			return err // Safety net: it is open for writing.
		}
	}
	if err := c.write(c.reportFile); err != nil {
		return err
	}
	if err := c.reportFile.Close(); err != nil {
		return err // Safety net: some network drives say only here that they are full.
	}
	c.unwritten = false
	return nil
}

// write writes the report in the format that was asked for.
func (c *capacityMode) write(w io.Writer) error {
	if !c.json {
		return c.report.WriteText(w)
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(c.report)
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
