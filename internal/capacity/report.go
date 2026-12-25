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
	// StopPlateau: more load did not bring more events.
	StopPlateau StopReason = "throughput stopped rising"
	// StopBehind: the target accepted much more than it acknowledged.
	StopBehind StopReason = "indexing fell behind"
	// StopOverload: the target refused a request because it was busy, or was too slow.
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

// Volume is an amount of events, which stands for records of any kind.
type Volume struct {
	Events int64 `json:"events"`
	// Bytes are those of the requests before compression.
	Bytes int64 `json:"bytes"`
	// WireBytes are those of the requests as they were sent.
	WireBytes int64 `json:"wireBytes"`
}

// Step is the reading of one load. The rates are those of the events that the target
// acknowledged, or accepted without acknowledgment, or that went out if there is no
// answer. See Report.Proof.
type Step struct {
	// Workers send at the same time.
	Workers            int     `json:"workers"`
	EventsPerSecond    float64 `json:"eventsPerSecond"`
	BytesPerSecond     float64 `json:"bytesPerSecond"`
	WireBytesPerSecond float64 `json:"wireBytesPerSecond"`
	// AcceptedPerSecond is the rate at which the target took events, acknowledged or not.
	AcceptedPerSecond float64 `json:"acceptedPerSecond"`
	// RequestSeconds is the mean time of a request.
	RequestSeconds float64 `json:"requestSeconds"`
	// Request is the mean request.
	Request Volume `json:"request"`
	// Waiting is the share of their time that the workers waited for the target.
	Waiting float64 `json:"waiting"`
	// Stable says that the reading had enough answers, and that both halves of it agree.
	Stable bool `json:"stable"`
	// BlitzLimited says that Blitz itself held the rate down.
	BlitzLimited bool `json:"blitzLimited"`

	load  float64 // workers, records per second, or points in a scrape
	paced bool    // that Blitz kept to this load, and was not just as fast as it could
	used  float64 // the share of its time that the sender or the scrape used
}

// Recommendation is the load of about 70% of the capacity.
type Recommendation struct {
	// Workers is 0 if the output has none, or if nobody confirmed that they are of use.
	Workers          int   `json:"workers"`
	RequestEvents    int64 `json:"requestEvents"`
	RequestBytes     int64 `json:"requestBytes"`
	RequestWireBytes int64 `json:"requestWireBytes"`
	// EventsPerSecond is what this load sent, or the target if it is an estimate. It is
	// 0 for an output that is scraped.
	EventsPerSecond float64 `json:"eventsPerSecond"`
	// Estimate says that the load was worked out from the capacity and not measured.
	Estimate bool `json:"estimate"`
}

// Report is the result of a measurement.
type Report struct {
	Traits Traits `json:"-"`
	// Output is the type of the output.
	Output string `json:"output"`
	// Proof is what the rates prove, and Meaning says it in plain words.
	Proof   Proof  `json:"proof"`
	Meaning string `json:"meaning"`
	// Records are what the events of this report are for this output.
	Records string `json:"records"`
	// Acknowledged says that the rates count indexed events, not accepted ones.
	Acknowledged bool       `json:"acknowledged"`
	Gzip         bool       `json:"gzip"`
	StopReason   StopReason `json:"stopReason"`
	StopDetail   string     `json:"stopDetail,omitempty"`
	// Capacity is the step that stands for the highest rate. It is nil if no step was
	// completed.
	Capacity *Step `json:"capacity"`
	// LowerBound says that Capacity is not known to be the limit of the target.
	LowerBound bool `json:"lowerBound"`
	// BlitzLimited says that this is because Blitz could not send more. With the proof
	// "written" there is no recommendation then.
	BlitzLimited bool `json:"blitzLimited"`
	// SenderLimited says that it is because this output sends one request at a time.
	SenderLimited bool `json:"senderLimited"`
	// TimeoutSeconds is how long a scrape can take, for an output that is scraped.
	// TimeoutAssumed says that the target did not tell.
	TimeoutSeconds float64         `json:"timeoutSeconds,omitempty"`
	TimeoutAssumed bool            `json:"timeoutAssumed,omitempty"`
	Recommendation *Recommendation `json:"recommendation"`
	Steps          []Step          `json:"steps"`
	// LastWorkers is the last number of workers that was tried, completed or not. It is 0
	// if the output has none.
	LastWorkers int     `json:"lastWorkers"`
	Seconds     float64 `json:"seconds"`
	Sent        Volume  `json:"sent"`
	Confirmed   Volume  `json:"confirmed"`
	// Skipped are events that no request had room for.
	Skipped int64 `json:"skipped"`

	last float64 // the last load that was tried, like Step.load, or infinite if it was not paced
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
	line("%s capacity", r.Traits.Title)
	line("")
	r.result(line)
	line("Counted:         %s", r.Meaning)
	switch r.Proof {
	case ProofConfirmed:
		line("Confirmed:       yes, by the answers of the target")
	case ProofWritten:
		line("Confirmed:       no, only written. Nothing says that the target has handled the data")
	case ProofSent:
		line("Confirmed:       no, only sent. Lost packets are not visible to Blitz")
		line("                 Compare with what the target has counted: Blitz sent %d %s", r.Sent.Events, r.Records)
	case ProofGenerated:
		line("Confirmed:       no, nothing was sent")
	}
	reason := string(r.StopReason)
	if r.StopDetail != "" {
		reason += ": " + r.StopDetail
	}
	line("Stopped because: %s", reason)
	r.caveat(line)
	sent := fmt.Sprintf("%d %s, %s", r.Sent.Events, r.Records, size(float64(r.Sent.Bytes)))
	if r.compressed() {
		sent += fmt.Sprintf(" (%s compressed)", size(float64(r.Sent.WireBytes)))
	}
	line("Sent in all:     %s in %.0f s", sent, r.Seconds)
	if open := r.Sent.Events - r.Confirmed.Events; open > 0 {
		verb := "accepted"
		switch {
		case r.Acknowledged:
			verb = "acknowledged"
		case r.Proof != ProofConfirmed:
			verb = "written"
		}
		line("                 %d of the %s were not %s by the end", open, r.Records, verb)
	}
	if r.Skipped > 0 {
		line("                 %d %s were too large for %s, and not sent", r.Skipped, r.Records, r.Traits.SizeSetting)
	}
	if len(r.Steps) == 0 {
		return
	}
	line("")
	r.table(b)
	if r.Recommendation != nil {
		line("")
		r.advice(line)
	}
}

// result writes the main number.
func (r Report) result(line func(string, ...any)) {
	if r.Capacity == nil {
		line("No step was completed, so there is no result.")
		return
	}
	atLeast, c := "", *r.Capacity
	if r.LowerBound {
		atLeast = "at least "
	}
	if r.Traits.Load == ByScrape {
		line("Capacity:        %s%d %s in one scrape, %s", atLeast, c.Request.Events, r.Records, size(float64(c.Request.Bytes)))
		assumed := ""
		if r.TimeoutAssumed {
			assumed = ", which is assumed, since the scraper did not tell"
		}
		line("                 in %.1f s, with a scrape timeout of %g s%s", c.RequestSeconds, r.TimeoutSeconds, assumed)
		return
	}
	label := "Capacity:     "
	if !r.Proof.hasTarget() {
		label = "Speed of Blitz:"
	}
	line("%-16s %s%.0f %s/s, %s", label, atLeast, c.EventsPerSecond, r.Records, r.rate(c))
	switch {
	case r.Traits.Load == ByWorkers && r.Proof == ProofConfirmed:
		line("                 with %s and requests of %d %s", workers(c.Workers), c.Request.Events, r.Records)
	case r.Traits.Load == ByWorkers:
		line("                 with %s", workers(c.Workers))
	case r.Proof == ProofConfirmed:
		line("                 with requests of %d %s, one at a time", c.Request.Events, r.Records)
	}
}

// hardlyWaiting is a share of the time that is as good as none.
const hardlyWaiting = 0.20

// caveat says why the capacity may be higher.
func (r Report) caveat(line func(string, ...any)) {
	switch {
	case r.Capacity == nil:
	case !r.Proof.hasTarget():
		if r.LowerBound {
			line("This is a lower bound: the rate had not stopped rising.")
		}
	case r.StopReason == StopOverload && r.Traits.Load != ByScrape && r.unheld():
		line("The target had not held Blitz back before it stopped taking data. So this is how fast Blitz sent it, and not known to be what the target takes for long.")
	case r.BlitzLimited:
		line("Blitz itself was the limit, so the target may take more. Measure again on a faster machine.")
		if r.Proof == ProofWritten && r.Traits.Load != ByScrape && r.Capacity.Waiting < hardlyWaiting {
			line("The writes hardly had to wait, so this is how fast Blitz fills buffers, not what the target takes.")
		}
	case r.SenderLimited:
		line("The requests were as quick as at a low load, so sending one at a time was the limit, and the target may take more.%s", r.smaller("larger"))
	case r.LowerBound && r.StopReason == StopOverload:
		last := r.Steps[len(r.Steps)-1]
		if math.IsInf(r.last, 1) {
			line("The limit is somewhere above that. The next step was as fast as Blitz can go, and ended before that was measured.")
			break
		}
		if r.Traits.Load != ByWorkers {
			line("The limit is somewhere above that, because the next step was much larger.")
			break
		}
		line("The limit is between %d and %d workers.%s", last.Workers, r.LastWorkers, r.smaller("smaller"))
	case r.LowerBound:
		line("This is a lower bound: the throughput had not stopped rising.")
		if r.unheld() {
			line("The target did not hold Blitz back, so there is no recommendation.")
		}
	}
}

// unheld reports whether the data was only written, without a sign that the target held
// Blitz back.
func (r Report) unheld() bool { return r.Proof == ProofWritten && r.Recommendation == nil }

// smaller recommends another number of records in a request, if there is a setting.
func (r Report) smaller(what string) string {
	if r.Traits.BatchSetting == "" {
		return ""
	}
	return fmt.Sprintf(" For a closer result, measure again with a %s %s.", what, r.Traits.BatchSetting)
}

func (r Report) table(b *strings.Builder) {
	table := tabwriter.NewWriter(b, 0, 0, 2, ' ', tabwriter.AlignRight)
	head := ""
	if r.Traits.Load == ByWorkers {
		head = "workers\t"
	}
	scrape := r.Traits.Load == ByScrape
	if scrape {
		head += r.Records + "\tMB\tscrape time\t"
	} else {
		head += r.Records + "/s\tMB/s\t"
		if r.compressed() {
			head += "compressed MB/s\t"
		}
		if r.Proof.hasTarget() {
			head += "request time\t"
		}
	}
	if r.Proof.hasTarget() {
		head += "waiting for target\t"
	}
	_, _ = fmt.Fprintln(table, head+"\t") // A strings.Builder does not fail.
	unstable := false
	for _, s := range r.Steps {
		row := ""
		if r.Traits.Load == ByWorkers {
			row = fmt.Sprintf("%d\t", s.Workers)
		}
		if scrape {
			row += fmt.Sprintf("%d\t%.2f\t%.2f s\t", s.Request.Events, float64(s.Request.Bytes)/1e6, s.RequestSeconds)
		} else {
			row += fmt.Sprintf("%.0f\t%.2f\t", s.EventsPerSecond, s.BytesPerSecond/1e6)
			if r.compressed() {
				row += fmt.Sprintf("%.2f\t", s.WireBytesPerSecond/1e6)
			}
			if r.Proof.hasTarget() {
				row += millis(s.RequestSeconds) + "\t"
			}
		}
		if r.Proof.hasTarget() {
			row += fmt.Sprintf("%.0f%%\t", s.Waiting*100)
		}
		mark := ""
		if !s.Stable {
			mark, unstable = "*", true
		}
		_, _ = fmt.Fprintf(table, "%s%s\t\n", row, mark)
	}
	_ = table.Flush()
	if unstable {
		_, _ = fmt.Fprintf(b, "* During this step the rate varied by more than %.0f%%, or fewer than %d requests were completed.\n", stableWithin*100, minRequests)
	}
}

// advice writes the recommendation.
func (r Report) advice(line func(string, ...any)) {
	rec := *r.Recommendation
	switch {
	case r.Traits.Load == ByScrape:
		line("Recommended, for about %.0f%% of it: at most %d %s in one scrape", share*100, rec.RequestEvents, r.Records)
	case rec.Workers == 0:
		line("Recommended, for about %.0f%% of it: at most %.0f %s/s", share*100, rec.EventsPerSecond, r.Records)
	default:
		compressed := ""
		if r.compressed() {
			compressed = " compressed"
		}
		line("Recommended, for about %.0f%% of it: %s, requests of %d %s (%d bytes%s)",
			share*100, workers(rec.Workers), rec.RequestEvents, r.Records, r.requestSize(), compressed)
		again := ""
		if r.Traits.BatchSetting != "" {
			again = fmt.Sprintf(" Measure again with %s %d.", r.Traits.BatchSetting, rec.RequestEvents)
		}
		if rec.Estimate {
			line("This is an estimate, since one worker was above that already.%s", again)
			break
		}
		line("This sent %.0f %s/s, %.0f%% of the capacity.", rec.EventsPerSecond, r.Records, 100*rec.EventsPerSecond/r.Capacity.EventsPerSecond)
		if rec.EventsPerSecond < minShare*r.Capacity.EventsPerSecond {
			line("One worker more was above %.0f%%.%s", share*100, r.smaller("smaller"))
		}
	}
	if r.Proof != ProofConfirmed {
		line("Before you rely on this, check at the target that it has got and kept all of the data.")
	}
	if r.Traits.Advice != nil {
		for _, l := range r.Traits.Advice(rec) {
			line("%s", l)
		}
	}
}

func (r Report) compressed() bool { return r.Gzip || r.Traits.Compressed }

// requestSize is the recommended size, as it is sent.
func (r Report) requestSize() int64 {
	if r.compressed() {
		return r.Recommendation.RequestWireBytes
	}
	return r.Recommendation.RequestBytes
}

func (r Report) rate(s Step) string {
	rate := size(s.BytesPerSecond) + "/s"
	if r.compressed() {
		rate += ", " + size(s.WireBytesPerSecond) + "/s compressed"
	}
	return rate
}

func millis(seconds float64) string {
	if seconds < 0.010 {
		return fmt.Sprintf("%.2f ms", seconds*1000) // A write takes far less than a request.
	}
	return fmt.Sprintf("%.0f ms", seconds*1000)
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
