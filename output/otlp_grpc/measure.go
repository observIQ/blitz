package otlpgrpc

import (
	"cmp"

	"github.com/observiq/blitz/internal/capacity"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

var _ capacity.Raiser = (*OTLPGrpc)(nil)

// Measure implements capacity.Output.
func (o *OTLPGrpc) Measure(m *capacity.Meter) { o.probe.Measure(m) }

// RaiseLoad implements capacity.Raiser. Each worker has a connection of its own.
func (o *OTLPGrpc) RaiseLoad(workers int) error {
	if err := o.workerManager.Raise(workers); err != nil {
		return err
	}
	o.metrics.BlitzOutputActiveWorkersGauge.Record(o.ctx, int64(workers), outputType)
	return nil
}

// CapacityTraits implements capacity.Output.
func (o *OTLPGrpc) CapacityTraits() capacity.Traits {
	return capacity.Traits{
		Title: "OTLP gRPC", Load: capacity.ByWorkers, Proof: capacity.ProofConfirmed, Records: "records",
		Meaning:      "log records, metrics or spans in requests that the endpoint answered with success. A collector with a queue can answer before it has handled them",
		BatchSetting: "output.otlp-grpc.maxExportBatchSize",
		Advice: func(rec capacity.Recommendation) []string {
			return append([]string{"In the OTLP gRPC exporter of the OpenTelemetry Collector, for all collectors together:"}, capacity.CollectorQueue(rec)...)
		},
	}
}

// begin asks the meter for a request, if there is one. It is not ok once the measurement
// has ended. The function that it returns takes the result of the request.
func (o *OTLPGrpc) begin(records int, request proto.Message) (answered func(err, rejected error), ok bool) {
	m := o.probe.Meter()
	if m == nil {
		return func(error, error) {}, true
	}
	size := int64(proto.Size(request))
	v := capacity.Volume{Events: int64(records), Bytes: size, WireBytes: size}
	if !m.Begin(v) {
		return nil, false
	}
	return func(err, rejected error) {
		if failed := cmp.Or(err, rejected); failed != nil {
			m.Fail(rejected != nil || o.busy(m, err), failed.Error())
			return
		}
		m.Accept(v)(nil)
	}, true
}

// busy reports whether an error says that the endpoint has too much to do.
func (o *OTLPGrpc) busy(m *capacity.Meter, err error) bool {
	switch status.Code(err) {
	case codes.ResourceExhausted, codes.DeadlineExceeded:
		return true
	case codes.Unavailable:
		// Also what gRPC says if nothing listens there.
		return m.Totals().Accepted.Events > 0
	default:
		return false
	}
}
