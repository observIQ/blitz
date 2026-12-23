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
