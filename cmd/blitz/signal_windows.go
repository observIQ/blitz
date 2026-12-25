//go:build windows

package main

import (
	"os"

	"go.uber.org/zap"
)

// catchSignals returns no signals, since Windows has neither SIGUSR1 nor SIGUSR2.
func catchSignals(logger *zap.Logger) (restart, reload <-chan os.Signal, stop func()) {
	logger.Debug("Windows has no SIGUSR1 and SIGUSR2, use blitz control to restart the count and to reload the configuration")
	return nil, nil, func() {}
}
