package count

import (
	"errors"
	"fmt"
	"sync"
)

// Sources are the ones that deliver one count, such as the generators of a run. A
// count whose sources have all stopped for good can never be reached, and this is
// the one place that decides so. It is safe for concurrent use.
type Sources struct {
	mu      sync.Mutex
	sources []func() error // each says why it cannot go on, or nil if it can
}

// Join adds a source. canGoOn reports whether it can still deliver a record, now
// or later. The reason says, in the words of a finished sentence, why the run
// ends when it cannot.
func (s *Sources) Join(reason string, canGoOn func() bool) {
	stuck := errors.New(reason)
	s.Add(func() error {
		if canGoOn() {
			return nil
		}
		return stuck
	})
}

// Add is Join for a source that has more than one reason. stuck returns the present
// one, or nil while the source can go on.
func (s *Sources) Add(stuck func() error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sources = append(s.sources, stuck)
}

// Stuck returns the reasons when no source can go on, each of them once. Records can
// still be on their way then, and reach the count: see Tracker.Drain.
func (s *Sources) Stuck() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var all error
	seen := map[string]bool{}
	for _, stuck := range s.sources {
		err := stuck()
		switch {
		case err == nil:
			return nil
		case seen[err.Error()]:
			continue
		case all == nil:
			all = err
		default:
			all = fmt.Errorf("%w and %w", all, err)
		}
		seen[err.Error()] = true
	}
	return all
}
