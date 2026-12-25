//go:build !windows

package main

// These tests use startBlitz, which stops the process with a signal that Windows does not
// have.

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// sseClient reads events on a goroutine of its own once it is told to.
type sseClient struct {
	body   io.ReadCloser
	events chan string // the data of each event
	ended  chan error  // nil when the server has ended the stream in order
}

// connectSSE waits until blitz listens, and connects.
func connectSSE(t *testing.T, p *process) *sseClient {
	t.Helper()
	url := "http://" + p.address(t, "The sse output takes clients") + "/logs"
	var resp *http.Response
	require.Eventually(t, func() bool {
		var err error
		resp, err = (&http.Transport{DisableKeepAlives: true}).RoundTrip(must(http.NewRequestWithContext(context.Background(), http.MethodGet, url, nil)))
		return err == nil
	}, patience, tick, "blitz does not listen")
	t.Cleanup(func() { _ = resp.Body.Close() })
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Equal(t, "text/event-stream", resp.Header.Get("Content-Type"))
	return &sseClient{body: resp.Body, events: make(chan string, 10_000), ended: make(chan error, 1)}
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func (c *sseClient) read() {
	r := bufio.NewReader(c.body)
	var data []string
	for {
		line, err := r.ReadString('\n')
		if err == io.EOF && line == "" {
			err = nil
			c.ended <- err
			close(c.events)
			return
		}
		if err != nil {
			c.ended <- err
			close(c.events)
			return
		}
		if line == "\n" {
			c.events <- strings.Join(data, "\n")
			data = nil
			continue
		}
		data = append(data, strings.TrimSuffix(strings.TrimPrefix(line, "data: "), "\n"))
	}
}

// all returns the events until the stream ends. How long that takes in all depends on this
// machine, so it only fails if nothing comes anymore.
func (c *sseClient) all(t *testing.T) []string {
	t.Helper()
	var events []string
	for {
		select {
		case e, open := <-c.events:
			if !open {
				require.NoError(t, <-c.ended)
				return events
			}
			events = append(events, e)
		case <-time.After(patience):
			require.FailNow(t, "the stream does not end", "%d events", len(events))
		}
	}
}

func sseConfig(t *testing.T, generator string) (config, metrics string) {
	t.Helper()
	port := freePort(t)
	config = filepath.Join(t.TempDir(), "blitz.yaml")
	require.NoError(t, os.WriteFile(config, fmt.Appendf(nil,
		"%s\noutput:\n  type: sse\n  sse: {listenAddress: '127.0.0.1:0', path: /logs}\nmetrics: {port: %d}\n",
		generator, port), 0o600))
	return config, fmt.Sprintf("http://127.0.0.1:%d/metrics", port)
}

// TestCommandServesTheCountToItsFirstClient has a finite run wait for a client that comes
// when it wants.
func TestCommandServesTheCountToItsFirstClient(t *testing.T) {
	config, metrics := sseConfig(t, "generator: {type: json, count: 50, json: {workers: 3, rate: 1ms}}")
	p := startBlitz(t, config)
	received := regexp.MustCompile(`(?m)^\S*blitz_output_entries_received_total\{.*output_type="sse".*\} (\d+)$`)
	var waiting string
	require.Eventually(t, func() bool {
		resp, err := http.Get(metrics) // #nosec G107 -- an address of the test
		if err != nil {
			return false
		}
		defer func() { _ = resp.Body.Close() }()
		text, _ := io.ReadAll(resp.Body)
		if m := received.FindSubmatch(text); m != nil {
			waiting = string(m[1])
		}
		return waiting >= "3"
	}, patience, tick, "the workers have made no logs")
	require.Equal(t, "3", waiting, "each worker waits with its first log")
	require.NotContains(t, p.output(t), replayWaits)
	c := connectSSE(t, p)
	go c.read()
	events := c.all(t)
	require.Len(t, events, 50)
	for _, e := range events {
		require.True(t, strings.HasPrefix(e, "{") && strings.HasSuffix(e, "}"), e)
	}
	select {
	case err := <-p.exited:
		require.NoError(t, err, p.output(t))
	case <-time.After(patience):
		require.FailNow(t, "blitz goes on after its count")
	}
}

// TestCommandWaitsForASlowSSEClient counts logs for two clients. One reads nothing at
// first, and that stops the generator for both.
func TestCommandWaitsForASlowSSEClient(t *testing.T) {
	const logs, size = 200, 50_000 // more than the buffers of a connection hold
	var file bytes.Buffer
	for i := range 100 {
		fmt.Fprintf(&file, "%d %s\n", i, strings.Repeat("x", size))
	}
	source := filepath.Join(t.TempDir(), "lines.log")
	require.NoError(t, os.WriteFile(source, file.Bytes(), 0o600))
	config, _ := sseConfig(t, fmt.Sprintf(
		"generator: {type: filegen, count: %d, filegen: {source: '%s', workers: 1, rate: 1us}}", logs, source))
	p := startBlitz(t, config)
	slow, fast := connectSSE(t, p), connectSSE(t, p)

	go fast.read()
	var early []string
	for stalled := false; !stalled; {
		select {
		case e, open := <-fast.events:
			require.True(t, open, "the run ended although one client reads nothing")
			early = append(early, e)
			require.Less(t, len(early), logs, "the generator does not wait for the slow client")
		case <-time.After(500 * time.Millisecond):
			stalled = true
		}
	}
	require.Empty(t, p.exited)

	go slow.read()
	// The slow one got every log that counts, and the fast one the same in the same order,
	// but for what came before it.
	all, later := slow.all(t), append(early, fast.all(t)...)
	require.Len(t, all, logs)
	for _, e := range all {
		number, filler, _ := strings.Cut(e, " ")
		require.True(t, len(number) <= 2 && len(filler) == size, "%.100s", e)
	}
	require.Greater(t, len(later), logs/2)
	require.True(t, slices.Equal(all[len(all)-len(later):], later), "the clients got different logs")
	select {
	case err := <-p.exited:
		require.NoError(t, err, p.output(t))
	case <-time.After(patience):
		require.FailNow(t, "blitz goes on after its count")
	}
}

// TestCommandEndsItsStreamsOnSIGTERM stops a run without an end.
func TestCommandEndsItsStreamsOnSIGTERM(t *testing.T) {
	config, _ := sseConfig(t, "generator: {type: json, json: {workers: 1, rate: 1ms}}")
	p := startBlitz(t, config)
	c := connectSSE(t, p)
	go c.read()
	require.Eventually(t, func() bool { return len(c.events) > 5 }, patience, tick)
	p.stop(t)
	require.NotEmpty(t, c.all(t))
}

// replayWaits is what a replay logs while its output has no client.
const replayWaits = "The replay waits until a client connects"

func replayOf(t *testing.T, settings, lines string) string {
	t.Helper()
	source := filepath.Join(t.TempDir(), "lines.log")
	require.NoError(t, os.WriteFile(source, []byte(lines), 0o600))
	return fmt.Sprintf("generator: {type: filegen, %sfilegen: {source: '%s', mode: replay, workers: 1, rate: 1ms}}", settings, source)
}

func (p *process) logs(t *testing.T, n int, message string) {
	t.Helper()
	require.Eventually(t, func() bool { return strings.Count(p.output(t), message) == n }, patience, tick, "%d times: %s", n, message)
}

// TestCommandReplaysToItsFirstClient pins that a file is not over before anybody is there.
func TestCommandReplaysToItsFirstClient(t *testing.T) {
	for name, tc := range map[string]struct {
		settings string
		want     []string
	}{
		"whole file": {"", []string{"a", "b", "c"}},
		"count":      {"count: 2, ", []string{"a", "b"}},
	} {
		t.Run(name, func(t *testing.T) {
			config, _ := sseConfig(t, replayOf(t, tc.settings, "a\nb\nc\n"))
			p := startBlitz(t, config)
			p.logs(t, 1, replayWaits)
			c := connectSSE(t, p)
			go c.read()
			require.Equal(t, tc.want, c.all(t))
			select {
			case err := <-p.exited:
				require.NoError(t, err, p.output(t))
			case <-time.After(patience):
				require.FailNow(t, "blitz goes on after the file")
			}
			require.NotContains(t, p.output(t), "was not delivered")
		})
	}
}

func TestCommandStopsWhileAReplayWaits(t *testing.T) {
	config, _ := sseConfig(t, replayOf(t, "", "a\n"))
	p := startBlitz(t, config)
	p.logs(t, 1, replayWaits)
	p.stop(t)
	require.NotContains(t, p.output(t), `"level":"error"`)
}

// TestControlWhileAReplayWaits has the only output in a list, and a run that idles.
func TestControlWhileAReplayWaits(t *testing.T) {
	c := startControlled(t, "onFinish: idle\n"+replayOf(t, "", "a\nb\n")+"\noutputs: [{type: sse, sse: {listenAddress: '127.0.0.1:0', path: /logs}}]")
	c.logs(t, 1, replayWaits)
	require.Equal(t, "2ms", c.must(t, "set", "generator.rate=2ms").Generators[0].Rate)
	require.Equal(t, "1ms", c.must(t, "reload").Generators[0].Rate)
	require.Zero(t, c.must(t, "restart").Counts[0].Delivered)

	first := connectSSE(t, c.process)
	go first.read()
	c.logs(t, 1, "Generation count reached, idling")
	require.Equal(t, "a", <-first.events)
	require.Equal(t, "b", <-first.events)
	require.NoError(t, first.body.Close())
	c.logs(t, 1, "an sse client is gone")

	c.must(t, "restart")
	c.logs(t, 2, replayWaits)
	second := connectSSE(t, c.process)
	go second.read()
	c.logs(t, 2, "Generation count reached, idling")
	c.stop(t)
	require.Equal(t, []string{"a", "b"}, second.all(t))
}

// TestCommandDoesNotWaitNextToOtherOutputs pins that the wait is only for sse alone.
func TestCommandDoesNotWaitNextToOtherOutputs(t *testing.T) {
	sse := "{type: sse, sse: {listenAddress: '127.0.0.1:0', path: /logs}}"
	for name, other := range map[string]func(t *testing.T) (output string, first func(p *process)){
		"a file": func(t *testing.T) (string, func(*process)) {
			out := filepath.Join(t.TempDir(), "out.log")
			return "{type: file, file: {path: '" + out + "'}}", func(p *process) {
				require.Eventually(t, func() bool {
					b, _ := os.ReadFile(out) // #nosec G304 -- a file of the test
					return string(b) == "a\n"
				}, patience, tick)
			}
		},
		"another sse": func(t *testing.T) (string, func(*process)) {
			return sse, func(p *process) {
				c := connectSSE(t, p)
				go c.read()
				select {
				case e := <-c.events:
					require.Equal(t, "a", e)
				case <-time.After(patience):
					require.FailNow(t, "the client gets nothing")
				}
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			output, first := other(t)
			p := startBlitz(t, writeConfig(t, fmt.Sprintf("%s\noutputs: [%s, %s]\nmetrics: {port: %d}\n", replayOf(t, "", "a\nb\n"), sse, output, freePort(t))))
			first(p)
			require.NotContains(t, p.output(t), replayWaits)
		})
	}
}

// TestCommandDoesNotWaitWithRandomLines pins that only a replay waits.
func TestCommandDoesNotWaitWithRandomLines(t *testing.T) {
	config, metrics := sseConfig(t, strings.Replace(replayOf(t, "", "a\nb\n"), "mode: replay", "mode: random", 1))
	p := startBlitz(t, config)
	require.Eventually(t, func() bool {
		resp, err := http.Get(metrics) // #nosec G107 -- an address of the test
		if err != nil {
			return false
		}
		defer func() { _ = resp.Body.Close() }()
		text, _ := io.ReadAll(resp.Body)
		return regexp.MustCompile(`(?m)^\S*blitz_generator_entries_total\{.*\} [1-9]`).Match(text)
	}, patience, tick, "the generator waits")
	require.NotContains(t, p.output(t), replayWaits)
	p.stop(t)
}
