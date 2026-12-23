//go:build unix

package scaletest

import (
	"crypto/sha256"
	"testing"
	"time"
)

// The time in which other programs have the processor is no work.
func TestRequireLinearIgnoresABusyComputer(t *testing.T) {
	RequireLinear(t, 1, func(machines int) func() {
		return func() {
			for range machines {
				sum := sha256.Sum256(make([]byte, 1<<18))
				_ = sum
			}
			if machines > 1 {
				<-time.After(200 * time.Millisecond) // as long as others can take it away
			}
		}
	})
}
