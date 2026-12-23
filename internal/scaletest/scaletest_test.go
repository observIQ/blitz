package scaletest

import (
	"crypto/sha256"
	"testing"

	"github.com/stretchr/testify/assert"
)

// failureRecorder is a testing.TB that only notes that the test failed.
type failureRecorder struct {
	testing.TB
	failed bool
}

func (r *failureRecorder) Helper() {}

func (r *failureRecorder) Fatalf(string, ...any) { r.failed = true }

func TestRequireLinearTellsLinearFromQuadraticWork(t *testing.T) {
	hash := func(times int) func() {
		return func() {
			for range times {
				_ = sha256.Sum256(make([]byte, 1<<18))
			}
		}
	}
	quadratic := &failureRecorder{TB: t}
	requireLinear(quadratic, 5, 0, func(machines int) func() { return hash(machines * machines) })
	assert.True(t, quadratic.failed, "work that grows with the square passes")

	linear := &failureRecorder{TB: t}
	RequireLinear(linear, 25, hash)
	assert.False(t, linear.failed, "linear work fails")
}
