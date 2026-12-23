package luaplugin_test

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"math"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	environmentv1 "github.com/observiq/blitz/proto/blitz/environment/v1"
	flowv1 "github.com/observiq/blitz/proto/blitz/flow/v1"
	pluginv1 "github.com/observiq/blitz/proto/blitz/plugin/v1"
	"github.com/observiq/blitz/sdk/go/blitzplugin"
	"github.com/observiq/blitz/sdk/go/blitzplugin/plugintest"
	"github.com/observiq/blitz/sdk/lua/luaplugin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/prototext"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// start runs a script behind the Go SDK and a gRPC connection.
func start(t *testing.T, source string) *plugintest.Host {
	t.Helper()
	plugin, err := luaplugin.Load("test.lua", []byte(source), luaplugin.Options{})
	require.NoError(t, err)
	return plugintest.New(t, plugin)
}

// producer returns a script whose produce has the given body.
func producer(body string) string {
	return `
local plugin = {name = "test", produces = {blitz.LOGS, blitz.METRICS, blitz.TRACES, blitz.FLOWS}}
local resource = {["host.name"] = "h", ["telemetry.source"] = "t"}
local function line(body)
  return blitz.log_record{body = body, time_unix_nano = 1, resource = resource}
end
function plugin:produce(tick)
` + body + `
end
return plugin`
}

// values runs the body of a produce function, and returns the bodies of its log
// records.
func values(t *testing.T, body string) []any {
	t.Helper()
	host := start(t, producer(body))
	require.NoError(t, host.Initialize(nil))
	records, err := host.Produce(0)
	require.NoError(t, err)
	return bodies(t, records)
}

func bodies(t *testing.T, records []*blitzplugin.Record) []any {
	t.Helper()
	var found []any
	for _, record := range records {
		logs, err := blitzplugin.Unpack[*logspb.ResourceLogs](record)
		require.NoError(t, err)
		value := logs.GetScopeLogs()[0].GetLogRecords()[0].GetBody()
		switch {
		case value.GetArrayValue() != nil, value.GetKvlistValue() != nil, value.GetBytesValue() != nil:
			found = append(found, value)
		default:
			field := value.ProtoReflect().WhichOneof(value.ProtoReflect().Descriptor().Oneofs().Get(0))
			found = append(found, value.ProtoReflect().Get(field).Interface())
		}
	}
	return found
}

// failure runs the body of a produce function, and returns its error.
func failure(t *testing.T, body string) string {
	t.Helper()
	host := start(t, producer(body))
	require.NoError(t, host.Initialize(nil))
	_, err := host.Produce(0)
	require.Error(t, err)
	return status.Convert(err).Message()
}

// assertSame compares messages.
func assertSame[M proto.Message](t *testing.T, want, got []M, about ...any) {
	t.Helper()
	require.Len(t, got, len(want), about...)
	for i := range want {
		assert.Truef(t, proto.Equal(want[i], got[i]), "%v: want %s\n got %s", about, prototext.Format(want[i]), prototext.Format(got[i]))
	}
}

func example(t *testing.T) string {
	t.Helper()
	source, err := os.ReadFile("../examples/door-badges.lua")
	require.NoError(t, err)
	return string(source)
}

func TestExample(t *testing.T) {
	host := start(t, example(t))
	err := host.Initialize(map[string]any{"doors": "pharmacy"})
	require.Equal(t, codes.InvalidArgument, status.Code(err))
	require.Equal(t, "doors has to be a list with at least one name", status.Convert(err).Message())
	require.NoError(t, host.Initialize(map[string]any{"doors": []any{"pharmacy"}}))
	records, err := host.Produce(0)
	require.NoError(t, err)

	// The same as the example of the Go SDK gives.
	want, err := blitzplugin.LogRecord{
		Time: plugintest.Epoch, Body: "2024-01-15T09:30:00Z badge accepted user=jsmith door=pharmacy", SeverityText: "INFO",
		Resource: blitzplugin.Attributes{"host.name": "badge-pharmacy", "telemetry.source": "door-badges"},
	}.Record()
	require.NoError(t, err)
	assertSame(t, []*blitzplugin.Record{want}, records)
}

func TestGuideShowsTheExample(t *testing.T) {
	guide, err := os.ReadFile("../README.md")
	require.NoError(t, err)
	assert.Contains(t, string(guide), "```lua\n"+example(t)+"```")
}

// Every other piece of Lua in the guide has to run too.
func TestGuideSnippets(t *testing.T) {
	guide, err := os.ReadFile("../README.md")
	require.NoError(t, err)
	blocks := regexp.MustCompile("(?s)```lua\n(.*?)```").FindAllStringSubmatch(string(guide), -1)
	require.Greater(t, len(blocks), 1)
	for _, block := range blocks {
		if strings.HasPrefix(block[1], "local plugin") {
			continue // The example.
		}
		host := start(t, producer("do "+block[1]+" end"))
		require.NoError(t, host.Initialize(nil))
		_, err := host.Produce(0)
		require.NoError(t, err, block[1])
	}
}

// all has every capability.
const all = `
local plugin = {
  name = "all", version = "2.1",
  produces = {blitz.LOGS}, delivers = {blitz.LOGS, blitz.FLOWS},
  translates = {{blitz.LOGS, blitz.METRICS}},
  contributes = {
    blitz.Claim.override("naming.hostname"), blitz.Claim.override("seed.users"),
    blitz.Claim.add("value.department"), blitz.Claim.add("environment.networks"),
    blitz.Claim.add("identity.acme.Pump"),
  },
}
local running, delivered = "no", 0
local function line(body)
  return blitz.log_record{body = body, time_unix_nano = 1,
    resource = {["host.name"] = "h", ["telemetry.source"] = "t"}}
end
function plugin:start() running = "yes" end
function plugin:stop() running = "stopped" end
function plugin:deliver(batch)
  delivered = delivered + #batch.records
  assert(batch.from_type_url == "" and batch.to_type_url == "")
  for i, record in ipairs(batch.records) do
    if record.type_url == blitz.FLOWS then batch:reject(i, "no flows \255") end
  end
end
function plugin:produce(tick) return {line(running), line(delivered)} end
function plugin:translate(batch)
  assert(batch.from_type_url == blitz.LOGS and batch.to_type_url == blitz.METRICS)
  for _, record in ipairs(batch.records) do
    local log = blitz.unpack(record).scope_logs[1].log_records[1]
    batch:emit(blitz.gauge{name = log.body.string_value, value = 1, time_unix_nano = log.time_unix_nano,
      resource = {["host.name"] = "h", ["telemetry.source"] = "t"}})
  end
end
function plugin:contribute(request)
  assert(request.grants["naming.hostname"] == "override" and request.grants["value.department"] == "add")
  assert(request.now_unix_nano == blitz.integer("1705311000000000001"))
  assert(request.config.prefix == "acme")
  local names = {}
  for i, subject in ipairs(request.name_subjects) do
    names[i] = string.format("%s-%s-%d-%d", request.config.prefix, subject.system.role, subject.index,
      request:random(subject.index):below(100))
  end
  local networks = request.base.networks
  networks[1].name = "Changed"
  return blitz.contribution{
    names = names, seeds = {["seed.users"] = request.seed},
    values = {["value.department"] = {"Finance", {"Sales", 3}, {"Legal", 0}}},
    environment = {networks = networks},
    identities = {blitz.record(blitz.type_url("acme.Pump"), "\8\1")},
  }
end
return plugin`

func TestEveryCapability(t *testing.T) {
	host := start(t, all)
	description, err := host.Client.Describe(t.Context(), &pluginv1.DescribeRequest{})
	require.NoError(t, err)
	assertSame(t, []*pluginv1.DescribeResponse{{
		InterfaceVersions: []uint32{1}, Name: "all", Version: "2.1",
		Producer: &pluginv1.ProducerCapability{TypeUrls: []string{blitzplugin.Logs}},
		Output:   &pluginv1.OutputCapability{TypeUrls: []string{blitzplugin.Logs, blitzplugin.Flows}},
		Translator: &pluginv1.TranslatorCapability{Translations: []*pluginv1.Translation{
			{FromTypeUrl: blitzplugin.Logs, ToTypeUrl: blitzplugin.Metrics},
		}},
		Effector: &pluginv1.EffectorCapability{},
		DatagenProvider: &pluginv1.DatagenProviderCapability{Claims: []*pluginv1.SurfaceClaim{
			{Surface: "naming.hostname", Mode: blitzplugin.ModeOverride},
			{Surface: "seed.users", Mode: blitzplugin.ModeOverride},
			{Surface: "value.department", Mode: blitzplugin.ModeAdd},
			{Surface: "environment.networks", Mode: blitzplugin.ModeAdd},
			{Surface: "identity.acme.Pump", Mode: blitzplugin.ModeAdd},
		}},
	}}, []*pluginv1.DescribeResponse{description})

	const seed = math.MinInt64 + 1
	config, err := structpb.NewStruct(map[string]any{"prefix": "acme"})
	require.NoError(t, err)
	grants := description.GetDatagenProvider().GetClaims()
	request := &pluginv1.ContributeRequest{
		Seed: seed, Config: config, Now: timestamppb.New(plugintest.Epoch.Add(1)), Base: plugintest.Environment(),
		NameSubjects: []*pluginv1.NameSubject{{Surface: "naming.hostname", Index: 4,
			Subject: &pluginv1.NameSubject_System{System: &environmentv1.System{Role: "server"}}}},
	}
	for _, claim := range grants {
		request.Grants = append(request.Grants, &pluginv1.SurfaceGrant{Surface: claim.GetSurface(), Mode: claim.GetMode()})
	}
	contribution, err := host.Contribute(request)
	require.NoError(t, err)
	networks := plugintest.Environment().GetNetworks()
	networks[0].Name = "Changed"
	number := blitzplugin.DeriveRandom(seed, 4).Below(100)
	assertSame(t, []*pluginv1.ContributeResponse{{
		Names: []string{"acme-server-4-" + strconv.FormatUint(number, 10)},
		Seeds: []*pluginv1.SeedContribution{{Surface: "seed.users", Seed: seed}},
		Values: []*pluginv1.ValueContribution{{Surface: "value.department", Values: []*pluginv1.WeightedValue{
			{Value: "Finance", Weight: 1}, {Value: "Sales", Weight: 3}, {Value: "Legal"},
		}}},
		Environment: &environmentv1.Environment{SchemaVersion: 1, Networks: networks},
		Identities:  []*anypb.Any{{TypeUrl: "type.googleapis.com/acme.Pump", Value: []byte{8, 1}}},
	}}, []*pluginv1.ContributeResponse{contribution})

	require.NoError(t, host.Initialize(nil))
	require.NoError(t, host.Start())
	flow, err := blitzplugin.NewRecord(&flowv1.FlowRecord{})
	require.NoError(t, err)
	log, err := blitzplugin.LogRecord{Time: plugintest.Epoch, Body: "one",
		Resource: blitzplugin.Attributes{"host.name": "h", "telemetry.source": "t"}}.Record()
	require.NoError(t, err)
	rejected, err := host.Deliver(log, flow)
	require.NoError(t, err)
	require.Len(t, rejected, 1)
	assert.Equal(t, uint32(1), rejected[0].GetIndex())
	assert.Equal(t, "no flows \uFFFD", rejected[0].GetReason())
	// All functions share the variables of the script.
	records, err := host.Produce(0)
	require.NoError(t, err)
	assert.Equal(t, []any{"yes", int64(2)}, bodies(t, records))
	require.NoError(t, host.Stop())
	records, err = host.Produce(1)
	require.NoError(t, err)
	assert.Equal(t, []any{"stopped", int64(2)}, bodies(t, records))

	translated, err := host.Translate(blitzplugin.Translation{From: blitzplugin.Logs, To: blitzplugin.Metrics}, log)
	require.NoError(t, err)
	want, err := blitzplugin.Gauge{Name: "one", Value: 1, Time: plugintest.Epoch,
		Resource: blitzplugin.Attributes{"host.name": "h", "telemetry.source": "t"}}.Record()
	require.NoError(t, err)
	assertSame(t, []*blitzplugin.Record{want}, translated)
}

func TestWrongReject(t *testing.T) {
	log, err := blitzplugin.NewRecord(&logspb.ResourceLogs{})
	require.NoError(t, err)
	for index, want := range map[string]string{
		"0": "the batch has 1 records and none at 0", "2": "the batch has 1 records and none at 2", "0.5": "0.5 is not a whole number",
	} {
		host := start(t, `return {name = "x", delivers = {blitz.LOGS}, deliver = function(self, batch) batch:reject(`+index+`, "why") end}`)
		require.NoError(t, host.Initialize(nil))
		_, err = host.Deliver(log)
		assert.ErrorContains(t, err, want)
	}
}

func TestEnvironment(t *testing.T) {
	host := start(t, `
local plugin = {name = "test", produces = {blitz.LOGS}}
local changes = 0
local function line(body)
  return blitz.log_record{body = body, time_unix_nano = 1,
    resource = {["host.name"] = "h", ["telemetry.source"] = "t"}}
end
function plugin:initialize() self.first = self.environment.systems[1].hostname end
function plugin:environment_changed() changes = changes + 1 end
function plugin:produce()
  local system = self.environment.systems[1]
  local keys = {}
  for key in pairs(self.environment.networks[1]) do keys[#keys + 1] = key end
  local pumps = {}
  for _, pump in ipairs(self.snapshot:identities(blitz.type_url("acme.Pump"))) do pumps[#pumps + 1] = pump.value end
  return {
    line(self.first), line(system.hostname), line(system.os_info.name), line(system.interfaces[1].ipv4),
    line(#self.environment.users), line(self.environment.networks[1].vlan), line(table.concat(keys, " ")),
    line(tostring(system.cert)), line(next(self.environment.networks[2]) ),
    line(self.snapshot.revision), line(self.snapshot.instance), line(self.snapshot.peers), line(pumps), line(changes),
    line(self.snapshot.environment == self.environment),
  }
end
return plugin`)
	host.Context.Revision = math.MaxUint64 / 4
	host.Context.Instance, host.Context.PeerInstances = "a", []string{"b", "c"}
	host.Context.ExtraIdentities = []*anypb.Any{
		{TypeUrl: "type.googleapis.com/acme.Other"}, {TypeUrl: "type.googleapis.com/acme.Pump", Value: []byte("p1")},
	}
	require.NoError(t, host.Initialize(nil))
	records, err := host.Produce(0)
	require.NoError(t, err)
	got := bodies(t, records)
	assert.Equal(t, []any{"web-01", "web-01", "Ubuntu", "192.0.2.10", int64(3), int64(10)}, got[:6])
	var fields []string
	names := (&environmentv1.Network{}).ProtoReflect().Descriptor().Fields()
	for i := range names.Len() {
		fields = append(fields, string(names.Get(i).Name()))
	}
	assert.Equal(t, strings.Join(fields, " "), got[6], "pairs sees every field, in the order of the .proto file")
	assert.Equal(t, []any{"nil", fields[0], int64(math.MaxUint64 / 4), "a"}, got[7:11])
	assert.Contains(t, protoText(got[11]), "b")
	assert.Contains(t, protoText(got[11]), "c")
	assert.Contains(t, protoText(got[12]), "p1")
	assert.NotContains(t, protoText(got[12]), "Other")
	assert.Equal(t, []any{int64(0), true}, got[13:])

	host.Context.Environment.Systems = host.Context.Environment.Systems[1:]
	require.NoError(t, host.ChangeEnvironment())
	records, err = host.Produce(1)
	require.NoError(t, err)
	got = bodies(t, records)
	assert.Equal(t, []any{"web-01", "db-01"}, got[:2])
	assert.Equal(t, int64(1), got[13])
}

func protoText(message any) string {
	text, _ := proto.Marshal(message.(proto.Message))
	return string(text)
}

func TestConfiguration(t *testing.T) {
	host := start(t, `
local plugin = {name = "test", produces = {blitz.LOGS}}
function plugin:produce()
  local keys = {}
  for key in pairs(self.config) do keys[#keys + 1] = key end
  return blitz.log_record{time_unix_nano = 1, resource = {["host.name"] = "h", ["telemetry.source"] = "t"},
    body = {config = self.config, keys = table.concat(keys, " "), missing = self.config.none == nil}}
end
return plugin`)
	err := host.Initialize(map[string]any{"list": []any{"a", []any{nil}}})
	assert.Equal(t, codes.InvalidArgument, status.Code(err))
	assert.Contains(t, status.Convert(err).Message(), "list: item 1 of the list is null")
	config := map[string]any{"b": true, "a": 1.5, "c": []any{"x", map[string]any{"y": 2}}, "big": "9007199254740993"}
	require.NoError(t, host.Initialize(config))
	records, err := host.Produce(0)
	require.NoError(t, err)
	want, err := blitzplugin.LogRecord{Time: time.Unix(0, 1), Resource: blitzplugin.Attributes{"host.name": "h", "telemetry.source": "t"},
		Body: blitzplugin.Attributes{"config": map[string]any{"b": true, "a": 1.5, "c": []any{"x", map[string]any{"y": 2}}, "big": "9007199254740993"},
			"keys": "a b big c", "missing": true}}.Record()
	require.NoError(t, err)
	assertSame(t, []*blitzplugin.Record{want}, records)
}

func TestWrongDeclarations(t *testing.T) {
	for source, want := range map[string]string{
		`return`:                              "it returned nil",
		`return 5`:                            "it returned 5",
		`syntax error here`:                   "the script cannot be read",
		`goto nowhere`:                        "the script cannot be read",
		`error("no luck")`:                    "test.lua:1: no luck",
		`error({})`:                           "table:",
		`error(blitz.ConfigError("no luck"))`: "no luck",
		`return {name = 5, version = {}}`:     "name: 5 is not text\nversion: a table is not text",
		`return {name = "x", produce = 5, produces = {}}`:                              "produce: 5 is not a function",
		`return {name = "x", produce = function() end}`:                                "produce() and produces belong together",
		`return {name = "x", delivers = {blitz.LOGS}}`:                                 "deliver() and delivers belong together",
		`return {name = "x", produce = function() end, produces = "logs"}`:             `produces: "logs" is not a table`,
		`return {name = "x", deliver = function() end, delivers = {1}}`:                "delivers: 1 is not text",
		`return {name = "x", translate = function() end, translates = {{blitz.LOGS}}}`: "translates: a translation is a list of two",
		`return {name = "x", translate = function() end, translates = {5}}`:            "translates: 5 is not a table",
		`return {name = "x", start = function() end}`:                                  "an Effector needs both start() and stop()",
		`return {name = "x", contribute = function() end, contributes = {"value.x"}}`:  `contributes: "value.x" is not a claim`,
		`return blitz.LOG`: `blitz has no field "LOG"`,
	} {
		_, err := luaplugin.Load("test.lua", []byte(source), luaplugin.Options{})
		assert.ErrorContains(t, err, want, source)
	}
	_, err := luaplugin.Load("test.lua", []byte(`return {}`), luaplugin.Options{Timeout: -1})
	assert.ErrorContains(t, err, "the timeout has to be positive")

	// What the values have to be is up to the Go SDK.
	plugin, err := luaplugin.Load("test.lua", []byte("#!/usr/bin/blitz-lua\nreturn {name = 'X', produces = {'logs'}, produce = print}"), luaplugin.Options{})
	require.NoError(t, err)
	_, err = blitzplugin.NewService(plugin)
	assert.ErrorContains(t, err, "Name has to be lowercase")
	assert.ErrorContains(t, err, `"logs" is not a type URL`)
}

func TestErrors(t *testing.T) {
	for raise, want := range map[string]*status.Status{
		`error(blitz.ConfigError("wrong \255"))`:        status.New(codes.InvalidArgument, "wrong \uFFFD"),
		`error(blitz.RetryableError("later"))`:          status.New(codes.Unavailable, "later"),
		`error(blitz.PluginError("gone", "NOT_FOUND"))`: status.New(codes.NotFound, "gone"),
		`error(blitz.PluginError("odd"))`:               status.New(codes.Internal, "odd"),
		`blitz.PluginError("fine", "OK")`:               status.New(codes.Internal, `test.lua:8: "OK" is not the name of a gRPC status for an error, such as "NOT_FOUND"`),
		`error("text \255")`:                            status.New(codes.Internal, "test.lua:8: text \uFFFD"),
		`local x = nil; x.y = 1`:                        status.New(codes.Internal, "test.lua:8: attempt to index a non-table object(nil) with key 'y'"),
		`local ok, e = pcall(error, blitz.ConfigError("m")); error(e.message .. e.code .. tostring(e))`: status.New(codes.Internal, "test.lua:8: mINVALID_ARGUMENTm"),
		`return blitz.ConfigError("m").text`: status.New(codes.Internal, `test.lua:8: an error has no field "text", only message and code`),
		`return 5`:                           status.New(codes.Internal, "produce has to return records: 5 is not a record"),
		`return {line("a"), "b"}`:            status.New(codes.Internal, `produce has to return records: "b" is not a record`),
		`return {a = line("a")}`:             status.New(codes.Internal, `produce has to return records: the table is not a list: it has the key "a" after 0 items`),
		`tick:emit("b")`:                     status.New(codes.Internal, `test.lua:8: "b" is not a record`),
		`tick.emit(line("a"))`:               status.New(codes.Internal, "test.lua:8: call emit with a colon, as in x:emit(...)"),
		`return tick.time`:                   status.New(codes.Internal, `test.lua:8: a tick has no field "time"`),
		`return self.environment.user`:       status.New(codes.Internal, `test.lua:8: Environment has no field "user"`),
		`return blitz.record("type.googleapis.com/acme.Pump", "")`: status.New(codes.Internal, `the plugin emitted a record of undeclared type "type.googleapis.com/acme.Pump"`),
	} {
		host := start(t, producer(raise))
		require.NoError(t, host.Initialize(nil))
		_, err := host.Produce(0)
		assert.Equal(t, want.Code(), status.Code(err), raise)
		assert.Equal(t, want.Message(), status.Convert(err).Message(), raise)
	}
}

func TestContributeHasToReturnAContribution(t *testing.T) {
	host := start(t, `return {name = "x", contributes = {blitz.Claim.add("value.x")}, contribute = function() return {} end}`)
	_, err := host.Contribute(&pluginv1.ContributeRequest{})
	assert.Equal(t, "contribute has to return a blitz.contribution, not a table", status.Convert(err).Message())
	config, err := structpb.NewStruct(map[string]any{"x": []any{nil}})
	require.NoError(t, err)
	_, err = host.Contribute(&pluginv1.ContributeRequest{Config: config})
	assert.Equal(t, codes.InvalidArgument, status.Code(err))
}

func TestWrongContributions(t *testing.T) {
	for contribution, want := range map[string]string{
		`{seed = 1}`:                              `there is no field "seed"`,
		`{seeds = 1}`:                             "seeds: 1 is not a table",
		`{seeds = {["seed.x"] = 1.5}}`:            "seeds: 1.5 is not a whole number",
		`{seeds = {1}}`:                           "seeds: 1 is not text",
		`{values = {["value.x"] = {5}}}`:          "values: 5 is not a table",
		`{values = {["value.x"] = {{a = 1}}}}`:    "values: the table is not a list",
		`{values = {["value.x"] = {{"a"}}}}`:      "values: a value is text, or text and its weight",
		`{values = {["value.x"] = {{1, 1}}}}`:     "values: 1 is not text",
		`{values = {["value.x"] = {{"a", -1}}}}`:  "values: -1",
		`{names = {1}}`:                           "names: 1 is not text",
		`{environment = 1}`:                       "environment: 1 is not a table",
		`{environment = {user = {}}}`:             `environment: Environment has no field "user"`,
		`{environment = {users = {{email = 1}}}}`: "environment: users: email: 1 does not fit, it has to be string",
		`{identities = {{}}}`:                     "identities: a table is not a record",
	} {
		assert.Contains(t, failure(t, "blitz.contribution"+contribution), want, contribution)
	}
}

// Records that were emitted before an error count.
func TestEmit(t *testing.T) {
	host := start(t, producer(`
  tick:emit(line("a"))
  pcall(function() tick:emit(line("b")) end)
  if tick.index == 1 then error("after two") end
  return line("c")`))
	require.NoError(t, host.Initialize(nil))
	records, err := host.Produce(0)
	require.NoError(t, err)
	assert.Equal(t, []any{"a", "b", "c"}, bodies(t, records))
	records, err = host.Produce(1)
	require.Error(t, err)
	assert.Equal(t, []any{"a", "b"}, bodies(t, records))

	assert.Contains(t, failure(t, `coroutine.wrap(function() tick:emit(line("a")) end)()`), "emit does not work inside of a coroutine")
	// An error of emit fails the tick, even if the script catches it.
	for body, want := range map[string]string{
		`pcall(tick.emit, tick, blitz.record("type.googleapis.com/x", "")) return line("a")`:          "undeclared type",
		`coroutine.resume(coroutine.create(function() tick:emit(line("a")) end)) return line("b")`:    "emit does not work inside of a coroutine",
		`pcall(tick.emit, tick, 5) return line("a")`:                                                  "5 is not a record",
		`pcall(tick.emit, tick) return line("a")`:                                                     "nil is not a record",
		`pcall(tick.emit, tick, 5) pcall(tick.emit, tick, blitz.record("type.googleapis.com/x", ""))`: "5 is not a record",
	} {
		assert.Contains(t, failure(t, body), want, body)
	}
	// The next tick starts afresh.
	host = start(t, producer(`if tick.index == 0 then pcall(tick.emit, tick, 5) end return line("a")`))
	require.NoError(t, host.Initialize(nil))
	_, err = host.Produce(0)
	require.Error(t, err)
	_, err = host.Produce(1)
	require.NoError(t, err)
}

func TestLogging(t *testing.T) {
	var logged bytes.Buffer
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logged, nil)))
	defer slog.SetDefault(before)
	failure(t, `blitz.log.info("one") blitz.log.warning(2) blitz.log.error(blitz.integer("9007199254740993")) error("oh")`)
	var lines []string
	for line := range strings.Lines(logged.String()) {
		var fields struct{ Level, Msg, Function, Stack string }
		require.NoError(t, json.Unmarshal([]byte(line), &fields))
		lines = append(lines, fields.Level+" "+fields.Msg)
		if fields.Function != "" {
			assert.Equal(t, "produce", fields.Function)
			assert.Contains(t, fields.Stack, "test.lua:8:")
		}
	}
	assert.Equal(t, []string{"INFO one", "WARN 2", "ERROR 9007199254740993", "ERROR the script failed"}, lines)
}

// Blitz asks twice and compares the bytes, since it does not know the type.
func TestIdentitiesAreReproducible(t *testing.T) {
	host := start(t, `
local plugin = {name = "x", contributes = {blitz.Claim.add("identity.google.protobuf.Struct")}}
function plugin:contribute()
  local fields = {}
  for c in ("abcdefghijkl"):gmatch(".") do fields[c] = {string_value = "x"} end
  return blitz.contribution{identities = {blitz.record(blitz.type_url("google.protobuf.Struct"), {fields = fields})}}
end
return plugin`)
	request := &pluginv1.ContributeRequest{
		Now: timestamppb.New(time.Unix(1, 0)), Base: &environmentv1.Environment{SchemaVersion: 1},
		Grants: []*pluginv1.SurfaceGrant{{Surface: "identity.google.protobuf.Struct", Mode: blitzplugin.ModeAdd}},
	}
	first, err := host.Contribute(request)
	require.NoError(t, err)
	require.Len(t, first.GetIdentities(), 1)
	for range 20 {
		again, err := host.Contribute(request)
		require.NoError(t, err)
		require.True(t, proto.Equal(first, again))
	}
}
