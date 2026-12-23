package main

import (
	"errors"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"

	goplugin "github.com/hashicorp/go-plugin"
	"github.com/observiq/blitz/internal/pluginhost/handshake"
	"github.com/observiq/blitz/sdk/go/blitzplugin/plugintest"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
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
	host := plugintest.NewHost(t, protocol.(*goplugin.GRPCClient).Conn)
	require.Equal(t, codes.InvalidArgument, status.Code(host.Initialize(map[string]any{"doors": []any{}})))
	require.NoError(t, host.Initialize(nil))
	records, err := host.Produce(0)
	require.NoError(t, err)
	require.Len(t, records, 1)
	require.Contains(t, string(records[0].GetPayload().GetValue()), "door=lobby")
	client.Kill()
	require.Zero(t, cmd.ProcessState.ExitCode())
}

// The guide shows this program and its test as they are.
func TestGuide(t *testing.T) {
	guide, err := os.ReadFile("../../README.md")
	require.NoError(t, err)
	blocks := regexp.MustCompile("(?s)```go\n(.*?)```").FindAllStringSubmatch(string(guide), -1)
	shown := func(source string) error {
		for _, block := range blocks {
			if strings.HasSuffix(source, block[1]) {
				return nil
			}
		}
		return errors.New("not in the guide")
	}
	for _, name := range []string{"main.go", "main_test.go"} {
		source, err := os.ReadFile(name)
		require.NoError(t, err)
		require.NoError(t, shown(string(source)), name)
	}
}
