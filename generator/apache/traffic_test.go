package apache

import (
	"fmt"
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
	g, err := New(zap.NewNop(), 1, time.Second, newMockConsumer(), embed.NopTelemetry(), generator.WithRequests(model.Requests(server)))
	require.NoError(t, err)
	reference := model.Requests(server)
	answered, repeated, unasked := 0, 0, 0
	for range 1000 {
		clock.Advance(time.Second)
		want, again, ok := reference.Next()
		data, err := g.generateApacheLogData()
		require.NoError(t, err)
		if !ok {
			unasked++
			require.Equal(t, "127.0.0.1", data.remoteHost, "no client that nobody else knows")
			continue
		}
		require.Equal(t, want.Client.IP.String(), data.remoteHost)
		require.EqualValues(t, want.Response, data.size)
		if !again {
			answered++
			require.NotContains(t, []int{204, 304}, data.statusCode)
			require.NotRegexp(t, "^HEAD ", data.request)
			continue
		}
		repeated++
		if data.statusCode < 400 {
			require.Equal(t, "INFO", data.severity)
			require.Contains(t, []int{204, 304}, data.statusCode)
			if data.statusCode == 304 {
				require.Regexp(t, "^(GET|HEAD) ", data.request)
			}
		}
		record, err := formatAsApacheCLF(data, g.static)
		require.NoError(t, err)
		require.Contains(t, record.Message, fmt.Sprintf(`" %d -`, data.statusCode))
	}
	require.NotZero(t, answered)
	require.NotZero(t, repeated)
	require.NotZero(t, unasked, "before the first request")
}

// Every line is one that the server can write (RFC 9110, 6.4.1 and 15.4.5), and comes
// apart into what it was made of.
func TestLinesFitAndParse(t *testing.T) {
	g, err := New(zap.NewNop(), 1, time.Second, newMockConsumer(), embed.NopTelemetry())
	require.NoError(t, err)
	empty := 0
	for range 5000 {
		data, err := g.generateApacheLogData()
		require.NoError(t, err)
		if data.statusCode == 304 {
			require.Regexp(t, "^(GET|HEAD) ", data.request)
		}
		none := data.statusCode == 204 || data.statusCode == 304 || strings.HasPrefix(data.request, "HEAD ")
		require.Equal(t, none, data.size == 0, "%+v", data)
		if none {
			empty++
		}
		at := data.timestamp
		record, err := formatAsApacheCLF(data, g.static)
		require.NoError(t, err)
		fields, err := record.ParseFunc(record.Message)
		require.NoError(t, err)
		parts := strings.Fields(data.request)
		require.Equal(t, map[string]any{
			"remote_host": data.remoteHost, "identity": "-", "user_id": "-", "timestamp": at.Format("02/Jan/2006:15:04:05 -0700"),
			"request": data.request, "method": parts[0], "path": parts[1], "protocol": parts[2],
			"status": data.statusCode, "size": data.size,
		}, fields)
	}
	require.NotZero(t, empty)
}

// Apache writes a quote as \" and a backslash as \\ (mod_log_config, Format Notes).
func TestParseEscapedQuotes(t *testing.T) {
	fields, err := parseApacheCLF(`10.0.0.5 - john smith [01/May/2026:12:00:00 -0400] "GET /a b\"c\\ HTTP/1.1" 404 -`)
	require.NoError(t, err)
	require.Equal(t, map[string]any{
		"remote_host": "10.0.0.5", "identity": "-", "user_id": "john smith", "timestamp": "01/May/2026:12:00:00 -0400",
		"request": `GET /a b\"c\\ HTTP/1.1`, "method": "GET", "path": `/a b\"c\\`, "protocol": "HTTP/1.1",
		"status": 404, "size": 0,
	}, fields)

	// A request that is none has no parts.
	fields, err = parseApacheCLF(`10.0.0.5 - - [01/May/2026:12:00:00 -0400] "-" 408 -`)
	require.NoError(t, err)
	require.Equal(t, "-", fields["request"])
	require.NotContains(t, fields, "method")

	for _, line := range []string{"", `10.0.0.5 - - [01/May/2026:12:00:00 -0400] "GET / HTTP/1.1 200 5`} {
		_, err = parseApacheCLF(line)
		require.Error(t, err, line)
	}
}
