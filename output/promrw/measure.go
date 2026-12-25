package promrw

import (
	"cmp"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/golang/snappy"
	"github.com/observiq/blitz/internal/capacity"
	"github.com/observiq/blitz/output"
)

var _ capacity.Output = (*Output)(nil)

// Measure implements capacity.Output.
func (o *Output) Measure(m *capacity.Meter) { o.probe.Measure(m) }

// CapacityTraits implements capacity.Output. There is one sender, which keeps the samples
// of each series in order, so the load rises with the rate of the generator.
func (o *Output) CapacityTraits() capacity.Traits {
	return capacity.Traits{
		Title: "Prometheus remote write", Load: capacity.ByRate, Proof: capacity.ProofConfirmed, Records: "samples",
		Meaning:   "samples in requests that the endpoint answered with success",
		OneSender: true, Compressed: true, BatchSetting: "output.prometheus-remote-write.batchSize",
	}
}

// postMeasured sends a request once. Sending it again would hide that the endpoint has
// refused it. After the end of the measurement it sends nothing and returns
// capacity.ErrEnded.
func (o *Output) postMeasured(m *capacity.Meter, series int64, body []byte) error {
	raw, err := snappy.DecodedLen(body)
	if err != nil {
		return err // Safety net: encode made it.
	}
	v := capacity.Volume{Events: series, Bytes: int64(raw), WireBytes: int64(len(body))}
	if !m.Begin(v) {
		return capacity.ErrEnded
	}
	start := o.clock.Now()
	if err := o.post(body); err != nil {
		var refused *statusError
		busy := errors.As(err, &refused) && (refused.code == http.StatusTooManyRequests ||
			refused.code == http.StatusServiceUnavailable || refused.code == http.StatusGatewayTimeout)
		m.Fail(busy || capacity.TimedOut(err), err.Error())
		if o.metrics != nil {
			o.metrics.recordPostFailed(o.postCtx)
		}
		return err
	}
	m.Accept(v)(nil)
	if o.metrics != nil {
		o.metrics.recordPostLatency(o.postCtx, output.DurationMillis(o.clock.Since(start)))
	}
	return nil
}

// safeEndpoint returns the endpoint without what can be a credential.
func (o *Output) safeEndpoint() string {
	u, err := url.Parse(o.endpoint)
	if err != nil {
		return "the endpoint" // Safety net: New has parsed it.
	}
	return (&url.URL{Scheme: u.Scheme, Host: u.Host, Path: u.Path}).String()
}

// maxSnippet is how much of an answer an error has.
const maxSnippet = 512

// snippet returns the beginning of an answer of the endpoint for an error. It searches
// for credentials first, since a part of one would not be found after the cut. When cut
// is set, the answer goes on after body, so its end can be a part of one too.
func (o *Output) snippet(body []byte, cut bool) string {
	text := o.withoutSecrets(string(body))
	if cut {
		text = withoutStart(text, o.secrets())
	}
	if len(text) > maxSnippet {
		text = text[:maxSnippet]
	}
	return strings.TrimSpace(strings.ToValidUTF8(text, ""))
}

// withoutStart cuts the beginning of a secret off the end of text.
func withoutStart(text string, secrets []string) string {
	end := len(text)
	for _, secret := range secrets {
		for n := min(len(secret), len(text)); n > len(text)-end; n-- {
			if strings.HasSuffix(text, secret[:n]) {
				end = len(text) - n
			}
		}
	}
	return text[:end]
}

// withoutSecrets removes the credentials of the configuration from an answer of the
// endpoint, which can repeat them.
func (o *Output) withoutSecrets(text string) string {
	for _, secret := range o.secrets() {
		text = strings.ReplaceAll(text, secret, "***")
	}
	return text
}

// secrets returns what can be a credential in the configuration, in each form that the
// endpoint sees. The longest come first, since one can be a part of another.
func (o *Output) secrets() []string {
	var all []string
	login := func(text string) {
		user, password, _ := strings.Cut(text, ":")
		if password == "" {
			password = user // Some services take a key as the user name.
		}
		all = append(all, text, password)
	}
	for _, value := range o.headers {
		fields := strings.Fields(value)
		all = append(append(all, value), fields...)
		if len(fields) == 2 && strings.EqualFold(fields[0], "Basic") {
			if text, err := base64.StdEncoding.DecodeString(fields[1]); err == nil {
				login(string(text))
			}
		}
	}
	if u, err := url.Parse(o.endpoint); err == nil {
		if u.User != nil { // The client makes a header of it.
			password, _ := u.User.Password()
			text := u.User.Username() + ":" + password
			all = append(all, base64.StdEncoding.EncodeToString([]byte(text)))
			login(text)
		}
		all = append(all, u.RawQuery)
		for _, values := range u.Query() {
			all = append(all, values...)
		}
	}
	for _, secret := range all {
		quoted, _ := json.Marshal(secret)
		all = append(all, string(quoted[1:len(quoted)-1])) // As it is in an answer in JSON.
	}
	// Nothing that short is a secret, and "1" is in many answers.
	all = slices.DeleteFunc(all, func(secret string) bool { return len(secret) <= 3 })
	slices.SortFunc(all, func(a, b string) int { return cmp.Compare(len(b), len(a)) })
	return all
}

// cleanError is an error with a text that has no credentials.
type cleanError struct {
	error
	text string
}

func (e cleanError) Error() string { return e.text }
func (e cleanError) Unwrap() error { return e.error }
