package capacitytest

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"sync"
	"time"
)

// HECToken is the one that HEC takes.
const HECToken = "secret-capacity-token"

// HEC is a HEC endpoint that takes only so many events in a second.
type HEC struct {
	Limit   float64       // events per second, 0 for no limit
	Base    time.Duration // what every request takes at least
	ACK     bool          // the token has indexer acknowledgment on
	Queue   bool          // answer at once, and index at the limit
	Refuse  bool          // answer 503 over the limit instead of waiting
	Slowed  float64       // the limit is this share of itself with more than 4 requests at once
	WarnAt  int           // answer code 24 after so many events
	NoIndex bool          // refuse the index

	// These are for after the run. Total can be called at any time.
	Events  int
	Raw     int // bytes of the requests without compression
	Refused int
	After   int // requests that came later than 1 second after the first refusal
	Gzipped bool

	mu      sync.Mutex
	next    time.Time // when the next event has its turn
	active  int
	firstNo time.Time
	acks    map[string]map[string]time.Time // by channel and ID: when it is indexed
}

func (s *HEC) answer(w http.ResponseWriter, status, code int, text string) {
	w.WriteHeader(status)
	_, _ = fmt.Fprintf(w, `{"text":%q,"code":%d}`, text, code)
}

func (s *HEC) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Splunk "+HECToken {
		s.answer(w, http.StatusForbidden, 4, "Invalid token")
		return
	}
	if r.URL.Path == "/services/collector/ack" {
		s.serveACK(w, r)
		return
	}
	var body io.Reader = r.Body
	if r.Header.Get("Content-Encoding") == "gzip" {
		z, err := gzip.NewReader(r.Body)
		if err != nil {
			s.answer(w, http.StatusBadRequest, 6, "Invalid data format")
			return
		}
		body = z
	}
	b, _ := io.ReadAll(body)
	if s.NoIndex {
		s.answer(w, http.StatusBadRequest, 7, "Incorrect index")
		return
	}
	n := bytes.Count(b, []byte("\n"))
	turn, id, ok := s.take(r, n, len(b))
	if !ok {
		s.answer(w, http.StatusServiceUnavailable, 9, "Server is busy")
		return
	}
	if s.Queue {
		turn = time.Time{}
	}
	timer := time.NewTimer(max(s.Base, time.Until(turn)+s.Base))
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-r.Context().Done():
	}
	s.mu.Lock()
	s.active--
	warn := s.WarnAt > 0 && s.Events > s.WarnAt
	s.mu.Unlock()
	switch {
	case warn:
		s.answer(w, http.StatusOK, 24, "Queue is nearing capacity")
	case s.ACK:
		_, _ = fmt.Fprintf(w, `{"text":"Success","code":0,"ackId":%s}`, id)
	default:
		s.answer(w, http.StatusOK, 0, "Success")
	}
}

// take gives a request with n events its turn.
func (s *HEC) take(r *http.Request, n, size int) (turn time.Time, id string, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	if !s.firstNo.IsZero() && now.Sub(s.firstNo) > time.Second {
		s.After++
	}
	s.Gzipped = s.Gzipped || r.Header.Get("Content-Encoding") == "gzip"
	if earliest := now.Add(-lag); s.next.Before(earliest) {
		s.next = earliest
	}
	limit := s.Limit
	if s.Slowed > 0 && s.active >= 4 {
		limit *= s.Slowed
	}
	if s.Refuse && s.next.After(now.Add(queue(s.Base))) {
		s.Refused++
		if s.firstNo.IsZero() {
			s.firstNo = now
		}
		return turn, "", false
	}
	if limit > 0 {
		s.next = s.next.Add(time.Duration(float64(n) / limit * float64(time.Second)))
		if !s.Refuse {
			turn = s.next
		}
	}
	s.Events += n
	s.Raw += size
	s.active++
	if s.ACK {
		channel := r.Header.Get("X-Splunk-Request-Channel")
		if s.acks == nil {
			s.acks = map[string]map[string]time.Time{}
		}
		if s.acks[channel] == nil {
			s.acks[channel] = map[string]time.Time{}
		}
		id = strconv.Itoa(len(s.acks[channel]))
		s.acks[channel][id] = s.next
	}
	return turn, id, true
}

func (s *HEC) serveACK(w http.ResponseWriter, r *http.Request) {
	if !s.ACK {
		s.answer(w, http.StatusBadRequest, 14, "ACK is disabled")
		return
	}
	var asked struct{ Acks []int }
	_ = json.NewDecoder(r.Body).Decode(&asked)
	s.mu.Lock()
	defer s.mu.Unlock()
	answer := map[string]bool{}
	for _, n := range asked.Acks {
		id := strconv.Itoa(n)
		at, known := s.acks[r.Header.Get("X-Splunk-Request-Channel")][id]
		answer[id] = known && !at.After(time.Now())
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"acks": answer})
}

// Total returns how many events it has taken, also while it works.
func (s *HEC) Total() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.Events
}
