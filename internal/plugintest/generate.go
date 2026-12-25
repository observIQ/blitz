package plugintest

import (
	"fmt"
	"os"

	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/internal/recordwire"
	pluginv1 "github.com/observiq/blitz/proto/blitz/plugin/v1"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/anypb"
)

// Records says what a test plugin makes.
type Records struct {
	// PerTick is the number of records in each tick. They are logs, "tick 0 line 0"
	// and so on.
	PerTick int
	// TypeURL makes them records of this type instead, with that text as the payload.
	TypeURL string
	// SourceType is the sourcetype for Splunk that the logs name.
	SourceType string
	// CrashAt, if not 0, is the tick in which the first process dies, after half of
	// the records. It needs a Journal.
	CrashAt uint64
	// CrashAgain has every later process die in its first tick.
	CrashAgain bool
}

// Generate makes the records of a tick, one to a message.
func (s *server) Generate(req *pluginv1.GenerateRequest, stream grpc.ServerStreamingServer[pluginv1.GenerateResponse]) error {
	if req.GetTranslation() != nil {
		return s.translate(req.GetTranslation(), stream)
	}
	index := req.GetTick().GetIndex()
	dies := s.first && s.Records.CrashAt != 0 && index == s.Records.CrashAt || !s.first && s.Records.CrashAgain
	for line := range s.Records.PerTick {
		if dies && line == s.Records.PerTick/2 {
			os.Exit(7)
		}
		text := fmt.Sprintf("tick %d line %d", index, line)
		record := &pluginv1.Record{Payload: &anypb.Any{TypeUrl: s.Records.TypeURL, Value: []byte(text)}}
		if s.Records.TypeURL == "" {
			var err error
			record, err = recordwire.EncodeLog(embed.LogRecord{
				Message: text, Metadata: embed.LogRecordMetadata{SplunkSourceType: s.Records.SourceType},
			})
			must(err)
		}
		if err := stream.Send(&pluginv1.GenerateResponse{Records: []*pluginv1.Record{record}}); err != nil {
			return err
		}
	}
	return nil
}
