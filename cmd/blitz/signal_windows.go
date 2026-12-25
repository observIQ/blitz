//go:build windows

package main

import (
	"context"

	"go.uber.org/zap"
)

// setupRestartSignal is a no-op on Windows. SIGUSR1 is not available.
func setupRestartSignal(_ context.Context, logger *zap.Logger, counts *finiteCounts) {
	if len(counts.all) > 0 {
		logger.Warn("SIGUSR1 restart signal is not supported on Windows")
	}
}
