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

// Turn says how a test plugin translates.
type Turn struct {
	// Into is how many records it makes of each one. Each has the text that a Sink
	// would write for the original, and its own number if there are several.
	Into int
	// CrashAfter, if not 0, is the number of records after which the first process
	// dies, with part of the results sent. It needs a Journal.
	CrashAfter int
	// CrashAgain has every later process die at its first record.
	CrashAgain bool
}

// take keeps a batch until Generate asks for the results.
func (s *server) take(req *pluginv1.ConsumeRequest) *pluginv1.ConsumeResponse {
	s.translating.Lock()
	defer s.translating.Unlock()
	if s.batches == nil {
		s.batches = map[string][]*pluginv1.Record{}
	}
	s.batches[req.GetTranslation().GetFromTypeUrl()] = req.GetRecords()
	return &pluginv1.ConsumeResponse{}
}

func (s *server) translate(pair *pluginv1.Translation, stream grpc.ServerStreamingServer[pluginv1.GenerateResponse]) error {
	s.translating.Lock()
	defer s.translating.Unlock()
	for _, record := range s.batches[pair.GetFromTypeUrl()] {
		if !s.first && s.Turn.CrashAgain || s.first && s.Turn.CrashAfter != 0 && s.turned == s.Turn.CrashAfter {
			os.Exit(7)
		}
		s.turned++
		for i := range s.Turn.Into {
			text := line(record)
			if s.Turn.Into > 1 {
				text = fmt.Sprintf("%s part %d", text, i)
			}
			result := &pluginv1.Record{Payload: &anypb.Any{TypeUrl: pair.GetToTypeUrl(), Value: []byte(text)}}
			if pair.GetToTypeUrl() == recordwire.LogsURL {
				var err error
				result, err = recordwire.EncodeLog(embed.LogRecord{Message: text})
				must(err)
			}
			if err := stream.Send(&pluginv1.GenerateResponse{Records: []*pluginv1.Record{result}}); err != nil {
				return err
			}
		}
	}
	delete(s.batches, pair.GetFromTypeUrl())
	return nil
}
