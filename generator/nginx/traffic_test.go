package nginx

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/generator"
	"github.com/observiq/blitz/internal/traffic/traffictest"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

func TestRequestsAreThoseOfTheEnvironment(t *testing.T) {
	env, model, _, clock := traffictest.New(t, 60)
	server := traffictest.Server(t, env, "https")
	g, err := New(zap.NewNop(), 1, time.Second, newMockWriter(), embed.NopTelemetry(), generator.WithRequests(model.Requests(server)))
	require.NoError(t, err)
	reference := model.Requests(server)
	answered, repeated, unasked := 0, 0, 0
	for range 1000 {
		clock.Advance(time.Second)
		want, again, ok := reference.Next()
		data, err := g.generateNginxLogData()
		require.NoError(t, err)
		if !ok {
			unasked++
			require.Equal(t, "127.0.0.1", data.remoteAddr, "no client that nobody else knows")
			require.Equal(t, "-", data.xForwardedFor)
			continue
		}
		require.Equal(t, want.Client.IP.String(), data.remoteAddr)
		require.EqualValues(t, want.Response, data.bodyBytes)
		require.Equal(t, "-", data.xForwardedFor)
		if !again {
			answered++
			require.NotContains(t, []int{204, 304}, data.statusCode)
			require.NotRegexp(t, "^HEAD ", data.request)
			continue
		}
		repeated++
		if data.statusCode < 500 {
			require.Equal(t, "INFO", data.severity)
			require.Contains(t, []int{204, 304}, data.statusCode)
			if data.statusCode == 304 {
				require.Regexp(t, "^(GET|HEAD) ", data.request)
			}
		}
		record, err := formatAsNginxCombined(data, g.static)
		require.NoError(t, err)
		require.Contains(t, record.Message, fmt.Sprintf(`" %d 0 "`, data.statusCode))
	}
	require.NotZero(t, answered)
	require.NotZero(t, repeated)
	require.NotZero(t, unasked, "before the first request")
}

// The clients are web servers in front of a program, or browsers on the server itself
// before the first request.
func TestUserAgentsFitTheClient(t *testing.T) {
	env, model, _, clock := traffictest.New(t, 60)
	server := traffictest.Server(t, env, "http")
	g, err := New(zap.NewNop(), 1, time.Second, newMockWriter(), embed.NopTelemetry(), generator.WithRequests(model.Requests(server)))
	require.NoError(t, err)
	reference := model.Requests(server)
	asked, unasked := 0, 0
	for range 1000 {
		clock.Advance(time.Second)
		client := server.MachineID
		if request, _, ok := reference.Next(); ok {
			client = request.Client.MachineID
			asked++
		} else {
			unasked++
		}
		platform := traffictest.Platform(env, client)
		require.NotEmpty(t, platform)
		data, err := g.generateNginxLogData()
		require.NoError(t, err)
		require.Contains(t, data.userAgent, platform)
	}
	require.NotZero(t, asked)
	require.NotZero(t, unasked)
}

// Every line is one that the server can write (RFC 9110, 6.4.1 and 15.4.5), and comes
// apart into what it was made of.
func TestLinesFitAndParse(t *testing.T) {
	g, err := New(zap.NewNop(), 1, time.Second, newMockWriter(), embed.NopTelemetry())
	require.NoError(t, err)
	empty := 0
	for range 5000 {
		data, err := g.generateNginxLogData()
		require.NoError(t, err)
		if data.statusCode == 304 {
			require.Regexp(t, "^(GET|HEAD) ", data.request)
		}
		none := data.statusCode == 204 || data.statusCode == 304 || strings.HasPrefix(data.request, "HEAD ")
		require.Equal(t, none, data.bodyBytes == 0, "%+v", data)
		if none {
			empty++
		}
		at := data.timestamp
		record, err := formatAsNginxCombined(data, g.static)
		require.NoError(t, err)
		fields, err := record.ParseFunc(record.Message)
		require.NoError(t, err)
		require.Equal(t, map[string]any{
			"remote_addr": data.remoteAddr, "remote_user": data.remoteUser, "time_local": at.Format("02/Jan/2006:15:04:05 -0700"),
			"request": data.request, "status": strconv.Itoa(data.statusCode), "body_bytes_sent": strconv.Itoa(data.bodyBytes),
			"http_referer": data.referer, "http_user_agent": data.userAgent,
			"request_time": fmt.Sprintf("%.3f", data.requestTime), "x_forwarded_for": data.xForwardedFor,
		}, fields)
	}
	require.NotZero(t, empty)
}
