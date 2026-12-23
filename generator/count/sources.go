package count

import (
	"fmt"
	"slices"
	"strings"
	"sync"
)

// Sources are the ones that deliver a run's count, such as its generators. A run
// whose sources have all stopped for good can never reach the count, and this is
// the one place that decides so. It is safe for concurrent use.
type Sources struct {
	mu      sync.Mutex
	sources []source
}

type source struct {
	reason  string
	canGoOn func() bool
}

// Join adds a source. canGoOn reports whether it can still deliver a record, now
// or later. The reason says, in the words of a finished sentence, why the run
// ends when it cannot.
func (s *Sources) Join(reason string, canGoOn func() bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sources = append(s.sources, source{reason, canGoOn})
}

// Lost returns an error when no source can go on and the count of t is not
// reached. While a record is still on its way it returns nil, since that one may
// be the last.
func (s *Sources) Lost(t *Tracker) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var reasons []string
	for _, src := range s.sources {
		if src.canGoOn() {
			return nil
		}
		if !slices.Contains(reasons, src.reason) {
			reasons = append(reasons, src.reason)
		}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(reasons) == 0 || t.reserved > t.delivered || t.delivered >= t.target {
		return nil
	}
	return fmt.Errorf("%d of %d records delivered, %s", t.delivered, t.target, strings.Join(reasons, " and "))
}
