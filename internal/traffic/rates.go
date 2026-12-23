package traffic

import (
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"sync"

	"github.com/observiq/blitz/internal/datagen"
)

// Always is the window that a rate holds from when it holds for all time.
const Always = math.MinInt64

// mostMicros is the most that a rate can be: a million records a second.
const mostMicros = 1_000_000_000_000

// Rates are the loads of the generators of every instance: how many records a
// second they send about each program. It is the one thing that the environment
// does not tell. It is safe for concurrent use.
type Rates struct {
	mu        sync.RWMutex
	instances map[string][]Load // in order of From
}

// Load is the rates of one instance's generators, from a window on. Until then
// the instance's earlier Load holds, or none.
type Load struct {
	From  int64  `json:"from"`
	Rates []Rate `json:"rates"` // in order of the program, each once
}

// Rate is how many records a second, in millionths, are about a program.
type Rate struct {
	MachineID string `json:"machine_id"`
	Software  string `json:"software"`
	Micros    int64  `json:"micros_per_second"`
}

// NewRates returns Rates that know of no instance.
func NewRates() *Rates { return &Rates{instances: map[string][]Load{}} }

// at returns the rate of all generators for a program in a window. ok is false
// when no generator speaks for it.
func (r *Rates) at(e datagen.Endpoint, window int64) (micros int64, ok bool) {
	if e.Software == "" {
		return 0, false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, loads := range r.instances {
		for _, l := range slices.Backward(loads) {
			if l.From > window {
				continue
			}
			if i, found := slices.BinarySearchFunc(l.Rates, e, compareRate); found {
				micros, ok = micros+l.Rates[i].Micros, true
			}
			break
		}
	}
	return micros, ok
}

func compareRate(r Rate, e datagen.Endpoint) int {
	if c := strings.Compare(r.MachineID, e.MachineID); c != 0 {
		return c
	}
	return strings.Compare(r.Software, e.Software)
}

// RatesOf returns the rates of the generators bound in env that speak for a program.
func RatesOf(env *datagen.Environment) []Rate {
	sums := map[datagen.Endpoint]int64{}
	for _, m := range env.Machines() {
		for _, b := range env.GeneratorsOn(m) {
			if b.Program != "" {
				e := datagen.Endpoint{MachineID: m.ID, Software: b.Program}
				sums[e] = min(sums[e]+int64(math.Round(min(b.EventsPerSecond()*1e6, mostMicros))), mostMicros)
			}
		}
	}
	out := make([]Rate, 0, len(sums))
	for e, micros := range sums {
		out = append(out, Rate{e.MachineID, e.Software, micros})
	}
	slices.SortFunc(out, func(a, b Rate) int {
		return compareRate(a, datagen.Endpoint{MachineID: b.MachineID, Software: b.Software})
	})
	return out
}

// Set records the rates of an instance. The first ones that are known hold for all
// time. When it comes back with other rates, those hold from the given window on, or
// from the one after the last change if that is later. With the same ones it just goes on.
func (r *Rates) Set(instance string, from int64, rates []Rate) {
	r.mu.Lock()
	defer r.mu.Unlock()
	loads := r.instances[instance]
	switch n := len(loads); {
	case n == 0:
		from = Always
	case slices.Equal(loads[n-1].Rates, rates):
		return
	default:
		// Of two for the same window the larger one would count, and not the later one.
		from = max(from, loads[n-1].From+1)
	}
	r.add(instance, Load{From: from, Rates: slices.Clone(rates)})
}

// Drop forgets an instance.
func (r *Rates) Drop(instance string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.instances, instance)
}

// add takes a Load up. The caller holds the lock. Of two for the same window the
// larger one counts, so that everyone ends up with the same.
func (r *Rates) add(instance string, l Load) bool {
	loads := r.instances[instance]
	i, found := slices.BinarySearchFunc(loads, l.From, func(have Load, from int64) int {
		switch {
		case have.From < from:
			return -1
		case have.From > from:
			return 1
		}
		return 0
	})
	switch {
	case !found:
		// Readers keep the old slice.
		r.instances[instance] = slices.Insert(slices.Clone(loads), i, l)
		return true
	case slices.Compare(flat(l.Rates), flat(loads[i].Rates)) > 0:
		loads = slices.Clone(loads)
		loads[i] = l
		r.instances[instance] = loads
		return true
	}
	return false
}

func flat(rates []Rate) []string {
	var out []string
	for _, r := range rates {
		out = append(out, r.MachineID, r.Software, fmt.Sprintf("%020d", r.Micros))
	}
	return out
}

// Marshal returns all that r knows, for another instance to Merge. Loads that
// ended before a window are left out.
func (r *Rates) Marshal(before int64) ([]byte, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make(map[string][]Load, len(r.instances))
	for instance, loads := range r.instances {
		for len(loads) > 1 && loads[1].From <= before {
			loads = loads[1:]
		}
		out[instance] = loads
	}
	return json.Marshal(out)
}

// Merge adds what another instance knows. It reports whether any of it is news.
func (r *Rates) Merge(data []byte) (news bool, err error) {
	var in map[string][]Load
	if err := json.Unmarshal(data, &in); err != nil {
		return false, fmt.Errorf("read the rates of the simulation's generators: %w", err)
	}
	for instance, loads := range in {
		for _, l := range loads {
			for i, rate := range l.Rates {
				if rate.Micros < 0 || rate.Micros > mostMicros {
					return false, fmt.Errorf("instance %q has the rate %d for %q on %q, want 0 to %d", instance, rate.Micros, rate.Software, rate.MachineID, int64(mostMicros))
				}
				if i > 0 && compareRate(l.Rates[i-1], datagen.Endpoint{MachineID: rate.MachineID, Software: rate.Software}) >= 0 {
					return false, fmt.Errorf("the rates of instance %q are not in order", instance)
				}
			}
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, instance := range slices.Sorted(maps.Keys(in)) {
		for _, l := range in[instance] {
			news = r.add(instance, l) || news
		}
	}
	return news, nil
}
