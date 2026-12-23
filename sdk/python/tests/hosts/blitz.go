//go:build ignore

// Command blitz takes a plugin through its life in the host of Blitz itself,
// internal/pluginhost, with a crash in the middle. The plugin has to be
// plugins/full.py.
//
// Usage: blitz python plugin directory
//
// It writes what the plugin gave as one line of JSON on standard output, and
// Blitz's log on standard error, also as JSON.
package main

import (
	"context"
	"encoding/json"
	"log"
	"os"
	"time"

	"github.com/observiq/blitz/internal/pluginhost"
	environmentv1 "github.com/observiq/blitz/proto/blitz/environment/v1"
	pluginv1 "github.com/observiq/blitz/proto/blitz/plugin/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	"go.uber.org/zap"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func main() {
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	host, err := pluginhost.New(pluginhost.Options{
		Logger:         must(zap.NewProduction()),
		HealthInterval: 10 * time.Millisecond,
		Restart:        pluginhost.RestartPolicy{InitialDelay: time.Millisecond},
	})
	check(err)
	plugin := must(host.Launch(ctx, pluginhost.Spec{Path: os.Args[1], Args: os.Args[2:3]}))

	naming := must(plugin.Contribute(ctx, &pluginv1.ContributeRequest{
		Config:       must(structpb.NewStruct(map[string]any{"site": "north"})),
		Grants:       []*pluginv1.SurfaceGrant{{Surface: "naming.hostname", Mode: pluginv1.ContributionMode_CONTRIBUTION_MODE_OVERRIDE}},
		NameSubjects: []*pluginv1.NameSubject{{Surface: "naming.hostname", Index: 4}},
	}))
	check(plugin.Run(ctx, &pluginv1.InitializeRequest{
		Seed:               7,
		Config:             must(structpb.NewStruct(map[string]any{"directory": os.Args[3], "mode": "print"})),
		EnvironmentContext: environment(1, "web-01", "web-02", "db-01"),
	}))

	var ticks [][]string
	produce := func(index uint64) ([]*pluginv1.Record, error) {
		return generate(ctx, plugin, &pluginv1.GenerateRequest{Purpose: &pluginv1.GenerateRequest_Tick{
			Tick: &pluginv1.Tick{Index: index, Time: timestamppb.Now()},
		}})
	}
	records := must(produce(0))
	ticks = append(ticks, describe(records))

	process := must(os.FindProcess(plugin.Status().PID))
	check(process.Kill())
	for plugin.Status().Restarts == 0 || plugin.Status().State != pluginhost.StateRunning {
		check(ctx.Err())
		time.Sleep(time.Millisecond)
	}
	ticks = append(ticks, describe(must(produce(1))))
	check(plugin.UpdateEnvironment(ctx, environment(2, "new-01")))
	ticks = append(ticks, describe(must(produce(2))))

	must(plugin.Consume(ctx, &pluginv1.ConsumeRequest{Records: records[:1]}))
	translation := &pluginv1.Translation{
		FromTypeUrl: records[1].GetPayload().GetTypeUrl(), ToTypeUrl: records[0].GetPayload().GetTypeUrl(),
	}
	must(plugin.Consume(ctx, &pluginv1.ConsumeRequest{Records: records[1:], Translation: translation}))
	translated := must(generate(ctx, plugin,
		&pluginv1.GenerateRequest{Purpose: &pluginv1.GenerateRequest_Translation{Translation: translation}}))

	start := time.Now()
	check(host.Stop(ctx))
	check(json.NewEncoder(os.Stdout).Encode(map[string]any{
		"names":           naming.GetNames(),
		"ticks":           ticks,
		"translated":      describe(translated),
		"restarts":        plugin.Status().Restarts,
		"seconds_to_stop": time.Since(start).Seconds(),
	}))
}

func environment(revision uint64, hostnames ...string) *pluginv1.EnvironmentContext {
	built := &environmentv1.Environment{SchemaVersion: 1}
	for _, name := range hostnames {
		built.Systems = append(built.Systems, &environmentv1.System{Hostname: name})
	}
	return &pluginv1.EnvironmentContext{Environment: built, Revision: revision}
}

func generate(ctx context.Context, plugin *pluginhost.Plugin, req *pluginv1.GenerateRequest) ([]*pluginv1.Record, error) {
	var records []*pluginv1.Record
	err := plugin.Generate(ctx, req, func(part []*pluginv1.Record) error {
		records = append(records, part...)
		return nil
	})
	return records, err
}

// describe returns the body of each log record, and the type of any other record.
func describe(records []*pluginv1.Record) []string {
	var described []string
	for _, record := range records {
		logs := &logspb.ResourceLogs{}
		if record.GetPayload().MessageIs(logs) {
			check(record.GetPayload().UnmarshalTo(logs))
			described = append(described, logs.GetScopeLogs()[0].GetLogRecords()[0].GetBody().GetStringValue())
		} else {
			described = append(described, record.GetPayload().GetTypeUrl())
		}
	}
	return described
}

func must[T any](value T, err error) T {
	check(err)
	return value
}

func check(err error) {
	if err != nil {
		log.Fatal(err)
	}
}
