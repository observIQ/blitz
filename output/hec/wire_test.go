package hec

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/observiq/blitz/output"
	"github.com/stretchr/testify/require"
)

// captureWire serves one HEC request and returns its address and the exact
// bytes the client put on the connection.
func captureWire(t *testing.T) (addr string, wire <-chan string) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = l.Close() })
	got := make(chan string, 1)
	go func() {
		conn, err := l.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		var seen bytes.Buffer
		req, err := http.ReadRequest(bufio.NewReader(io.TeeReader(conn, &seen)))
		if err != nil {
			return
		}
		_, _ = io.Copy(io.Discard, req.Body)
		got <- seen.String()
		_, _ = io.WriteString(conn, "HTTP/1.1 200 OK\r\nContent-Length: 27\r\nConnection: close\r\n\r\n"+`{"text":"Success","code":0}`)
	}()
	return l.Addr().String(), got
}

// TestHEC_DefaultRequestBytes pins every byte of a request, headers included,
// without compression and without a size limit. The expected bytes were
// recorded before those options existed.
func TestHEC_DefaultRequestBytes(t *testing.T) {
	hostname, err := os.Hostname()
	require.NoError(t, err)
	records := []output.LogRecord{
		{Message: `plain <tag> & "quotes" é`},
		{Message: "parsed", ParseFunc: func(string) (map[string]any, error) {
			return map[string]any{"b": 1.5, "a": "x<y", "n": nil}, nil
		}},
		{Message: "fallback", ParseFunc: func(string) (map[string]any, error) { return nil, io.ErrUnexpectedEOF }},
	}
	envelope := `{"time":1767225600.25,"host":"` + hostname + `","source":"src","sourcetype":"st","index":"idx","event":`
	body := envelope + `"plain \u003ctag\u003e \u0026 \"quotes\" é"}` + "\n" +
		envelope + `{"a":"x\u003cy","b":1.5,"n":null}}` + "\n" +
		envelope + `"fallback"}` + "\n"

	for _, ack := range []bool{false, true} {
		t.Run(fmt.Sprintf("ack %t", ack), func(t *testing.T) {
			addr, wire := captureWire(t)
			h := newDeliveryHEC(t, "http://"+addr, ack, WithBatchSize(len(records)), WithEventFormat("parsed"),
				WithSource("src"), WithSourceType("st"), WithIndex("idx"))
			for _, r := range records {
				r.Metadata.Timestamp = time.Date(2026, 1, 1, 0, 0, 0, 250e6, time.UTC)
				require.NoError(t, h.WriteLog(context.Background(), r))
			}
			channel := ""
			if ack {
				channel = "X-Splunk-Request-Channel: " + h.workers[0].channelID + "\r\n"
			}
			want := strings.Join([]string{
				"POST /services/collector/event HTTP/1.1",
				"Host: " + addr,
				"User-Agent: Go-http-client/1.1",
				fmt.Sprintf("Content-Length: %d", len(body)),
				"Authorization: Splunk tok",
				"Content-Type: application/json",
				channel + "Accept-Encoding: gzip",
				"", body,
			}, "\r\n")
			select {
			case got := <-wire:
				require.Equal(t, want, got)
			case <-time.After(10 * time.Second):
				t.Fatal("no request arrived")
			}
			require.NoError(t, h.Stop(context.Background()))
		})
	}
}

// TestHEC_SourceType pins which sourcetype an event gets, and that an event without
// one leaves the field out, so that Splunk uses the token's or its own.
func TestHEC_SourceType(t *testing.T) {
	const object = `{"a":1}`
	parses := func(string) (map[string]any, error) { return map[string]any{"a": 1}, nil }
	fails := func(string) (map[string]any, error) { return nil, io.ErrUnexpectedEOF }
	tests := map[string]struct {
		configured, format, line, named string
		parse                           func(string) (map[string]any, error)
		want                            string
	}{
		"text":                         {line: "text"},
		"nothing":                      {},
		"text of a known log":          {line: "text", named: "acme", want: "acme"},
		"object":                       {line: object, want: "_json"},
		"object with space around it":  {line: " \t" + object + "\r\n", want: "_json"},
		"object of a known log":        {line: object, named: "acme", want: "acme"},
		"two objects":                  {line: object + object},
		"cut off object":               {line: `{"a":`},
		"array":                        {line: "[1]"},
		"number":                       {line: "42"},
		"parsed text":                  {format: "parsed", line: "text", parse: parses, want: "_json"},
		"parsed text of a known log":   {format: "parsed", line: "text", named: "acme", parse: parses, want: "_json"},
		"parsed object of a known log": {format: "parsed", line: object, named: "acme", parse: parses, want: "acme"},
		"text that does not parse":     {format: "parsed", line: "text", named: "acme", parse: fails, want: "acme"},
		"text without a parsed form":   {format: "parsed", line: "text", named: "acme", want: "acme"},
		"configured":                   {configured: "mine", line: "text", named: "acme", want: "mine"},
		"configured for an object":     {configured: "mine", line: object, want: "mine"},
		"configured for a parsed one":  {configured: "mine", format: "parsed", line: "text", parse: parses, want: "mine"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			w := &worker{cfg: Config{sourceType: tt.configured, eventFormat: tt.format}}
			raw, _, err := w.encodeBatch([]hecItem{{rec: output.LogRecord{
				Message: tt.line, ParseFunc: tt.parse, Metadata: output.LogRecordMetadata{SplunkSourceType: tt.named},
			}}})
			require.NoError(t, err)
			var event map[string]any
			require.NoError(t, json.Unmarshal(raw, &event))
			got, sent := event["sourcetype"]
			require.Equal(t, tt.want != "", sent)
			if sent {
				require.Equal(t, tt.want, got)
			}
		})
	}
}
