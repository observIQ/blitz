package capacity

import (
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"text/tabwriter"
)

// StopReason is why a measurement ended.
type StopReason string

// The reasons.
const (
	// StopPlateau: more workers did not bring more events.
	StopPlateau StopReason = "throughput stopped rising"
	// StopBehind: HEC accepted much more than it acknowledged.
	StopBehind StopReason = "indexing fell behind"
	// StopOverload: HEC refused a request because it was busy, or was too slow.
	StopOverload StopReason = "overload"
	// StopError: a request failed for another reason.
	StopError StopReason = "error"
	// StopData and StopTime: the limits of the user.
	StopData StopReason = "data limit"
	StopTime StopReason = "time limit"
	// StopWorkers: the highest number of workers was measured.
	StopWorkers StopReason = "worker limit"
	// StopSignal: the user stopped it.
	StopSignal StopReason = "interrupted"
)

// Volume is an amount of events.
type Volume struct {
	Events int64 `json:"events"`
	// Bytes are those of the requests before compression.
	Bytes int64 `json:"bytes"`
	// WireBytes are those of the requests as they were sent.
	WireBytes int64 `json:"wireBytes"`
}

// Step is the reading of one number of workers. The rates are those of the events that
// HEC acknowledged, or accepted without acknowledgment.
type Step struct {
	Workers            int     `json:"workers"`
	EventsPerSecond    float64 `json:"eventsPerSecond"`
	BytesPerSecond     float64 `json:"bytesPerSecond"`
	WireBytesPerSecond float64 `json:"wireBytesPerSecond"`
	// AcceptedPerSecond is the rate at which HEC took events, acknowledged or not.
	AcceptedPerSecond float64 `json:"acceptedPerSecond"`
	// RequestSeconds is the mean time of a request.
	RequestSeconds float64 `json:"requestSeconds"`
	// Request is the mean request.
	Request Volume `json:"request"`
	// Waiting is the share of their time that the workers waited for HEC.
	Waiting float64 `json:"waiting"`
	// Stable says that the reading had enough answers, and that both halves of it agree.
	Stable bool `json:"stable"`
	// BlitzLimited says that Blitz itself held the rate down.
	BlitzLimited bool `json:"blitzLimited"`
}

// Recommendation is the load of about 70% of the capacity.
type Recommendation struct {
	Workers          int   `json:"workers"`
	RequestEvents    int64 `json:"requestEvents"`
	RequestBytes     int64 `json:"requestBytes"`
	RequestWireBytes int64 `json:"requestWireBytes"`
	// EventsPerSecond is what this load sent, or the target if it is an estimate.
	EventsPerSecond float64 `json:"eventsPerSecond"`
	// Estimate says that no step had this load, because one worker was already above it.
	Estimate bool `json:"estimate"`
}

// Report is the result of a measurement.
type Report struct {
	// Acknowledged says that the rates count indexed events, not accepted ones.
	Acknowledged bool       `json:"acknowledged"`
	Gzip         bool       `json:"gzip"`
	StopReason   StopReason `json:"stopReason"`
	StopDetail   string     `json:"stopDetail,omitempty"`
	// Capacity is the step that stands for the highest rate. It is nil if no step was
	// completed.
	Capacity *Step `json:"capacity"`
	// LowerBound says that HEC may take more than Capacity.
	LowerBound bool `json:"lowerBound"`
	// BlitzLimited says that this is because Blitz could not send more.
	BlitzLimited   bool            `json:"blitzLimited"`
	Recommendation *Recommendation `json:"recommendation"`
	Steps          []Step          `json:"steps"`
	// LastWorkers is the last number of workers that was tried, completed or not.
	LastWorkers int     `json:"lastWorkers"`
	Seconds     float64 `json:"seconds"`
	Sent        Volume  `json:"sent"`
	Confirmed   Volume  `json:"confirmed"`
	// Skipped are events that no request had room for.
	Skipped int64 `json:"skipped"`
}

// WriteText writes the report for people.
func (r Report) WriteText(w io.Writer) error {
	var b strings.Builder
	r.text(&b)
	_, err := io.WriteString(w, b.String())
	return err
}

func (r Report) text(b *strings.Builder) {
	line := func(format string, args ...any) { fmt.Fprintf(b, format+"\n", args...) }
	reason := string(r.StopReason)
	if r.StopDetail != "" {
		reason += ": " + r.StopDetail
	}
	line("Splunk HEC capacity")
	line("")
	if r.Capacity == nil {
		line("No step was completed, so there is no result.")
	} else {
		atLeast := ""
		if r.LowerBound {
			atLeast = "at least "
		}
		line("Capacity:        %s%.0f events/s, %s", atLeast, r.Capacity.EventsPerSecond, r.rate(*r.Capacity))
		line("                 with %s and requests of %d events", workers(r.Capacity.Workers), r.Capacity.Request.Events)
	}
	if r.Acknowledged {
		line("Counted:         events that Splunk acknowledged as indexed")
	} else {
		line("Counted:         events that were accepted, not indexed, because the token has no indexer acknowledgment")
	}
	line("Stopped because: %s", reason)
	switch {
	case r.Capacity == nil:
	case r.BlitzLimited:
		line("Blitz itself was the limit, so HEC may take more. Measure again on a faster machine.")
	case r.LowerBound && r.StopReason == StopOverload:
		line("The limit is between %d and %d workers. For a closer result, measure again with a smaller output.hec.batchSize.",
			r.Steps[len(r.Steps)-1].Workers, r.LastWorkers)
	case r.LowerBound:
		line("This is a lower bound: the throughput had not stopped rising.")
	}
	sent := fmt.Sprintf("%d events, %s", r.Sent.Events, size(float64(r.Sent.Bytes)))
	if r.Gzip {
		sent += fmt.Sprintf(" (%s compressed)", size(float64(r.Sent.WireBytes)))
	}
	line("Sent in all:     %s in %.0f s", sent, r.Seconds)
	if open := r.Sent.Events - r.Confirmed.Events; open > 0 {
		verb := "accepted"
		if r.Acknowledged {
			verb = "acknowledged"
		}
		line("                 %d of the events were not %s by the end", open, verb)
	}
	if r.Skipped > 0 {
		line("                 %d events were too large for output.hec.maxContentLength, and not sent", r.Skipped)
	}
	if len(r.Steps) == 0 {
		return
	}

	line("")
	table := tabwriter.NewWriter(b, 0, 0, 2, ' ', tabwriter.AlignRight)
	head, unstable := "workers\tevents/s\tMB/s\t", false
	if r.Gzip {
		head += "compressed MB/s\t"
	}
	_, _ = fmt.Fprintln(table, head+"request time\twaiting for HEC\t\t") // A strings.Builder does not fail.
	for _, s := range r.Steps {
		row := fmt.Sprintf("%d\t%.0f\t%.2f\t", s.Workers, s.EventsPerSecond, s.BytesPerSecond/1e6)
		if r.Gzip {
			row += fmt.Sprintf("%.2f\t", s.WireBytesPerSecond/1e6)
		}
		mark := ""
		if !s.Stable {
			mark, unstable = "*", true
		}
		_, _ = fmt.Fprintf(table, "%s%.0f ms\t%.0f%%\t%s\t\n", row, s.RequestSeconds*1000, s.Waiting*100, mark)
	}
	_ = table.Flush()
	if unstable {
		line("* During this step the rate varied by more than %.0f%%, or fewer than %d requests were completed.", stableWithin*100, minRequests)
	}

	rec, compressed := r.Recommendation, ""
	if r.Gzip {
		compressed = " compressed"
	}
	line("")
	line("Recommended, for about %.0f%% of it: %s, requests of %d events (%d bytes%s)",
		share*100, workers(rec.Workers), rec.RequestEvents, r.requestSize(), compressed)
	if rec.Estimate {
		line("This is an estimate, since one worker was above that already. Measure again with output.hec.batchSize %d.", rec.RequestEvents)
	} else {
		line("This sent %.0f events/s, %.0f%% of the capacity.", rec.EventsPerSecond, 100*rec.EventsPerSecond/r.Capacity.EventsPerSecond)
		if rec.EventsPerSecond < minShare*r.Capacity.EventsPerSecond {
			line("One worker more was above %.0f%%. For something in between, measure again with a smaller output.hec.batchSize.", share*100)
		}
	}
	line("In the splunk_hec exporter of the OpenTelemetry Collector, for all collectors together:")
	line("  disable_compression: %t", !r.Gzip)
	// The size is a mean. With a limit at the mean, half of the requests would split.
	line("  max_content_length_logs: %d", r.requestSize()*5/4)
	line("  sending_queue:")
	line("    num_consumers: %d", rec.Workers)
	line("    batch:")
	line("      sizer: items")
	line("      min_size: %d", rec.RequestEvents)
	line("      max_size: %d", rec.RequestEvents)
}

// requestSize is the recommended size, counted as max_content_length_logs of the
// collector does.
func (r Report) requestSize() int64 {
	if r.Gzip {
		return r.Recommendation.RequestWireBytes
	}
	return r.Recommendation.RequestBytes
}

func (r Report) rate(s Step) string {
	rate := size(s.BytesPerSecond) + "/s"
	if r.Gzip {
		rate += ", " + size(s.WireBytesPerSecond) + "/s compressed"
	}
	return rate
}

func workers(n int) string {
	if n == 1 {
		return "1 worker"
	}
	return fmt.Sprintf("%d workers", n)
}

// size writes a number of bytes with three digits or more.
func size(n float64) string {
	for _, u := range []struct {
		name string
		size float64
	}{{"GB", 1e9}, {"MB", 1e6}, {"KB", 1e3}} {
		if n >= u.size {
			// Rounded, since 999.6 needs four digits. With three it would be 1e+03.
			digits := max(3, len(strconv.Itoa(int(math.Round(n/u.size)))))
			return strconv.FormatFloat(n/u.size, 'g', digits, 64) + " " + u.name
		}
	}
	return fmt.Sprintf("%.0f bytes", n)
}

var units = map[string]float64{
	"": 1, "b": 1, "kb": 1e3, "mb": 1e6, "gb": 1e9, "tb": 1e12, "kib": 1 << 10, "mib": 1 << 20, "gib": 1 << 30, "tib": 1 << 40,
}

// ParseSize reads a number of bytes such as 500MB, 1.5GB or 2GiB.
func ParseSize(s string) (int64, error) {
	number := strings.TrimRight(s, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ")
	unit, known := units[strings.ToLower(s[len(number):])]
	n, err := strconv.ParseFloat(strings.TrimSpace(number), 64)
	n *= unit
	if err != nil || !known || !(n >= 1 && n < math.MaxInt64) { // NaN is neither.
		return 0, fmt.Errorf("%q must be a size above 0 such as 500MB or 2GB", s)
	}
	return int64(n), nil
}
