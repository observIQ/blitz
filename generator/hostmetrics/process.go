package hostmetrics

import (
	"math"
	"math/rand"

	"github.com/observiq/blitz/internal/datagen"
	"github.com/observiq/blitz/output"
)

// processScraperName selects the scraper that is off by default.
const processScraperName = "process"

// processScraper emits the metrics of the collector's process scraper, one
// resource per process.
type processScraper struct{ machine *machine }

func (s *processScraper) Name() string { return processScraperName }

func (s *processScraper) Scrape(_ *rand.Rand, _ string, _ map[string]any) []output.MetricRecord {
	const perProcess = 9
	m := s.machine
	n := m.count()
	records := make([]output.MetricRecord, 0, n*perProcess)
	doubles := make([]float64, 0, n*3)
	ints := make([]int64, 0, n*6)

	os := m.host.id.OSInfo.Type
	tick, block := 0.01, float64(m.host.pageSize) // USER_HZ is 100
	if os == datagen.OSWindows {
		tick, block = 1.0/64, 1
	}
	// Every point has a map of its own, which a consumer may change.
	state := func(v string) map[string]string { return map[string]string{"state": v} }
	direction := func(v string) map[string]string { return map[string]string{"direction": v} }
	for _, sw := range m.software {
		for _, p := range sw.processes {
			meta := output.MetricPointMetadata{Timestamp: m.at, StartTime: m.boot.Add(p.start), Resource: p.resource}
			point := func(name, description, unit string, typ output.MetricType, attributes map[string]string) *output.MetricRecord {
				meta.Attributes = attributes
				records = append(records, output.MetricRecord{Name: name, Description: description, Unit: unit, Type: typ, Metadata: meta})
				return &records[len(records)-1]
			}
			seconds := func(v float64, attributes map[string]string) {
				doubles = append(doubles, math.Floor(v/tick)*tick)
				point("process.cpu.time", "Total CPU seconds broken down by different states.", "s", output.MetricTypeCounter, attributes).
					DoubleValue = &doubles[len(doubles)-1]
			}
			integer := func(name, description, unit string, typ output.MetricType, v int64, attributes map[string]string) {
				ints = append(ints, v)
				point(name, description, unit, typ, attributes).IntValue = &ints[len(ints)-1]
			}

			seconds(p.used.user, state("user"))
			seconds(p.used.system, state("system"))
			if os != datagen.OSWindows {
				// Linux counts it only with delay accounting, which is off by
				// default, and the others do not have it.
				seconds(0, state("wait"))
			}
			if os != datagen.OSMacOS && !p.spec.partial { // the collector cannot read it there
				const name, description = "process.disk.io", "Disk bytes transferred."
				integer(name, description, "By", output.MetricTypeCounter, int64(math.Floor(p.used.read/block)*block), direction("read"))
				integer(name, description, "By", output.MetricTypeCounter, int64(math.Floor(p.used.write/block)*block), direction("write"))
			}
			integer("process.memory.usage", "The amount of physical memory in use.", "By", output.MetricTypeSum, p.memory, map[string]string{})
			integer("process.memory.virtual", "The amount of committed virtual memory.", "By", output.MetricTypeSum, p.virtual, map[string]string{})
			integer("process.threads", "Process threads count.", "{threads}", output.MetricTypeSum, int64(p.spec.threads), map[string]string{})
			if os != datagen.OSFreeBSD && !p.spec.partial { // nor this one there
				integer("process.open_file_descriptors", "Number of file descriptors in use by the process.", "{count}", output.MetricTypeSum, p.files, map[string]string{})
			}
		}
	}
	return records
}
