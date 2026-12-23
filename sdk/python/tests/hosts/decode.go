//go:build ignore

// Command decode reads a blitz.plugin.v1.GenerateResponse from standard input, and
// decodes each record in it with the code that Blitz itself uses. For each it writes
// what Blitz sees to standard output, as a line of JSON.
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"

	"github.com/observiq/blitz/internal/recordwire"
	pluginv1 "github.com/observiq/blitz/proto/blitz/plugin/v1"
	"google.golang.org/protobuf/proto"
)

func main() {
	data, err := io.ReadAll(os.Stdin)
	if err != nil {
		log.Fatal(err)
	}
	var message pluginv1.GenerateResponse
	if err := proto.Unmarshal(data, &message); err != nil {
		log.Fatal(err)
	}
	out := json.NewEncoder(os.Stdout)
	for i, record := range message.GetRecords() {
		seen, err := decode(record)
		if err != nil {
			log.Fatalf("record %d: %v", i, err)
		}
		if err := out.Encode(seen); err != nil {
			log.Fatal(err)
		}
	}
}

func decode(record *pluginv1.Record) (any, error) {
	switch url := record.GetPayload().GetTypeUrl(); url {
	case recordwire.LogsURL:
		log, err := recordwire.DecodeLog(record)
		return map[string]string{"Message": log.Message}, err // The rest has a function in it.
	case recordwire.MetricsURL:
		return recordwire.DecodeMetric(record)
	case recordwire.TracesURL:
		return recordwire.DecodeSpan(record)
	case recordwire.FlowsURL:
		return recordwire.DecodeFlow(record)
	default:
		return nil, fmt.Errorf("no signal of Blitz has the type %q", url)
	}
}
