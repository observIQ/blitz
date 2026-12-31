package hostmetrics

import (
	"math/rand"
	"strconv"
	"time"

	"github.com/observiq/blitz/output"
)

// cpuScraper reports on machine, or makes values up without one.
type cpuScraper struct{ machine *machine }

func (s *cpuScraper) Name() string { return "cpu" }

func (s *cpuScraper) Scrape(r *rand.Rand, hostname string, resource map[string]any) []output.MetricRecord {
	var times [][5]float64
	var utilization float64
	now := time.Now()
	var counting time.Time // since when, which is known only of a machine
	if m := s.machine; m != nil {
		for _, t := range m.processorTimes() {
			times = append(times, [5]float64{t.user, t.system, t.idle, t.iowait, 0})
		}
		utilization = m.busy
		now, counting = m.at, m.boot
	} else {
		times = make([][5]float64, r.Intn(16)+1) // #nosec G404
		for cpu := range times {
			// Generate usage that sums roughly to 100
			remaining := 100.0
			for i := range len(cpuStates) - 1 {
				times[cpu][i] = r.Float64() * remaining * 0.5 // #nosec G404
				remaining -= times[cpu][i]
			}
			times[cpu][len(cpuStates)-1] = remaining
		}
		utilization = (20.0 + r.Float64()*60.0) / 100.0 // 20-80% #nosec G404
	}

	records := make([]output.MetricRecord, 0, len(times)*len(cpuStates)+1)
	for cpu := range times {
		for i, state := range cpuStates {
			records = append(records, output.MetricRecord{
				Name:        "system.cpu.time",
				Description: "Seconds each CPU spent in each mode",
				Unit:        "s",
				Type:        output.MetricTypeSum,
				DoubleValue: float64Ptr(times[cpu][i]),
				Metadata: output.MetricPointMetadata{
					Timestamp:  now,
					StartTime:  counting,
					Attributes: map[string]string{"cpu": cpuID(cpu), "state": state},
					Resource:   resource,
				},
			})
		}
	}

	// system.cpu.utilization (aggregate)
	records = append(records, output.MetricRecord{
		Name:        "system.cpu.utilization",
		Description: "CPU utilization as a fraction",
		Unit:        "1",
		Type:        output.MetricTypeGauge,
		DoubleValue: float64Ptr(utilization),
		Metadata: output.MetricPointMetadata{
			Timestamp:  now,
			Attributes: map[string]string{},
			Resource:   resource,
		},
	})

	return records
}

var cpuStates = [5]string{"user", "system", "idle", "iowait", "steal"}

func cpuID(n int) string {
	return "cpu" + strconv.Itoa(n)
}

func float64Ptr(v float64) *float64 { return &v }
func int64Ptr(v int64) *int64       { return &v }
