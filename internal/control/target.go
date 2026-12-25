package control

import (
	"time"

	"github.com/observiq/blitz/internal/generator/pacing"
)

// The settings that can change, by the names that they have in the configuration.
const (
	settingWorkers   = "workers"
	settingRate      = "rate"
	settingBatchSize = "batchSize"
)

// Generator returns the target for a generator with this load.
func Generator(load *pacing.Load) Target { return generatorTarget{load} }

type generatorTarget struct{ load *pacing.Load }

func (t generatorTarget) Load() Load {
	workers, rate := t.load.Get()
	return Load{Workers: workers, Rate: rate}
}
func (t generatorTarget) Check(l Load) error { return t.load.Check(l.Workers, l.Rate) }
func (t generatorTarget) Set(l Load) error   { return t.load.Set(l.Workers, l.Rate) }
func (t generatorTarget) Settings() []string { return []string{settingWorkers, settingRate} }

// BatchOutput is an output with workers that send batches, such as hec.
type BatchOutput interface {
	// Load returns the number of workers and the size of their batches.
	Load() (workers, batchSize int)
	// CheckLoad reports why SetLoad would refuse these values.
	CheckLoad(workers, batchSize int) error
	// SetLoad changes both while the output runs.
	SetLoad(workers, batchSize int) error
}

// Output returns the target for an output.
func Output(o BatchOutput) Target { return outputTarget{o} }

type outputTarget struct{ BatchOutput }

func (t outputTarget) Load() Load {
	workers, batchSize := t.BatchOutput.Load()
	return Load{Workers: workers, BatchSize: batchSize}
}
func (t outputTarget) Check(l Load) error { return t.CheckLoad(l.Workers, l.BatchSize) }
func (t outputTarget) Set(l Load) error   { return t.SetLoad(l.Workers, l.BatchSize) }
func (t outputTarget) Settings() []string { return []string{settingWorkers, settingBatchSize} }

// ChangeGenerator is the change that sets the whole load of a generator.
func ChangeGenerator(workers int, rate time.Duration) Change {
	return Change{Workers: &workers, Rate: &rate}
}

// ChangeOutput is the change that sets the whole load of an output.
func ChangeOutput(workers, batchSize int) Change {
	return Change{Workers: &workers, BatchSize: &batchSize}
}
