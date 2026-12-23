//go:build !unix

package scaletest

import (
	"testing"
	"time"
)

var started = time.Now()

// busy returns the time since the start, for systems whose count of processor time is
// missing or too coarse.
func busy(testing.TB) time.Duration { return time.Since(started) }
