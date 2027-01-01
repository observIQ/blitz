package dispatch

import (
	"time"

	"github.com/observiq/blitz/internal/datagen"
)

// SetLaunched tells env when the simulation started, which is when its machines
// booted. That is launched, the start of this process, unless the environment is
// shared with other instances. Then it says so itself. See also Environment.Booted.
func SetLaunched(env *datagen.Environment, shared bool, launched time.Time) {
	switch {
	case !env.Launched().IsZero():
		// It is known. The call below only finds out whether the clock here is behind.
	case env.Traffic != nil && (shared || env.Traffic.Start.Before(launched)):
		// An environment from an older Blitz does not say when the simulation started,
		// but its traffic starts soon after. In a new one it can only start earlier when
		// the clock was set back meanwhile.
		launched = env.Traffic.Start
	case shared:
		// An instance that joins an older Blitz later knows at least of what had
		// happened by then.
		for _, e := range EffectsOf(env) {
			if !e.From.IsZero() && e.From.Before(launched) {
				launched = e.From
			}
		}
	}
	env.SetLaunched(launched)
}
