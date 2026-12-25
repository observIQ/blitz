package hec

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/observiq/blitz/internal/stoptest"
	"github.com/observiq/blitz/output"
)

// stopping returns an output with one worker, and what lets its server answer.
func stopping(t *testing.T) (o stoptest.Output, release func()) {
	t.Helper()
	answer := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		<-answer
		_, _ = w.Write([]byte(`{"text":"Success","code":0}`))
	}))
	t.Cleanup(server.Close)
	h := newDeliveryHEC(t, server.URL, false, WithWorkers(1), WithBatchSize(1))
	return stoptest.Output{Stop: h.Stop, Write: func(ctx context.Context) error { return h.WriteLog(ctx, output.LogRecord{Message: "x"}) }},
		func() { close(answer) }
}

func TestStopWhileOthersWrite(t *testing.T) {
	o, release := stopping(t)
	release()
	stoptest.Busy(t, o)
}

func TestStopWithAFullQueue(t *testing.T) {
	o, release := stopping(t)
	stoptest.Full(t, o, DefaultChannelSize+1, release) // the worker has one
}
