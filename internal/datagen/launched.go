package datagen

import (
	"fmt"
	"time"
)

// SetLaunched records when the simulation started, unless Start says so already.
// Every machine booted then, so its uptime counts from there until something reboots
// it. Call it before anything reads the environment.
func (e *Environment) SetLaunched(t time.Time) {
	if e == nil {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.Start.IsZero() {
		e.Start = t.Round(0) // the wall clock, which the simulated times are in
	}
	if now := time.Now().Round(0); e.behind.IsZero() && now.Before(e.Start) {
		e.behind = now
	}
}

// Launched returns when the simulation started, or zero when nobody has said so.
func (e *Environment) Launched() time.Time {
	if e == nil {
		return time.Time{}
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.Start
}

// Booted returns when the machines booted, by the clock of this instance. That is
// Launched, unless the clock is behind that of the instance that built the environment and
// was not there yet at SetLaunched. The machines then count from that moment on, so that no
// uptime is negative and nothing starts in the future.
func (e *Environment) Booted() time.Time {
	if e == nil {
		return time.Time{}
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.behind.IsZero() {
		return e.behind
	}
	return e.Start
}

// ValidateStart reports whether env starts at a time that can be counted from, when it
// says so at all. A time.Duration holds 292 years.
func ValidateStart(env *Environment) error {
	if env.Start.IsZero() {
		return nil
	}
	if year := env.Start.Year(); year < 1970 || year > 2200 {
		return fmt.Errorf("the simulation starts in the year %d, want 1970 to 2200", year)
	}
	return nil
}
