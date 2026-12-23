package main

import (
	"os"
	"os/exec"
	"testing"

	goplugin "github.com/hashicorp/go-plugin"
	"github.com/observiq/blitz/internal/pluginhost/handshake"
	"github.com/observiq/blitz/sdk/go/blitzplugin/plugintest"
	"github.com/stretchr/testify/require"
)

// The test binary runs itself again as the plugin.
func TestMain(m *testing.M) {
	if cookie := handshake.Config(); os.Getenv(cookie.MagicCookieKey) == cookie.MagicCookieValue {
		main()
		return
	}
	os.Exit(m.Run())
}

func TestProcess(t *testing.T) {
	self, err := os.Executable()
	require.NoError(t, err)
	cmd := exec.Command(self)
	client := goplugin.NewClient(&goplugin.ClientConfig{
		HandshakeConfig:  handshake.Config(),
		Plugins:          goplugin.PluginSet{},
		Cmd:              cmd,
		AllowedProtocols: []goplugin.Protocol{goplugin.ProtocolGRPC},
	})
	defer client.Kill()
	protocol, err := client.Client()
	require.NoError(t, err)
	require.NoError(t, plugintest.NewHost(t, protocol.(*goplugin.GRPCClient).Conn).Initialize(nil))
	client.Kill()
	require.Zero(t, cmd.ProcessState.ExitCode())
}
