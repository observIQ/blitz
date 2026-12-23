package otlpgrpc

import (
	"context"
	"time"

	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/embed/otelpdata"
)

// ConsumeFlows sends flow records to the OTLP gRPC output as OTLP logs, using
// the same network-flow semantic conventions the collector's netflowreceiver
// emits (via otelpdata.FlowToLogRecord). This makes the OTLP path a first-class
// destination for the flow signal, alongside logs/metrics/traces.
func (o *OTLPGrpc) ConsumeFlows(ctx context.Context, records []embed.FlowRecord) error {
	for i := range records {
		record := otelpdata.FlowToLogRecord(records[i], time.Now())
		if err := enqueue(ctx, o, o.dataChan, record, o.resources.of(records[i].Metadata.Resource), "flows", "flow"); err != nil {
			return err
		}
	}
	return nil
}
