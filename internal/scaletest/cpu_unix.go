//go:build unix

package scaletest

import (
	"syscall"
	"testing"
	"time"
)

// busy returns how much processor time this process has used. It stands still while other
// programs have the processor.
func busy(t testing.TB) time.Duration {
	var u syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &u); err != nil {
		t.Fatalf("read the processor time: %v", err)
	}
	return time.Duration(u.Utime.Nano() + u.Stime.Nano())
}
