package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	f5catalog "github.com/observiq/blitz/generator/f5/catalog"
	welcatalog "github.com/observiq/blitz/generator/wel/catalog"
	"github.com/observiq/blitz/internal/config"
	"github.com/observiq/blitz/internal/plugintest"
)

// none is an event without a sourcetype, which gets the default of Splunk.
const none = "(none)"

// splunkEvent is one event as Splunk gets it.
type splunkEvent struct {
	sourceType string // none without one
	text       string // the raw line, or the JSON of a parsed event
}

// splunkEvents is a HEC endpoint that keeps all events.
type splunkEvents struct {
	*httptest.Server
	mu     sync.Mutex
	events []splunkEvent
	err    error
}

func newSplunkEvents(t *testing.T) *splunkEvents {
	t.Helper()
	s := &splunkEvents{}
	s.Server = httptest.NewServer(s)
	t.Cleanup(s.Close)
	return s
}

func (s *splunkEvents) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for dec := json.NewDecoder(r.Body); dec.More(); {
		var e struct {
			SourceType *string `json:"sourcetype"`
			Event      json.RawMessage
		}
		if err := dec.Decode(&e); err != nil {
			s.err = err
			return
		}
		got := splunkEvent{sourceType: none, text: string(e.Event)}
		if e.SourceType != nil {
			got.sourceType = *e.SourceType
		}
		var line string
		if json.Unmarshal(e.Event, &line) == nil {
			got.text = line
		}
		s.events = append(s.events, got)
	}
	_, _ = w.Write([]byte(`{"text":"Success","code":0}`))
}

// output is the YAML of an output that sends here, with more settings of hec.
func (s *splunkEvents) output(more string) string {
	return fmt.Sprintf("{type: hec, hec: {host: 127.0.0.1, port: %d, token: t, batchTimeout: 20ms, enableAck: false, enableTLS: false%s}}",
		s.Listener.Addr().(*net.TCPAddr).Port, more)
}

func (s *splunkEvents) got(t *testing.T) []splunkEvent {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	require.NoError(t, s.err)
	require.NotEmpty(t, s.events)
	return slices.Clone(s.events)
}

// runToSplunk runs the CLI with one generator and returns the events it sent.
func runToSplunk(t *testing.T, generator, hec string) []splunkEvent {
	t.Helper()
	s := newSplunkEvents(t)
	origFile := configFile
	t.Cleanup(func() { configFile = origFile })
	configFile = writeConfig(t, fmt.Sprintf("generators: [%s]\noutput: %s\nmetrics: {port: %d}\n", generator, s.output(hec), freePort(t)))
	runEnds(t)
	return s.got(t)
}

func always(sourceType string) func(string) string {
	return func(string) string { return sourceType }
}

type sourceTypeCase struct {
	generator string // the entry of the generators: list
	want      func(line string) string
	covers    []*regexp.Regexp // each has to match an event
}

var nginxErrorLine = regexp.MustCompile(` nginx: \d{4}/\d\d/\d\d \d\d:\d\d:\d\d \[(error|warn)\] `)

// sourceTypeCases has the cases of each generator type. One without cases makes no
// logs, so its events cannot get to Splunk.
func sourceTypeCases(t *testing.T) map[config.GeneratorType]map[string]sourceTypeCase {
	t.Helper()
	dir := t.TempDir()
	file := func(name string, lines ...string) string {
		path := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600))
		return path
	}
	replay := func(path string) string {
		return fmt.Sprintf("{type: filegen, filegen: {source: '%s', mode: replay, rate: 1ms}}", path)
	}
	simple := func(name, want string) map[string]sourceTypeCase {
		return map[string]sourceTypeCase{"default": {generator: fmt.Sprintf("{type: %s, count: 20, %s: {rate: 1ms}}", name, name), want: always(want)}}
	}

	f5 := map[string]string{
		"afm": "f5:bigip:syslog", "apm": "f5:bigip:syslog", "audit": "f5:bigip:syslog", "dns": "f5:bigip:syslog",
		"irules": "f5:bigip:syslog", "asm": "f5:bigip:asm:syslog",
		"nginx-app-protect": "nginx:app:protect", "nginx-plus": "nginx:plus:access", "f5os": none,
	}
	products := map[string]sourceTypeCase{}
	var names []string
	for _, p := range f5catalog.AllProducts() {
		names = append(names, p.Name)
		products[p.Name] = sourceTypeCase{
			generator: fmt.Sprintf("{type: f5, count: 20, f5: {rate: 1ms, seed: 1, enabledProducts: [%s]}}", p.Name),
			want:      always(f5[p.Name]),
		}
	}
	require.ElementsMatch(t, slices.Collect(maps.Keys(f5)), names, "an F5 product without a sourcetype here")
	products["nginx-plus"] = sourceTypeCase{
		generator: "{type: f5, count: 200, f5: {rate: 1ms, seed: 1, enabledProducts: [nginx-plus]}}",
		want: func(line string) string {
			if nginxErrorLine.MatchString(line) {
				return "nginx:plus:error"
			}
			return "nginx:plus:access"
		},
		covers: []*regexp.Regexp{nginxErrorLine, regexp.MustCompile(` nginx: \S+ - - \[`)},
	}

	wel := map[string]sourceTypeCase{}
	for _, channel := range welcatalog.DefaultRegistry(welcatalog.RoleDC).Channels() {
		wel[strings.ReplaceAll(channel, "/", " ")] = sourceTypeCase{
			generator: fmt.Sprintf("{type: wel, count: 5, wel: {rate: 1ms, role: dc, channels: ['%s']}}", channel),
			want:      always("XmlWinEventLog"),
			covers:    []*regexp.Regexp{regexp.MustCompile("<Channel>" + regexp.QuoteMeta(channel) + "</Channel>")},
		}
	}

	return map[config.GeneratorType]map[string]sourceTypeCase{
		config.GeneratorTypeNop: nil, config.GeneratorTypeHostMetrics: nil, config.GeneratorTypeHardware: nil,
		config.GeneratorTypeTraces: nil, config.GeneratorTypeFlow: nil,
		config.GeneratorTypeJSON: {
			"default": {generator: "{type: json, count: 20, json: {rate: 1ms, type: default}}", want: always("_json")},
			"pii":     {generator: "{type: json, count: 20, json: {rate: 1ms, type: pii}}", want: always("_json")},
		},
		config.GeneratorTypePaloAlto:       simple("palo-alto", "pan:firewall"),
		config.GeneratorTypeApache:         simple("apache-common", "access_common"),
		config.GeneratorTypeApacheCombined: simple("apache-combined", "access_combined"),
		config.GeneratorTypeApacheError:    simple("apache-error", "apache_error"),
		config.GeneratorTypeNginx:          simple("nginx", "access_combined"),
		config.GeneratorTypePostgres:       simple("postgres", none),
		config.GeneratorTypeKubernetes:     simple("kubernetes", none),
		config.GeneratorTypeOkta:           simple("okta", "OktaIM2:log"),
		config.GeneratorTypeFIX:            simple("fix", none),
		config.GeneratorTypeF5:             products,
		config.GeneratorTypeWel:            wel,
		config.GeneratorTypeWinevt:         simple("winevt", "XmlWinEventLog"),
		config.GeneratorTypeFile: {
			"text": {generator: replay(file("text", "plain text", "key=value")), want: always(none)},
			"json": {generator: replay(file("json", `{"a":1}`, ` {"b":{"c":[2]}} `)), want: always("_json")},
			"mixed": {
				generator: replay(file("mixed", "text", `{"a":1}`, `{"a":1} trailing`, `{broken`, `[1,2]`, `42`, `"text"`, "null")),
				want: func(line string) string {
					if line == `{"a":1}` {
						return "_json"
					}
					return none
				},
			},
		},
	}
}

var generatorTypeConst = regexp.MustCompile(`(?m)^\tGeneratorType\w+ GeneratorType = "([^"]+)"`)

// TestHECSourceTypeOfEveryGenerator pins the sourcetype of each kind of log, from the
// config file to the request. A new generator type or F5 product fails it until it
// has an entry.
func TestHECSourceTypeOfEveryGenerator(t *testing.T) {
	cases := sourceTypeCases(t)
	src, err := os.ReadFile("../../internal/config/generator.go")
	require.NoError(t, err)
	var types []config.GeneratorType
	for _, m := range generatorTypeConst.FindAllStringSubmatch(string(src), -1) {
		types = append(types, config.GeneratorType(m[1]))
	}
	require.NotEmpty(t, types)
	require.ElementsMatch(t, types, slices.Collect(maps.Keys(cases)), "a generator without a sourcetype here")

	for typ, byName := range cases {
		for name, tc := range byName {
			t.Run(string(typ)+"/"+name, func(t *testing.T) {
				events := runToSplunk(t, tc.generator, "")
				for _, e := range events {
					require.Equal(t, tc.want(e.text), e.sourceType, e.text)
				}
				for _, pattern := range tc.covers {
					require.True(t, slices.ContainsFunc(events, func(e splunkEvent) bool { return pattern.MatchString(e.text) }), "no event matches %s", pattern)
				}
			})
		}
	}
}

// TestHECSourceTypeFromTheConfigWins pins that a sourcetype of the user replaces that
// of every event, _json included, which was the default once.
func TestHECSourceTypeFromTheConfigWins(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "lines")
	require.NoError(t, os.WriteFile(path, []byte("text\n{\"a\":1}\n"), 0o600))
	for _, generator := range []string{
		"{type: okta, count: 5, okta: {rate: 1ms}}",
		"{type: postgres, count: 5, postgres: {rate: 1ms}}",
		fmt.Sprintf("{type: filegen, filegen: {source: '%s', mode: replay, rate: 1ms}}", path),
	} {
		for _, want := range []string{"mine", "_json"} {
			for _, e := range runToSplunk(t, generator, ", sourceType: "+want) {
				require.Equal(t, want, e.sourceType, e.text)
			}
		}
	}
}

// TestHECSourceTypeOfParsedEvents pins that an event sent as an object is JSON to
// Splunk, whatever its line was. A line that is JSON itself keeps its sourcetype.
func TestHECSourceTypeOfParsedEvents(t *testing.T) {
	for generator, want := range map[string]string{
		"{type: nginx, count: 5, nginx: {rate: 1ms}}":               "_json",
		"{type: postgres, count: 5, postgres: {rate: 1ms}}":         "_json",
		"{type: json, count: 5, json: {rate: 1ms}}":                 "_json",
		"{type: okta, count: 5, okta: {rate: 1ms}}":                 "OktaIM2:log",
		"{type: palo-alto, count: 5, palo-alto: {rate: 1ms}}":       "pan:firewall", // has no parsed form
		"{type: fix, count: 5, fix: {rate: 1ms}}":                   none,
		"{type: apache-error, count: 5, apache-error: {rate: 1ms}}": "_json",
	} {
		for _, e := range runToSplunk(t, generator, ", eventFormat: parsed") {
			require.Equal(t, want, e.sourceType, e.text)
		}
	}
}

// TestHECSourceTypeThroughAFanOut pins that each of several outputs gets the
// sourcetype, and that an output other than HEC does not write it.
func TestHECSourceTypeThroughAFanOut(t *testing.T) {
	byEvent, fixed := newSplunkEvents(t), newSplunkEvents(t)
	path := filepath.Join(t.TempDir(), "out.log")
	origFile := configFile
	t.Cleanup(func() { configFile = origFile })
	configFile = writeConfig(t, fmt.Sprintf(`generators: [{type: okta, count: 5, okta: {rate: 1ms}}]
outputs:
  - %s
  - %s
  - {type: file, file: {path: '%s'}}
metrics: {port: %d}
`, byEvent.output(""), fixed.output(", sourceType: mine"), path, freePort(t)))
	runEnds(t)
	for _, e := range byEvent.got(t) {
		require.Equal(t, "OktaIM2:log", e.sourceType)
	}
	for _, e := range fixed.got(t) {
		require.Equal(t, "mine", e.sourceType)
	}
	written, err := os.ReadFile(path) // #nosec G304 -- test temp file
	require.NoError(t, err)
	require.Contains(t, string(written), "legacyEventType")
	require.NotContains(t, string(written), "OktaIM2")
}

// TestHECSourceTypeOfAPlugin pins that the records of a plugin get the sourcetype they
// name, and otherwise the default.
func TestHECSourceTypeOfAPlugin(t *testing.T) {
	for named, want := range map[string]string{"acme:pump": "acme:pump", "": none} {
		s := newSplunkEvents(t)
		r := pluginRun{
			plugin: producing(plugintest.Records{PerTick: 10, SourceType: named}), entry: "    rate: 1ms",
			source: "generator: {count: 20}", output: s.output(""),
		}
		c := r.command(t)
		require.NoError(t, c.wait(t), c.stderr.String())
		for _, e := range s.got(t) {
			require.Equal(t, want, e.sourceType, e.text)
		}
	}
}
