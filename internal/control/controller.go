// Package control changes the load of a running Blitz. The Controller does it for other
// Go code and for signals, the Server for clients on a Unix socket, HTTP or HTTPS, and
// the Client is one of those.
package control

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"
)

// maxWorkers is the most workers that a change can ask for, so that a slip of the
// keyboard does not take all memory.
const maxWorkers = 10_000

// Load is the load of an entry. A generator has workers and a rate, and an output has
// workers and a batch size.
type Load struct {
	Workers int
	// Rate is the time between two records of one worker.
	Rate time.Duration
	// BatchSize is the number of events in one request.
	BatchSize int
}

// Change says what to change of an entry. Nil leaves a setting as it is.
type Change struct {
	Workers   *int
	Rate      *time.Duration
	BatchSize *int
}

// Entry is a generator or an output of the run.
type Entry struct {
	// Name is generator or generators[0], output or outputs[0].
	Name string
	// Type is its type in the configuration.
	Type string
	// Fixed says why nothing of it can change. It is empty if something can.
	Fixed string
	// Target has the load. It is nil if Fixed is set.
	Target Target
}

// Target is what has a load that can change while it runs.
type Target interface {
	// Load returns the present load.
	Load() Load
	// Check returns why Set would refuse this load, or nil.
	Check(Load) error
	// Set changes the load without losing a record.
	Set(Load) error
	// Settings returns those that the target has: workers, rate, batchSize.
	Settings() []string
}

// Status is what a controller tells about the run.
type Status struct {
	Generators []EntryStatus `json:"generators"`
	Outputs    []EntryStatus `json:"outputs"`
	// Counts are those that the run has to deliver.
	Counts []CountStatus `json:"counts,omitempty"`
}

// EntryStatus is the state of an entry, with the settings that it has.
type EntryStatus struct {
	Entry     string `json:"entry"`
	Type      string `json:"type"`
	Workers   *int   `json:"workers,omitempty"`
	Rate      string `json:"rate,omitempty"`
	BatchSize *int   `json:"batchSize,omitempty"`
	Fixed     string `json:"fixed,omitempty"`
}

// CountStatus is the state of a count.
type CountStatus struct {
	// Entry is the generator whose count it is. It is empty for that of the whole run.
	Entry string `json:"entry,omitempty"`
	Count int64  `json:"count"`
	// Delivered is the number of records since the last restart.
	Delivered int64 `json:"delivered"`
}

// Options connect a Controller with the run.
type Options struct {
	Logger     *zap.Logger
	Generators []Entry
	Outputs    []Entry
	// Counts returns the present state of the counts.
	Counts func() []CountStatus
	// Restart starts all counts over. An error says why it cannot.
	Restart func() error
	// Reload reads the configuration again, and returns the load that it has for each
	// entry that has one. It changes nothing, and returns an error for a configuration
	// that is invalid or that a running Blitz cannot take over.
	Reload func() (map[string]Change, error)
}

// Controller changes the load of a run. It is safe for concurrent use: requests happen
// one after the other, and each one completely or not at all.
type Controller struct {
	mu   sync.Mutex
	opts Options
}

// New returns a controller of the run that opts describe.
func New(opts Options) *Controller { return &Controller{opts: opts} }

// Status returns the state of the run.
func (c *Controller) Status() Status {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.status()
}

func (c *Controller) status() Status {
	return Status{Generators: statusOf(c.opts.Generators), Outputs: statusOf(c.opts.Outputs), Counts: c.opts.Counts()}
}

func statusOf(entries []Entry) []EntryStatus {
	all := make([]EntryStatus, 0, len(entries))
	for _, e := range entries {
		s := EntryStatus{Entry: e.Name, Type: e.Type, Fixed: e.Fixed}
		if e.Target != nil {
			l := e.Target.Load()
			for _, setting := range e.Target.Settings() {
				switch setting {
				case settingWorkers:
					s.Workers = &l.Workers
				case settingRate:
					s.Rate = l.Rate.String()
				case settingBatchSize:
					s.BatchSize = &l.BatchSize
				}
			}
		}
		all = append(all, s)
	}
	return all
}

// Change changes the load of the entries that changes names. If it refuses one of the
// changes, it makes none.
func (c *Controller) Change(changes map[string]Change) (Status, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	err := tooLarge(changes)
	if err == nil {
		err = c.change(changes)
	}
	return c.done("change the load", err)
}

// Restart starts all counts over, as SIGUSR1 does.
func (c *Controller) Restart() (Status, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	err := c.opts.Restart()
	if err == nil {
		c.opts.Logger.Info("The generation count starts over")
	}
	return c.done("restart the count", err)
}

// Reload gives every entry the load that the configuration has now, as SIGUSR2 does.
// Earlier changes are gone then.
func (c *Controller) Reload() (Status, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	changes, err := c.opts.Reload()
	if err == nil {
		err = c.change(changes)
	}
	if err == nil {
		c.opts.Logger.Info("The configuration is reloaded")
	}
	return c.done("reload the configuration", err)
}

// done ends a request. The caller holds c.mu.
func (c *Controller) done(what string, err error) (Status, error) {
	if err != nil {
		c.opts.Logger.Warn("Refused to "+what+", nothing has changed", zap.Error(err))
	}
	return c.status(), err
}

func tooLarge(changes map[string]Change) error {
	if len(changes) == 0 {
		return errors.New("the request names no entry")
	}
	for _, name := range slices.Sorted(maps.Keys(changes)) {
		if w := changes[name].Workers; w != nil && *w > maxWorkers {
			return fmt.Errorf("%s: at most %d workers can be asked for, got %d", name, maxWorkers, *w)
		}
	}
	return nil
}

// change checks every change before it makes the first one.
func (c *Controller) change(changes map[string]Change) error {
	entries := make(map[string]Entry)
	for _, e := range slices.Concat(c.opts.Generators, c.opts.Outputs) {
		entries[e.Name] = e
	}
	names := slices.Sorted(maps.Keys(changes))
	loads := make(map[string]Load, len(changes))
	for _, name := range names {
		e, ok := entries[name]
		if !ok {
			return unknownEntry(name, slices.Sorted(maps.Keys(entries)))
		}
		load, err := e.with(changes[name])
		if err != nil {
			return fmt.Errorf("%s (%s): %w", name, e.Type, err)
		}
		loads[name] = load
	}
	for _, name := range names {
		target, load := entries[name].Target, loads[name]
		before := target.Load()
		if before == load {
			continue
		}
		if err := target.Set(load); err != nil {
			// Only a Blitz that is stopping gets here, since nobody else changes a load.
			return fmt.Errorf("%s: %w", name, err)
		}
		fields := []zap.Field{zap.String("entry", name), zap.Int("workers", load.Workers), zap.Int("workersBefore", before.Workers)}
		if slices.Contains(target.Settings(), settingRate) {
			fields = append(fields, zap.Duration("rate", load.Rate), zap.Duration("rateBefore", before.Rate))
		} else {
			fields = append(fields, zap.Int("batchSize", load.BatchSize), zap.Int("batchSizeBefore", before.BatchSize))
		}
		c.opts.Logger.Info("The load has changed", fields...)
	}
	return nil
}

func unknownEntry(name string, known []string) error {
	if strings.HasPrefix(name, "plugins[") {
		return fmt.Errorf("%s: the rate of a plugin cannot change while Blitz runs. Change the configuration and restart Blitz", name)
	}
	return fmt.Errorf("there is no entry %q, this run has %s", name, strings.Join(known, ", "))
}

// with returns the load of e after the change, or why e refuses it.
func (e Entry) with(change Change) (Load, error) {
	if e.Fixed != "" {
		return Load{}, errors.New(e.Fixed)
	}
	load, has := e.Target.Load(), e.Target.Settings()
	asked := change.settings()
	if len(asked) == 0 {
		return load, fmt.Errorf("the request names no setting, it can be %s", strings.Join(has, " or "))
	}
	for _, setting := range asked {
		if !slices.Contains(has, setting) {
			return load, notChangeable(setting, has)
		}
	}
	if change.Workers != nil {
		load.Workers = *change.Workers
	}
	if change.Rate != nil {
		load.Rate = *change.Rate
	}
	if change.BatchSize != nil {
		load.BatchSize = *change.BatchSize
	}
	return load, e.Target.Check(load)
}

// notChangeable is why a setting is refused.
func notChangeable(setting string, can []string) error {
	last := len(can) - 1
	return fmt.Errorf("%s cannot change while Blitz runs, only %s and %s can. For anything else, change the configuration and restart Blitz",
		setting, strings.Join(can[:last], ", "), can[last])
}

func (c Change) settings() (names []string) {
	if c.Workers != nil {
		names = append(names, settingWorkers)
	}
	if c.Rate != nil {
		names = append(names, settingRate)
	}
	if c.BatchSize != nil {
		names = append(names, settingBatchSize)
	}
	return names
}
