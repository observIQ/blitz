package control

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime"
	"net/http"
	"slices"
	"time"
)

// The requests of the API. docs/control.md describes them.
const (
	pathStatus  = "/v1/status"
	pathLoad    = "/v1/load"
	pathRestart = "/v1/restart"
	pathReload  = "/v1/reload"
)

// maxBody is the most bytes that a request can have. One for a thousand entries fits.
const maxBody = 64 << 10

// refusal marks a request that is well-formed, but asks for what cannot be done.
type refusal struct{ error }

// answerError is the body of every answer that is not a Status.
type answerError struct {
	Error string `json:"error"`
}

// handler serves the API. It is the same for every transport, which adds its own checks
// in front.
func handler(c *Controller) http.Handler {
	type route struct {
		method string
		do     func(w http.ResponseWriter, r *http.Request) (Status, int, error)
	}
	refusable := func(do func() (Status, error)) func(http.ResponseWriter, *http.Request) (Status, int, error) {
		return func(http.ResponseWriter, *http.Request) (Status, int, error) {
			status, err := do()
			return status, http.StatusConflict, err
		}
	}
	routes := map[string]route{
		pathStatus:  {http.MethodGet, refusable(func() (Status, error) { return c.Status(), nil })},
		pathRestart: {http.MethodPost, refusable(c.Restart)},
		pathReload:  {http.MethodPost, refusable(c.Reload)},
		pathLoad: {http.MethodPost, func(w http.ResponseWriter, r *http.Request) (Status, int, error) {
			changes, code, err := readChanges(w, r)
			if err != nil {
				return Status{}, code, err
			}
			status, err := c.Change(changes)
			return status, http.StatusConflict, err
		}},
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		route, ok := routes[r.URL.Path]
		if !ok {
			answer(w, http.StatusNotFound, answerError{"there is no such request, see docs/control.md"})
			return
		}
		if r.Method != route.method {
			w.Header().Set("Allow", route.method)
			answer(w, http.StatusMethodNotAllowed, answerError{r.URL.Path + " needs " + route.method})
			return
		}
		status, code, err := route.do(w, r)
		if err != nil {
			answer(w, code, answerError{err.Error()})
			return
		}
		answer(w, http.StatusOK, status)
	})
}

func answer(w http.ResponseWriter, code int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(body) // The client is gone if this fails.
}

// readChanges returns the changes that the body of a request asks for, or an error with
// the status code for it.
func readChanges(w http.ResponseWriter, r *http.Request) (map[string]Change, int, error) {
	if kind, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || kind != "application/json" {
		return nil, http.StatusUnsupportedMediaType, errors.New("the Content-Type must be application/json")
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if err != nil {
		if tooLong := new(http.MaxBytesError); errors.As(err, &tooLong) {
			return nil, http.StatusRequestEntityTooLarge, fmt.Errorf("the request is larger than %d bytes", maxBody)
		}
		return nil, http.StatusBadRequest, errors.New("the request ended early")
	}
	changes, err := decodeChanges(body)
	if refused := (refusal{}); errors.As(err, &refused) {
		return nil, http.StatusConflict, err
	}
	return changes, http.StatusBadRequest, err
}

// decodeChanges reads JSON such as {"generators[1]": {"workers": 4, "rate": "10ms"}}.
func decodeChanges(body []byte) (map[string]Change, error) {
	var entries map[string]map[string]json.RawMessage
	dec := json.NewDecoder(bytes.NewReader(body))
	if err := dec.Decode(&entries); err != nil {
		return nil, errors.New(`the request must be JSON such as {"generators[0]": {"workers": 4, "rate": "10ms"}}`)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("the request has something after its JSON object")
	}
	changes := make(map[string]Change, len(entries))
	for _, name := range slices.Sorted(maps.Keys(entries)) {
		var change Change
		for _, setting := range slices.Sorted(maps.Keys(entries[name])) {
			value := entries[name][setting]
			var err error
			switch setting {
			case settingWorkers:
				change.Workers, err = whole(value)
			case settingBatchSize:
				change.BatchSize, err = whole(value)
			case settingRate:
				change.Rate, err = duration(value)
			default:
				return nil, refusal{fmt.Errorf("%s: %w", name,
					notChangeable(fmt.Sprintf("%q", setting), []string{settingWorkers, settingRate, settingBatchSize}))}
			}
			if err != nil {
				return nil, fmt.Errorf("%s: %s %w", name, setting, err)
			}
		}
		changes[name] = change
	}
	return changes, nil
}

func whole(value json.RawMessage) (*int, error) {
	var n *int
	if json.Unmarshal(value, &n) != nil || n == nil {
		return nil, errors.New("must be a whole number")
	}
	return n, nil
}

func duration(value json.RawMessage) (*time.Duration, error) {
	var s string
	if json.Unmarshal(value, &s) == nil {
		if d, err := time.ParseDuration(s); err == nil {
			return &d, nil
		}
	}
	return nil, errors.New(`must be a duration such as "10ms"`)
}
