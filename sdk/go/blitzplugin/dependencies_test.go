package blitzplugin_test

import (
	"os/exec"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A plugin must not link the generators, outputs and configuration of Blitz.
func TestDependencies(t *testing.T) {
	out, err := exec.Command("go", "list", "-deps", "../examples/doorbadges").Output()
	require.NoError(t, err)
	var blitz []string
	for _, name := range strings.Fields(string(out)) {
		if own, ok := strings.CutPrefix(name, "github.com/observiq/blitz/"); ok {
			blitz = append(blitz, own)
		}
		for _, unwanted := range []string{"go.uber.org/zap", "github.com/spf13/", "go.opentelemetry.io/otel"} {
			assert.False(t, strings.HasPrefix(name, unwanted), name)
		}
	}
	assert.ElementsMatch(t, []string{
		"internal/pluginhost/handshake", // Constants, in one place for both sides.
		"proto/blitz/environment/v1",
		"proto/blitz/flow/v1",
		"proto/blitz/plugin/v1",
		"proto/blitz/push/v1",
		"sdk/go/blitzplugin",
		"sdk/go/examples/doorbadges",
	}, blitz)
}
