package service

import (
	"context"
	"fmt"
	"time"

	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/internal/runtime"
	"github.com/observiq/blitz/output"
	"go.uber.org/zap"
)

// Service manages generators and an output. It delegates orchestration of the
// generators to internal/runtime.Runtime.
type Service struct {
	Output output.Output

	runtime *runtime.Runtime
}

// New creates a new service with multiple generators and a single output.
func New(logger *zap.Logger, generators []embed.ProducerModule, output output.Output, tel embed.TelemetrySettings) (*Service, error) {
	if logger == nil {
		return nil, fmt.Errorf("logger cannot be nil")
	}
	if len(generators) == 0 {
		return nil, fmt.Errorf("generators cannot be empty")
	}
	if output == nil {
		return nil, fmt.Errorf("output cannot be nil")
	}

	// Runtime is decoupled from embed (import-cycle avoidance).
	modules := make([]runtime.Module, len(generators))
	for i, gen := range generators {
		modules[i] = gen
	}

	rt, err := runtime.New(logger, modules, tel.TracerProvider, tel.MeterProvider)
	if err != nil {
		return nil, err
	}

	return &Service{Output: output, runtime: rt}, nil
}

// Start starts all generators. When one fails to start, those already started
// are stopped again. Callers must NOT call Stop after Start returned an error.
func (s *Service) Start() error {
	return s.runtime.Start(context.Background())
}

// Stop stops all generators and the output. Stop will block for up to 30 seconds.
func (s *Service) Stop() error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// Stop the Runtime which stops the generators in reverse declared order.
	var firstErr error
	if err := s.runtime.Stop(ctx); err != nil && firstErr == nil {
		firstErr = err
	}

	if err := s.Output.Stop(ctx); err != nil && firstErr == nil {
		firstErr = fmt.Errorf("stop output: %w", err)
	}

	return firstErr
}
