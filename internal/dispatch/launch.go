package dispatch

import (
	"time"

	"github.com/observiq/blitz/internal/datagen"
)

// SetLaunched tells env when the simulation started, which is when its machines
// booted. That is launched, the start of this process, unless the environment is
// shared with other instances. Then it says so itself, and nothing changes.
func SetLaunched(env *datagen.Environment, shared bool, launched time.Time) {
	if shared {
		// An environment from an older Blitz does not say when the simulation started.
		// An instance that joins it later knows at least of what had happened by then.
		for _, e := range EffectsOf(env) {
			if !e.From.IsZero() && e.From.Before(launched) {
				launched = e.From
			}
		}
	}
	env.SetLaunched(launched)
}
