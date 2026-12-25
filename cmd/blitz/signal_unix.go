//go:build !windows

package main

import (
	"os"
	"os/signal"
	"syscall"

	"go.uber.org/zap"
)

// catchSignals returns the signals that restart the counts (SIGUSR1) and reload the
// configuration (SIGUSR2), until stop. Without it, both end the process. One that arrives
// while Blitz still starts waits for whoever reads the channel.
func catchSignals(*zap.Logger) (restart, reload <-chan os.Signal, stop func()) {
	usr1, usr2 := make(chan os.Signal, 1), make(chan os.Signal, 1)
	signal.Notify(usr1, syscall.SIGUSR1)
	signal.Notify(usr2, syscall.SIGUSR2)
	return usr1, usr2, func() {
		signal.Stop(usr1)
		signal.Stop(usr2)
	}
}
