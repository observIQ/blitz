package routing

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	goplugin "github.com/hashicorp/go-plugin"
	"github.com/observiq/blitz/embed"
	"github.com/observiq/blitz/internal/pluginhost/handshake"
	"github.com/observiq/blitz/internal/recordwire"
	pluginv1 "github.com/observiq/blitz/proto/blitz/plugin/v1"
	"google.golang.org/grpc"
)

// The test binary runs itself again as a plugin. envPlugin has the name of the
// plugin to be, and envDir a directory for its use.
const (
	envPlugin = "TEST_ROUTING_PLUGIN"
	envDir    = "TEST_ROUTING_DIR"
)

func TestMain(m *testing.M) {
	name := os.Getenv(envPlugin)
	if name == "" {
		os.Exit(m.Run())
	}
	if os.Getenv(handshake.StdinVariable) == handshake.StdinHeld {
		go func() {
			_, _ = io.Copy(io.Discard, os.Stdin)
			os.Exit(0)
		}()
	}
	goplugin.Serve(&goplugin.ServeConfig{
		HandshakeConfig: handshake.Config(),
		Plugins:         goplugin.PluginSet{"blitz": &goPlugin{impl: &testPlugin{name: name}}},
		GRPCServer:      goplugin.DefaultGRPCServer,
	})
}

type goPlugin struct {
	goplugin.NetRPCUnsupportedPlugin
	impl *testPlugin
}

func (g *goPlugin) GRPCServer(_ *goplugin.GRPCBroker, s *grpc.Server) error {
	pluginv1.RegisterPluginServiceServer(s, g.impl)
	return nil
}

func (g *goPlugin) GRPCClient(context.Context, *goplugin.GRPCBroker, *grpc.ClientConn) (any, error) {
	return nil, errors.New("not used")
}

// testPlugin is one of several plugins, by name:
//
//	logs     five logs for each tick
//	mixed    a record of each native signal, a pump, and an alarm, which it does
//	         not declare
//	crashes  a log for each tick, and a crash in the middle of tick 2
//	dies     crashes in every tick
//	endless  a tick that never ends
//	idle     no Producer at all
//
// Those that end in -to-logs translate, and quote the payload in the log.
type testPlugin struct {
	pluginv1.UnimplementedPluginServiceServer
	name  string
	batch []*pluginv1.Record // the last one to translate
}

func (p *testPlugin) Consume(_ context.Context, req *pluginv1.ConsumeRequest) (*pluginv1.ConsumeResponse, error) {
	p.batch = req.GetRecords()
	return &pluginv1.ConsumeResponse{}, nil
}

func (p *testPlugin) Describe(context.Context, *pluginv1.DescribeRequest) (*pluginv1.DescribeResponse, error) {
	desc := &pluginv1.DescribeResponse{InterfaceVersions: []uint32{1}, Name: p.name}
	switch p.name {
	case "pumps-to-logs":
		desc.Translator = &pluginv1.TranslatorCapability{Translations: []*pluginv1.Translation{{FromTypeUrl: pumpURL, ToTypeUrl: recordwire.LogsURL}}}
	case "alarms-to-logs":
		desc.Translator = &pluginv1.TranslatorCapability{Translations: []*pluginv1.Translation{{FromTypeUrl: alarmURL, ToTypeUrl: recordwire.LogsURL}}}
	case "idle":
		desc.Effector = &pluginv1.EffectorCapability{}
	case "mixed":
		desc.Producer = &pluginv1.ProducerCapability{TypeUrls: []string{
			recordwire.LogsURL, recordwire.MetricsURL, recordwire.TracesURL, recordwire.FlowsURL, pumpURL,
		}}
	default:
		desc.Producer = &pluginv1.ProducerCapability{TypeUrls: []string{recordwire.LogsURL}}
	}
	return desc, nil
}

func (p *testPlugin) Initialize(context.Context, *pluginv1.InitializeRequest) (*pluginv1.InitializeResponse, error) {
	return &pluginv1.InitializeResponse{}, nil
}

func (p *testPlugin) Start(context.Context, *pluginv1.StartRequest) (*pluginv1.StartResponse, error) {
	return &pluginv1.StartResponse{}, nil
}

func (p *testPlugin) Stop(context.Context, *pluginv1.StopRequest) (*pluginv1.StopResponse, error) {
	return &pluginv1.StopResponse{}, nil
}

func logLine(i uint64, n int) *pluginv1.Record {
	rec, err := recordwire.EncodeLog(embed.LogRecord{Message: fmt.Sprintf("tick %d line %d", i, n)})
	if err != nil {
		panic(err)
	}
	return rec
}

func (p *testPlugin) Generate(req *pluginv1.GenerateRequest, stream grpc.ServerStreamingServer[pluginv1.GenerateResponse]) error {
	tick := req.GetTick()
	send := func(records ...*pluginv1.Record) error {
		return stream.Send(&pluginv1.GenerateResponse{Records: records})
	}
	switch p.name {
	case "pumps-to-logs":
		for _, rec := range p.batch {
			log, err := recordwire.EncodeLog(embed.LogRecord{Message: strings.Trim(fmt.Sprintf("%+q", rec.GetPayload().GetValue()), `"`)})
			if err != nil {
				return err
			}
			if err := send(log); err != nil {
				return err
			}
		}
	case "logs":
		for n := range 5 {
			if err := send(logLine(tick.GetIndex(), n)); err != nil {
				return err
			}
		}
	case "mixed":
		value := float64(tick.GetIndex())
		metric, err := recordwire.EncodeMetric(embed.MetricPoint{Name: "ticks", Type: embed.MetricTypeCounter, DoubleValue: &value,
			Metadata: embed.MetricPointMetadata{Timestamp: tick.GetTime().AsTime()}})
		if err != nil {
			return err
		}
		span, err := recordwire.EncodeSpan(embed.Span{TraceID: strings.Repeat("0a", 16), SpanID: strings.Repeat("0b", 8), Name: "tick"})
		if err != nil {
			return err
		}
		flow, err := recordwire.EncodeFlow(embed.FlowRecord{Packets: tick.GetIndex()})
		if err != nil {
			return err
		}
		return send(logLine(tick.GetIndex(), 0), metric, span, flow, record(pumpURL, fmt.Sprint(tick.GetIndex())), record(alarmURL, ""))
	case "crashes":
		if err := send(logLine(tick.GetIndex(), 0)); err != nil {
			return err
		}
		if tick.GetIndex() == 2 {
			// The host waits here, so the record arrives before the crash.
			for range time.Tick(moment) {
				if _, err := os.Stat(filepath.Join(os.Getenv(envDir), "crash")); err == nil {
					os.Exit(3)
				}
			}
		}
	case "dies":
		os.Exit(3)
	case "endless":
		for {
			if err := send(logLine(tick.GetIndex(), 0)); err != nil {
				return err
			}
		}
	}
	return nil
}
