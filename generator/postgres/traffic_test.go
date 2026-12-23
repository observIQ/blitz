package postgres

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/generator"
	"github.com/observiq/blitz/internal/condition"
	"github.com/observiq/blitz/internal/datagen"
	"github.com/observiq/blitz/internal/traffic/traffictest"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

// notOfASession is what a session that goes on never writes: news of other logins and
// sessions, and what the server's own processes do.
const notOfASession = `(?i)connection|authentication|pg_hba|log in|database access|multiple databases|without SSL|` +
	`[Pp]rocess \d+|pgsql_tmp\d+|replication|\bWAL\b|checkpoint|vacuum(:| launcher| of)|database system|redo record|^parameter`

func TestSessionsAreThoseOfTheEnvironment(t *testing.T) {
	env, _, _, _ := traffictest.New(t, 60)
	server := traffictest.Server(t, env, "postgresql")
	graph, err := env.RelationshipGraph()
	require.NoError(t, err)
	// After an hour its clients go down.
	var gone []condition.Effect
	for r := range graph.To(server.MachineID, datagen.TalksTo) {
		if r.To == server {
			gone = append(gone, condition.Effect{Target: r.From, From: traffictest.Start.Add(time.Hour), Absent: true})
		}
	}
	require.NotEmpty(t, gone)
	model, _, clock := traffictest.Of(t, env, gone...)
	g, err := New(zap.NewNop(), 1, time.Second, newMockWriter(), embed.NopTelemetry(), generator.WithSessions(model.Sessions(server)))
	require.NoError(t, err)

	type session struct {
		pid                     int
		user, database, app, id string
	}
	sessions := map[string]session{} // by client and session ID
	received, ended, local := 0, 0, 0
	for range 5000 {
		clock.Advance(time.Second)
		d, err := g.generatePostgresLogData()
		require.NoError(t, err)
		switch {
		case d.clientAddr == "[local]":
			require.True(t, clock.Now().After(traffictest.Start.Add(time.Hour)))
			require.NotRegexp(t, `host[= ]|\d+\.\d+\.\d+\.\d+`, d.message, "nobody else has connected")
			require.NotRegexp(t, notOfASession, d.message)
			local++
			continue
		case strings.HasPrefix(d.message, "connection received: host="+d.clientAddr+" port="):
			require.Equal(t, "[unknown]", d.user)
			received++
			continue
		case strings.HasPrefix(d.message, "disconnection:"):
			var h, m, s, ms, port int
			_, err := fmt.Sscanf(d.message, "disconnection: session time: %d:%02d:%02d.%03d user="+d.user+" database="+d.database+" host="+d.clientAddr+" port=%d", &h, &m, &s, &ms, &port)
			require.NoError(t, err, d.message)
			if h*60+m == 30 {
				require.Zero(t, s*1000+ms, "as long as the pool lets them live")
			}
			ended++
		default:
			require.NotRegexp(t, `host[= ]`, d.message)
			require.NotRegexp(t, notOfASession, d.message)
			require.NotEqual(t, severityFatal, d.severity, "it ends the session")
		}
		k := d.clientAddr + d.sessionID
		now := session{d.processID, d.user, d.database, d.app, d.sessionID}
		if was, ok := sessions[k]; ok {
			require.Equal(t, was, now)
		}
		sessions[k] = now
	}
	require.Greater(t, received, 10)
	require.Greater(t, ended, 10)
	require.NotZero(t, local)
	require.Greater(t, len(sessions), 10)
}

// A standby copies the data as the walreceiver of PostgreSQL 16 does, and not as an
// application: the texts are those of PerformAuthentication and log_disconnections.
func TestAStandbyIsNoApplication(t *testing.T) {
	env, _, _, _ := traffictest.New(t, 60)
	graph, err := env.RelationshipGraph()
	require.NoError(t, err)
	var primary, standby datagen.Endpoint
	for r := range graph.All() {
		if r.Type == datagen.TalksTo && r.Protocol == "postgresql" && r.From.Software == r.To.Software && r.From.MachineID != r.To.MachineID {
			standby, primary = r.From, r.To
		}
	}
	require.NotEmpty(t, primary.MachineID)
	down := traffictest.Start.Add(20 * time.Minute)
	model, _, clock := traffictest.Of(t, env, condition.Effect{Target: standby, From: down, Until: down.Add(time.Minute), Absent: true})
	sessions := model.Sessions(primary)
	g, err := New(zap.NewNop(), 1, time.Second, newMockWriter(), embed.NopTelemetry(), generator.WithSessions(sessions))
	require.NoError(t, err)

	var address string
	for _, m := range env.Machines() {
		if m.ID == standby.MachineID {
			address = m.Address().IPv4
		}
	}
	var lines []string
	pids := map[int]bool{}
	for range 7200 {
		clock.Advance(500 * time.Millisecond)
		d, err := g.generatePostgresLogData()
		require.NoError(t, err)
		if d.clientAddr != address {
			require.NotContains(t, d.message, "replication connection")
			continue
		}
		require.Equal(t, severityLog, d.severity)
		pids[d.processID] = true
		lines = append(lines, fmt.Sprintf("user=%s,db=%s,app=%s %s", d.user, d.database, d.app, regexp.MustCompile(`port=\d+|time: \d+:\d\d:\d\d\.\d{3}`).ReplaceAllString(d.message, "*")))
	}
	begins := []string{
		"user=[unknown],db=[unknown],app=[unknown] connection received: host=" + address + " *",
		"user=postgres,db=[unknown],app=[unknown] replication connection authorized: user=postgres application_name=walreceiver",
	}
	ends := "user=postgres,db=[unknown],app=walreceiver disconnection: session * user=postgres database= host=" + address + " *"
	require.Equal(t, slices.Concat(begins, []string{ends}, begins), lines, "and nothing in between: PostgreSQL logs no replication command by default")
	require.Len(t, pids, 2)
}

// A failure of the server needs errors, and those of a session do not end it.
func TestSessionsFailWithErrors(t *testing.T) {
	env, _, _, _ := traffictest.New(t, 60)
	server := traffictest.Server(t, env, "postgresql")
	model, set, clock := traffictest.Of(t, env, condition.Effect{Target: server, From: traffictest.Start, ErrorShare: 1})
	g, err := New(zap.NewNop(), 1, time.Second, newMockWriter(), embed.NopTelemetry(), generator.WithSessions(model.Sessions(server)), generator.WithHook(set.Hook(server)))
	require.NoError(t, err)
	failed := map[string]bool{}
	for range 2000 {
		clock.Advance(time.Second)
		d, err := g.generatePostgresLogData()
		require.NoError(t, err)
		if strings.HasPrefix(d.message, "connection received:") || strings.HasPrefix(d.message, "disconnection:") {
			continue
		}
		require.Equal(t, severityError, d.severity, d.message)
		require.NotRegexp(t, notOfASession, d.message)
		failed[d.message] = true
	}
	require.Greater(t, len(failed), 5)
}
