//go:build !windows

package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"go.uber.org/zap"
)

// setupRestartSignal listens for SIGUSR1 and resets every count,
// allowing generation to resume in idle mode. The goroutine exits when
// ctx is cancelled.
func setupRestartSignal(ctx context.Context, logger *zap.Logger, counts *finiteCounts) {
	if len(counts.all) == 0 {
		return
	}

	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, syscall.SIGUSR1)

	go func() {
		defer signal.Stop(sigChan)
		for {
			select {
			case <-ctx.Done():
				return
			case <-sigChan:
				logger.Info("Received SIGUSR1, resetting generation count")
				counts.reset()
			}
		}
	}()
}
