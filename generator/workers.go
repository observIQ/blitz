package generator

import "context"

// WorkersRecorder returns the function that records how many workers a generator has.
func (m *Metrics) WorkersRecorder(generatorType string) func(workers int) {
	return func(workers int) {
		m.BlitzGeneratorActiveWorkersGauge.Record(context.Background(), int64(workers), generatorType)
	}
}
