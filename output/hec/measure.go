package hec

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/goccy/go-json"
	"github.com/observiq/blitz/generator/count"
	"github.com/observiq/blitz/internal/capacity"
	"github.com/observiq/blitz/internal/config"
)

var errNoACK = errors.New("HEC accepted a request without an ID for its acknowledgment")

var _ capacity.Raiser = (*HEC)(nil)

// Measure makes the output ask m before each request from now on, and tell it the
// result.
func (h *HEC) Measure(m *capacity.Meter) { h.load.meter.Store(m) }

// RaiseLoad implements capacity.Raiser.
func (h *HEC) RaiseLoad(workers int) error {
	_, batchSize := h.Load()
	return h.SetLoad(workers, batchSize)
}

// CapacityTraits implements capacity.Output.
func (h *HEC) CapacityTraits() capacity.Traits {
	meaning := "events that were accepted, not indexed, because the token has no indexer acknowledgment"
	if h.cfg.enableACK {
		meaning = "events that Splunk acknowledged as indexed"
	}
	return capacity.Traits{
		Title: "Splunk HEC", Load: capacity.ByWorkers, Proof: capacity.ProofConfirmed, Records: "events", Meaning: meaning,
		Compressed:   h.cfg.compression == config.HECCompressionGzip,
		BatchSetting: "output.hec.batchSize", SizeSetting: "output.hec.maxContentLength",
		Advice: h.advice,
	}
}

// advice returns the settings of the collector's exporter, whose content length counts
// what is sent.
func (h *HEC) advice(rec capacity.Recommendation) []string {
	gzip := h.cfg.compression == config.HECCompressionGzip
	size := rec.RequestBytes
	if gzip {
		size = rec.RequestWireBytes
	}
	return append([]string{
		"In the splunk_hec exporter of the OpenTelemetry Collector, for all collectors together:",
		fmt.Sprintf("  disable_compression: %t", !gzip),
		// The size is a mean. With a limit at the mean, half of the requests would split.
		fmt.Sprintf("  max_content_length_logs: %d", size*5/4),
	}, capacity.CollectorQueue(rec)...)
}

// measured tells the meter the result of a request, and returns the function that tells
// it about the acknowledgment.
func (w *worker) measured(m *capacity.Meter, v capacity.Volume, resp *hecResponse, err *sendError) func(error) {
	if err != nil {
		m.Fail(err.overload, err.Error())
		return nil
	}
	settle := m.Accept(v)
	if resp.Code != 0 {
		m.Stop(capacity.StopOverload, codeError(resp.redacted(w.cfg.token), http.StatusOK).Error())
	}
	if w.tracker != nil && resp.AckID == nil {
		m.Stop(capacity.StopError, errNoACK.Error())
		return nil
	}
	return settle
}

// await tracks a batch until HEC acknowledges it. The payload is there to be sent again,
// so without retries it does not have to stay in memory.
func (w *worker) await(id int64, payload []byte, sends count.Sends) {
	if w.cfg.maxRetries == 0 {
		payload = nil
	}
	w.tracker.track(id, payload, sends)
}

// HEC codes of a 400 that answers the question of ACKEnabled with no.
const (
	codeEventRequired = 12 // It took the question for an event, as the collector's receiver does.
	codeACKDisabled   = 14
)

// ACKEnabled asks HEC whether the token has indexer acknowledgment on. An endpoint that
// does not know the question has none. Any other answer, such as that of a load balancer
// without a server behind it, does not tell and is an error, and so is none at all.
func ACKEnabled(ctx context.Context, client *http.Client, baseURL, token string) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+ackEndpoint, strings.NewReader(`{"acks":[0]}`))
	if err != nil {
		return false, fmt.Errorf("create request: %w", err)
	}
	req.Header.Set("Authorization", "Splunk "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Splunk-Request-Channel", generateChannelID())
	resp, err := client.Do(req)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseSize))
	if err != nil {
		return false, fmt.Errorf("read response: %w", err)
	}
	var answer struct {
		hecResponse
		ackResponse
	}
	_ = json.Unmarshal(body, &answer) // A proxy may answer with something else.
	switch status := resp.StatusCode; {
	case status == http.StatusOK:
		return answer.Acks != nil, nil
	case status == http.StatusNotFound,
		status == http.StatusBadRequest && (answer.Code == codeACKDisabled || answer.Code == codeEventRequired):
		return false, nil
	case answer.Text == "":
		return false, statusError(status)
	default:
		return false, codeError(answer.redacted(token), status)
	}
}

// redacted returns the response without the token, in case a server repeats it.
func (r hecResponse) redacted(token string) hecResponse {
	r.Text = strings.ReplaceAll(r.Text, token, "[token]")
	return r
}
