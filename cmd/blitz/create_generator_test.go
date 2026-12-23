package main

import (
	"testing"

	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/internal/config"
	"github.com/observiq/blitz/internal/dispatch"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

// A generator that cannot be built is nil, and not a nil pointer in an interface.
func TestCreateGeneratorReturnsNilOnError(t *testing.T) {
	for typ, logger := range map[config.GeneratorType]*zap.Logger{
		config.GeneratorTypeNop:    nil, // all that nop checks
		config.GeneratorTypeWinevt: zap.NewNop(),
	} {
		gen, err := createGenerator(logger, config.Generator{Type: typ}, 0, dispatch.EmbedConsumers{}, nil, nil, embed.NopTelemetry())
		require.Error(t, err, typ)
		require.True(t, gen == nil, "%s: %T", typ, gen)
	}
}
