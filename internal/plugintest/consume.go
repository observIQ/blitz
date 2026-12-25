package plugintest

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/observiq/blitz/internal/recordwire"
	pluginv1 "github.com/observiq/blitz/proto/blitz/plugin/v1"
	"google.golang.org/grpc/status"
)

// Sink says what a test plugin does with the records it gets.
type Sink struct {
	// File is where it writes a line for each record: the message of a log, or
	// the name of the type and the payload.
	File string
	// RejectEvery, if not 0, makes it reject each record with this number, counted
	// from 1 in each process, and not write it.
	RejectEvery int
	// PerSecond, if not 0, is how many records it takes in a second.
	PerSecond int
	// Block makes every call wait until Blitz gives up on it.
	Block bool
	// CrashAfter, if not 0, is the number of records after which the first process
	// dies, in the middle of a call. It needs a Journal.
	CrashAfter int
	// CrashAgain has every later process die at its first record.
	CrashAgain bool
}

// Consume writes the records one by one.
func (s *server) Consume(ctx context.Context, req *pluginv1.ConsumeRequest) (*pluginv1.ConsumeResponse, error) {
	if req.GetTranslation() != nil {
		return s.take(req), nil
	}
	if s.Sink.Block {
		<-ctx.Done()
		return nil, status.FromContextError(ctx.Err()).Err()
	}
	resp := &pluginv1.ConsumeResponse{}
	f, err := os.OpenFile(s.Sink.File, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	must(err)
	defer func() { must(f.Close()) }()
	if s.Sink.PerSecond != 0 {
		// Every record has its turn, so the limit does not depend on the size of a call
		// or on how busy this machine is.
		if earliest := time.Now().Add(-20 * time.Millisecond); s.turn.Before(earliest) {
			s.turn = earliest
		}
		s.turn = s.turn.Add(time.Duration(len(req.GetRecords())) * time.Second / time.Duration(s.Sink.PerSecond))
		<-time.After(time.Until(s.turn))
	}
	for i, record := range req.GetRecords() {
		if !s.first && s.Sink.CrashAgain || s.first && s.Sink.CrashAfter != 0 && s.delivered == s.Sink.CrashAfter {
			os.Exit(7)
		}
		s.delivered++
		if s.Sink.RejectEvery != 0 && s.delivered%s.Sink.RejectEvery == 0 {
			resp.Rejected = append(resp.Rejected, &pluginv1.RejectedRecord{Index: uint32(i), Reason: "not wanted"}) // #nosec G115 -- small
			continue
		}
		_, err := fmt.Fprintln(f, line(record))
		must(err)
	}
	return resp, nil
}

func line(record *pluginv1.Record) string {
	typeURL := record.GetPayload().GetTypeUrl()
	if typeURL == recordwire.LogsURL {
		log, err := recordwire.DecodeLog(record)
		must(err)
		return log.Message
	}
	return typeURL[strings.LastIndex(typeURL, "/")+1:] + " " + string(record.GetPayload().GetValue())
}
