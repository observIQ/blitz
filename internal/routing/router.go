// Package routing carries records from the Producers that make them to the
// consumers that take them, by signal type.
//
// A record travels as a pluginv1.Record. The Router looks at its type URL and
// nothing else, and hands on the record it was given, so a type that only plugins
// know passes through like any other.
//
// The Router has no queues. A consumer that is slow to return holds up the
// Producer, and through the stream of Generate the plugin behind it. An Output
// plugin has a queue of its own, see pluginOutput.
package routing

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/observiq/blitz/generator/count"
	pluginv1 "github.com/observiq/blitz/proto/blitz/plugin/v1"
	"go.opentelemetry.io/otel/metric"
	"go.uber.org/zap"
)

var (
	// ErrDropped is matched by the error of Route when a record has nowhere to go:
	// its type was not declared, no consumer takes the type, or none could use it.
	// Unlike any other error, it says nothing about the health of a consumer.
	ErrDropped = errors.New("record dropped")
	// ErrUnusable is matched by the error of a Failure when the consumer can never
	// take the record, though it takes the type. The record then counts as
	// delivered if another consumer takes it.
	ErrUnusable = errors.New("record cannot be used")
)

// Consumer takes records of the types it names. It is called from several
// goroutines.
type Consumer interface {
	// TypeURLs returns the types it takes. The answer is always the same.
	TypeURLs() []string
	// Consume takes records, all of these types, and reports the ones it did not
	// take, each once. It returns when it is ready for more, which is what slows the
	// Producer down, and soon after ctx ends.
	//
	// When the run has a count, ctx carries the permit that the records share. A
	// consumer that delivers after it returns takes count.Hold(ctx) first.
	//
	// Other consumers get the same records, so it must not change them. It may keep
	// a record, but not the slice.
	Consume(ctx context.Context, records []*pluginv1.Record) []Failure
}

// Failure is a record that a consumer did not take.
type Failure struct {
	// Index is the position of the record in the call to Consume.
	Index int
	// Err is why. It matches ErrUnusable when no other try could help.
	Err error
}

// Router knows which consumers take which type. It is safe for concurrent use.
type Router struct {
	consumers []Consumer
	byType    map[string][]int // positions in consumers, for each type
	metrics   *Metrics
}

// NewRouter returns a Router for a fixed set of consumers. A nil mp is the process
// global.
func NewRouter(mp metric.MeterProvider, consumers ...Consumer) (*Router, error) {
	metrics, err := NewMetrics(mp)
	if err != nil {
		return nil, fmt.Errorf("build routing metrics: %w", err)
	}
	r := &Router{consumers: slices.Clone(consumers), byType: map[string][]int{}, metrics: metrics}
	for i, c := range consumers {
		for _, typeURL := range c.TypeURLs() {
			if !slices.Contains(r.byType[typeURL], i) {
				r.byType[typeURL] = append(r.byType[typeURL], i)
			}
		}
	}
	return r, nil
}

// Source returns the way in for one Producer, which declares the types it makes.
// The name is for logs and metrics.
func (r *Router) Source(name string, typeURLs []string, logger *zap.Logger) *Source {
	s := &Source{
		router: r,
		name:   name,
		logger: logger.With(zap.String("producer", name)),
		routes: make(map[string][]int, len(typeURLs)),
		warned: map[warning]struct{}{},
	}
	for _, typeURL := range typeURLs {
		s.routes[typeURL] = r.byType[typeURL]
	}
	return s
}

// Source is the way into a Router for one Producer. It is safe for concurrent use.
type Source struct {
	router *Router
	name   string
	logger *zap.Logger
	routes map[string][]int // for each declared type. Read-only.

	mu     sync.Mutex
	warned map[warning]struct{}
}

// Unconsumed returns the declared types that no consumer takes, sorted. Records of
// these types are dropped.
func (s *Source) Unconsumed() []string {
	var types []string
	for typeURL, consumers := range s.routes {
		if len(consumers) == 0 {
			types = append(types, typeURL)
		}
	}
	slices.Sort(types)
	return types
}

// parcel is the part of a batch that goes to one consumer.
type parcel struct {
	records []*pluginv1.Record
	indexes []int // where each record is in the batch
}

// fate is what became of a record.
type fate struct {
	takers   int // consumers that took it
	unusable error
	failed   error
}

// Route hands records to every consumer of their types, in order, and returns when
// all of them are ready for more. A record of a type that was not declared, or that
// has no consumer, is dropped, and the others go on.
//
// The error is nil when every record was taken by a consumer. Otherwise it is about
// one of the others: a failure if there is any, or else ErrDropped. So a consumer
// that fails does not slow the Producer down while another one takes the records.
//
// Route does not repeat anything, and leaves the count permit in ctx to the caller,
// who settles it with this error. If a consumer failed, the permit comes back in any
// case, because a record counts only when every consumer that can use it has it. All
// records of a call share the permit.
func (s *Source) Route(ctx context.Context, records []*pluginv1.Record) error {
	if len(records) == 0 {
		return nil
	}
	s.router.metrics.BlitzRoutingRecordsCounter.Add(ctx, int64(len(records)), s.name)

	var dropped error
	drops := map[dropReasonValue]int64{}
	drop := func(reason dropReasonValue, rec *pluginv1.Record, why error) {
		drops[reason]++
		typeURL := rec.GetPayload().GetTypeUrl()
		dropped = fmt.Errorf("%w: type %s: %w", ErrDropped, shorten(typeURL), why)
		s.warnOnce(reason, typeURL, why)
	}

	parcels := make([]parcel, len(s.router.consumers))
	fates := make([]fate, len(records))
	for i, rec := range records {
		consumers, declared := s.routes[rec.GetPayload().GetTypeUrl()]
		switch {
		case !declared:
			drop(dropReasonUndeclared, rec, errUndeclared)
		case len(consumers) == 0:
			drop(dropReasonUnconsumed, rec, errUnconsumed)
		}
		fates[i].takers = len(consumers)
		for _, c := range consumers {
			parcels[c].records = append(parcels[c].records, rec)
			parcels[c].indexes = append(parcels[c].indexes, i)
		}
	}
	for c, p := range parcels {
		if len(p.records) == 0 {
			continue
		}
		for _, f := range s.router.consumers[c].Consume(ctx, p.records) {
			to := &fates[p.indexes[f.Index]]
			to.takers--
			if errors.Is(f.Err, ErrUnusable) {
				to.unusable = f.Err
			} else {
				to.failed = f.Err
			}
		}
	}

	var failed error
	for i, f := range fates {
		switch {
		case f.failed != nil:
			drops[dropReasonFailed]++
			if f.takers > 0 {
				count.Hold(ctx)(f.failed)
			} else {
				failed = f.failed
			}
		case f.takers == 0 && f.unusable != nil:
			drop(dropReasonUnusable, records[i], f.unusable)
		}
	}
	for reason, n := range drops {
		s.router.metrics.BlitzRoutingRecordsDroppedCounter.Add(ctx, n, s.name, reason)
	}
	if failed != nil {
		return failed
	}
	return dropped
}

var (
	errUndeclared = errors.New("the producer did not declare this type")
	errUnconsumed = errors.New("no output takes this type")
)

// maxWarnings is how many different problems of one Producer are logged. The
// metric counts all of them.
const maxWarnings = 20

type warning struct {
	reason  dropReasonValue
	typeURL string
}

// warnOnce logs the first record that is dropped for a reason and type.
func (s *Source) warnOnce(reason dropReasonValue, typeURL string, why error) {
	w := warning{reason, shorten(typeURL)}
	s.mu.Lock()
	_, known := s.warned[w]
	if known || len(s.warned) == maxWarnings {
		s.mu.Unlock()
		return
	}
	s.warned[w] = struct{}{}
	s.mu.Unlock()
	s.logger.Warn("record dropped, and others like it will be without another message",
		zap.String("drop_reason", string(reason)), zap.String("type_url", w.typeURL), zap.Error(why))
}

// shorten limits a type URL, which can be anything a plugin makes up.
func shorten(typeURL string) string {
	const limit = 200
	if len(typeURL) > limit {
		return strings.ToValidUTF8(typeURL[:limit], "") + "..."
	}
	return typeURL
}
