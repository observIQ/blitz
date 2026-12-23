package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/observiq/blitz/sdk/go/blitzplugin"
	"github.com/observiq/blitz/sdk/go/blitzplugin/plugintest"
	"github.com/stretchr/testify/require"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

// allowed is everything that a record or an MQTT message may say, as "path = value". A
// value that is not here fails the test, whatever it is about. So before you extend it,
// make sure that the value is about the equipment and not about a person.
var allowed = regexp.MustCompile(`^(` + strings.Join([]string{
	// Records: where they come from, and which device they are about.
	`resource\.attributes\.host\.name\.stringValue = <id>`,
	`resource\.attributes\.telemetry\.source\.stringValue = medical-devices`,
	`<item>\.attributes\.device\.id\.stringValue = <id>`,
	`<item>\.attributes\.device\.manufacturer\.stringValue = Example Medical Devices`,
	`<item>\.attributes\.device\.model\.name\.stringValue = <model>`,
	`<item>\.attributes\.hw\.firmware_version\.stringValue = <version>`,
	`<item>\.attributes\.mdc\.device\.type\.stringValue = <type>`,
	`<item>\.attributes\.mdc\.device\.code\.intValue = <typecode>`,
	`<item>\.timeUnixNano = 17053[0-9]{14}`,
	// Metrics.
	`scopeMetrics\.metrics\.name = (medical_device\.connected|medical_device\.self_test\.passed|medical_device\.calibration\.due|hw\.battery\.charge|hw\.temperature)`,
	`scopeMetrics\.metrics\.unit = (1|Cel)`,
	`scopeMetrics\.metrics\.description = (1 if the device is connected, 0 when it disconnects\.|Remaining fraction of battery charge\.|Temperature inside of the case\.|1 if the last self-test passed\.|1 if the device has to be calibrated\.)`,
	`scopeMetrics\.metrics\.gauge\.dataPoints\.attributes\.hw\.id\.stringValue = (battery|case)`,
	`scopeMetrics\.metrics\.gauge\.dataPoints\.asInt = [01]`,
	`scopeMetrics\.metrics\.gauge\.dataPoints\.asDouble = [0-9]{1,2}(\.[0-9]{1,2})?`,
	// Logs.
	`scopeLogs\.logRecords\.severityText = <severity>`,
	`scopeLogs\.logRecords\.attributes\.log\.record\.original\.stringValue = <text>`,
	`<body>\.message\.stringValue = <text>`,
	`<body>\.medical_device\.event\.stringValue = <event>`,
	`<body>\.mdc\.event\.stringValue = <term>`,
	`<body>\.mdc\.event\.code\.intValue = <termcode>`,
	`<body>\.mdc\.event\.phase\.stringValue = <phase>`,
	`<body>\.mdc\.alarm\.state\.stringValue = <state>`,
	`<body>\.mdc\.alarm\.priority\.stringValue = P[MH]`,
	`<body>\.mdc\.alert\.type\.stringValue = ST`,
	// MQTT.
	`topic = medical-devices/<id>/(state|event)`,
	`time = 2024-01-1[5-9]T[0-9:]{8}Z`,
	`device\.id = <id>`,
	`device\.type\.name = <type>`,
	`device\.type\.code = <typecode>`,
	`device\.manufacturer = Example Medical Devices`,
	`device\.model = <model>`,
	`device\.firmware = <version>`,
	`status = (operating|disconnected)`,
	`power = (onMains|onBattery|chargingFull)`,
	`battery_percent = [0-9]{1,3}`,
	`temperature_celsius = [0-9]{2}(\.[0-9])?`,
	`(self_test_passed|calibration_due) = (true|false)`,
	`(alarms|term)\.name = <term>`,
	`(alarms|term)\.code = <termcode>`,
	`event = <event>`,
	`text = <text>`,
	`severity = <severity>`,
	`phase = <phase>`,
	`state = <state>`,
	`priority = P[MH]`,
}, "|") + `)$`)

func init() {
	expand := strings.NewReplacer(
		`<item>\.attributes`, `(<body>|scopeMetrics\.metrics\.gauge\.dataPoints\.attributes)`,
		"<item>", `(scopeLogs\.logRecords|scopeMetrics\.metrics\.gauge\.dataPoints)`,
		"<text>", `<id> (connected|disconnected|self-test passed|self-test failed|calibration due|calibrated|alarm (start|end): (occlusion|sensor disconnected|low battery))`,
		"<model>", `(Example Infusion Pump|Example Syringe Pump|Example Pulse Oximeter)`,
		"<version>", `[0-9]\.[0-9]\.[0-9]`,
		"<type>", `(MDC_DEV_PUMP_INFUS_MDS|MDC_DEV_PUMP_INFUS_SYRINGE_MDS|MDC_DEV_ANALY_SAT_O2_MDS)`,
		"<typecode>", `(69985|70053|69641)`,
		"<severity>", `(INFO|WARN|ERROR)`,
		"<event>", `(connected|disconnected|self_test|calibration_due|calibrated|alarm)`,
		"<term>", `(MDC_EVT_FLUID_LINE_OCCL|MDC_EVT_BATT_LO|MDC_EVT_SENSOR_DISCONN|MDC_EVT_STAT_CONN|MDC_EVT_STAT_DISCONN|MDC_EVT_ADVIS_CALIB_REQD)`,
		"<termcode>", `(196940|196802|196916|202860|202864|203270)`,
		"<phase>", `(start|end)`,
		"<state>", `(active|inactive)`,
	)
	pattern := expand.Replace(allowed.String())
	pattern = strings.ReplaceAll(pattern, "<body>", `scopeLogs\.logRecords\.body\.kvlistValue\.values`)
	allowed = regexp.MustCompile(strings.ReplaceAll(pattern, "<id>", `(infusion-pump|syringe-pump|pulse-oximeter)-0[0-9]{2}`))
}

// said lists everything in a JSON document as "path = value". An OTLP attribute has its
// key in the path.
func said(path string, value any) (all []string) {
	below := func(name string) string { return strings.TrimPrefix(path+"."+name, ".") }
	switch value := value.(type) {
	case map[string]any:
		if key, ok := value["key"].(string); ok && len(value) == 2 {
			return said(below(key), value["value"])
		}
		for name, one := range value {
			all = append(all, said(below(name), one)...)
		}
	case []any:
		for _, one := range value {
			all = append(all, said(path, one)...)
		}
	case json.Number:
		return []string{path + " = " + value.String()}
	case bool:
		return []string{path + " = " + strconv.FormatBool(value)}
	case string:
		return []string{path + " = " + value}
	default:
		return []string{path + " = null"}
	}
	return all
}

// requireAllowed checks a JSON document. Most values come again and again, and known has
// those that were already checked.
func requireAllowed(t *testing.T, known map[string]bool, document []byte) {
	t.Helper()
	var content any
	decoder := json.NewDecoder(strings.NewReader(string(document)))
	decoder.UseNumber()
	require.NoError(t, decoder.Decode(&content))
	for _, one := range said("", content) {
		if !known[one] {
			require.Regexp(t, allowed, one)
			known[one] = true
		}
	}
}

// textOf returns the raw line of a log.
func textOf(log *logspb.LogRecord) string {
	return log.GetAttributes()[0].GetValue().GetStringValue()
}

func logsOf(t *testing.T, records []*blitzplugin.Record) (logs []*logspb.LogRecord) {
	t.Helper()
	for _, record := range records {
		if record.GetPayload().GetTypeUrl() == blitzplugin.Logs {
			log, err := blitzplugin.Unpack[*logspb.ResourceLogs](record)
			require.NoError(t, err)
			logs = append(logs, log.GetScopeLogs()[0].GetLogRecords()[0])
		}
	}
	return logs
}

// TestOnlyTheEquipment checks each value in two simulated days of records and MQTT
// messages. It does not look for words that must not be there, since nobody can list
// them all.
func TestOnlyTheEquipment(t *testing.T) {
	const devices, length = 30, 2 * 24 * 60 / 5
	host := plugintest.New(t, plugin())
	require.NoError(t, host.Initialize(map[string]any{"devices": devices, "step": "5m"}))
	f := newFleet(host.Seed, devices, 5*time.Minute)
	records, sent, known := 0, 0, map[string]bool{}
	for i := range uint64(length) {
		produced, err := host.Produce(i)
		require.NoError(t, err)
		for _, record := range produced {
			var message proto.Message
			if record.GetPayload().GetTypeUrl() == blitzplugin.Logs {
				message, err = blitzplugin.Unpack[*logspb.ResourceLogs](record)
			} else {
				message, err = blitzplugin.Unpack[*metricspb.ResourceMetrics](record)
			}
			require.NoError(t, err)
			document, err := protojson.Marshal(message)
			require.NoError(t, err)
			requireAllowed(t, known, document)
			records++
		}
		reports, err := f.tick(t.Context(), i)
		require.NoError(t, err)
		for _, m := range messages("medical-devices", plugintest.Epoch, reports) {
			requireAllowed(t, known, m.payload)
			require.Regexp(t, allowed, "topic = "+m.topic)
			sent++
		}
	}
	require.Greater(t, records, devices*length)
	require.Greater(t, sent, devices*length/2)

	for _, rare := range []string{"term.name = MDC_EVT_SENSOR_DISCONN", "event = calibrated", "status = disconnected"} {
		require.True(t, known[rare], rare)
	}

	// The check itself has to notice what is new.
	for _, document := range []string{
		`{"patient": ""}`, `{"device": {"id": "infusion-pump-001", "bed": "4"}}`, `{"text": "infusion-pump-001 connected to bed 4"}`,
		`{"resource": {"attributes": [{"key": "heart_rate", "value": {"intValue": "72"}}]}}`, `{"time": null}`,
	} {
		var content any
		require.NoError(t, json.Unmarshal([]byte(document), &content))
		wrong := false
		for _, one := range said("", content) {
			wrong = wrong || !allowed.MatchString(one)
		}
		require.True(t, wrong, document)
	}
}

// The first tick, as records.
func TestRecords(t *testing.T) {
	host := plugintest.New(t, plugin())
	require.NoError(t, host.Initialize(map[string]any{"devices": 1}))
	records, err := host.Produce(0)
	require.NoError(t, err)
	names := map[string]*metricspb.NumberDataPoint{}
	for _, record := range records {
		if metrics, err := blitzplugin.Unpack[*metricspb.ResourceMetrics](record); err == nil {
			metric := metrics.GetScopeMetrics()[0].GetMetrics()[0]
			names[metric.GetName()] = metric.GetGauge().GetDataPoints()[0]
			require.EqualValues(t, plugintest.Epoch.UnixNano(), names[metric.GetName()].GetTimeUnixNano())
		}
	}
	require.Len(t, names, 5)
	require.EqualValues(t, 1, names["medical_device.connected"].GetAsInt())
	state := newFleet(host.Seed, 1, time.Minute)
	reports, err := state.tick(t.Context(), 0)
	require.NoError(t, err)
	require.InDelta(t, float64(reports[0].state.battery)/100, names["hw.battery.charge"].GetAsDouble(), 0)
	require.InDelta(t, reports[0].state.temperature, names["hw.temperature"].GetAsDouble(), 0)
	require.EqualValues(t, number(reports[0].state.selfTestPassed), names["medical_device.self_test.passed"].GetAsInt())
	require.EqualValues(t, 0, names["medical_device.calibration.due"].GetAsInt())

	logs := logsOf(t, records)
	require.Len(t, logs, 2)
	require.Equal(t, "infusion-pump-001 connected", textOf(logs[0]))
	require.Equal(t, "INFO", logs[0].GetSeverityText())
	require.Contains(t, protojson.Format(logs[0]), "MDC_EVT_STAT_CONN")
}

// A tick that Blitz cuts off, or whose records it does not take, is an error and not a
// reason to stop.
func TestFailingEmit(t *testing.T) {
	m := &medicalDevices{fleet: newFleet(1, 1, time.Minute)}
	for left := range 7 { // 5 metrics and 2 logs
		m.fleet = newFleet(1, 1, time.Minute)
		err := m.produce(t.Context(), &blitzplugin.Tick{Time: plugintest.Epoch}, func(_ *blitzplugin.Record, err error) error {
			require.NoError(t, err)
			if left--; left < 0 {
				return os.ErrDeadlineExceeded
			}
			return nil
		})
		require.ErrorIs(t, err, os.ErrDeadlineExceeded)
	}
	require.ErrorIs(t, m.produce(&expiring{Context: t.Context()}, &blitzplugin.Tick{Index: 5}, nil), context.DeadlineExceeded)
}

func TestConfiguration(t *testing.T) {
	file := func(content string) string {
		path := filepath.Join(t.TempDir(), "file")
		require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
		return path
	}
	const url = "mqtts://broker.example.com"
	mqtt := func(more ...any) map[string]any {
		config := map[string]any{"url": url}
		for i := 0; i < len(more); i += 2 {
			config[more[i].(string)] = more[i+1]
		}
		return map[string]any{"mqtt": config}
	}
	for name, test := range map[string]struct {
		config map[string]any
		want   string
	}{
		"unknown setting":   {map[string]any{"device": 3}, `unknown field "device"`},
		"no devices":        {map[string]any{"devices": 0}, "devices has to be from 1 to 10000, not 0"},
		"too many":          {map[string]any{"devices": 10001}, "not 10001"},
		"step without unit": {map[string]any{"step": "60"}, `step has to be a duration from 1s to 1h, such as 1m, and not "60"`},
		"step too short":    {map[string]any{"step": "10ms"}, "step has to be"},
		"step too long":     {map[string]any{"step": "61m"}, "step has to be"},
		"no url":            {map[string]any{"mqtt": map[string]any{}}, "mqtt.url has to be a URL such as"},
		"other scheme":      {mqtt("url", "https://broker.example.com"), "mqtt.url has to be"},
		"malformed url":     {mqtt("url", "mqtt://blitz:hunter2@broker example"), "mqtt.url has to be"},
		"password in url":   {mqtt("url", "mqtts://blitz:hunter2@broker.example.com"), "mqtt.url must not have a user or password"},
		"path in url":       {mqtt("url", url+"/hunter2"), "mqtt.url must end after the port"},
		"wildcard":          {mqtt("topic", "a/#"), "mqtt.topic must not have the wildcards"},
		"password":          {mqtt("password", "hunter2"), `unknown field "password"`},
		"no password file":  {mqtt("password_file", "/does/not/exist"), "mqtt.password_file: open /does/not/exist"},
		"no ca file":        {mqtt("ca_file", "/does/not/exist"), "mqtt.ca_file: open /does/not/exist"},
		"empty ca file":     {mqtt("ca_file", file("hunter2")), "mqtt.ca_file has no certificate in PEM format"},
		"ca without tls":    {mqtt("url", "mqtt://broker", "ca_file", file("")), "mqtt.ca_file needs an mqtts URL"},
	} {
		t.Run(name, func(t *testing.T) {
			err := plugintest.New(t, plugin()).Initialize(test.config)
			require.Equal(t, codes.InvalidArgument, status.Code(err))
			require.ErrorContains(t, err, test.want)
			require.NotContains(t, err.Error(), "hunter2")
		})
	}

	c := mqttConfig{URL: "mqtts://broker.example.com", PasswordFile: file("hunter2\n")}
	require.NoError(t, c.check())
	require.Equal(t, "mqtts://broker.example.com:8883", c.server.String())
	require.Equal(t, "hunter2", string(c.password))
	require.Equal(t, "medical-devices", c.Topic)
	c = mqttConfig{URL: "mqtt://[2001:db8::1]"}
	require.NoError(t, c.check())
	require.Equal(t, "[2001:db8::1]:1883", c.server.Host)
}

// Without a broker, the plugin is only a Producer.
func TestWithoutBroker(t *testing.T) {
	host := plugintest.New(t, plugin())
	require.NoError(t, host.Initialize(nil))
	require.NoError(t, host.Start())
	records, err := host.Produce(0)
	require.NoError(t, err)
	require.Greater(t, len(records), 100, "20 devices without a setting")
	require.NoError(t, host.Stop())
}

// The README names every attribute of the metrics, and shows a log as it is.
func TestWhatTheReadmeSaysItSends(t *testing.T) {
	guide, err := os.ReadFile("README.md")
	require.NoError(t, err)
	example := regexp.MustCompile("(?s)```json\n(.*?)```").FindSubmatch(guide)
	require.NotNil(t, example)

	host := plugintest.New(t, plugin())
	require.NoError(t, host.Initialize(map[string]any{"devices": 1}))
	found := false
	for i := uint64(0); i < 24*60 && !found; i++ {
		records, err := host.Produce(i)
		require.NoError(t, err)
		for _, record := range records {
			metrics, err := blitzplugin.Unpack[*metricspb.ResourceMetrics](record)
			if err != nil {
				continue
			}
			for _, attribute := range metrics.GetScopeMetrics()[0].GetMetrics()[0].GetGauge().GetDataPoints()[0].GetAttributes() {
				require.True(t, strings.Contains(string(guide), "`"+attribute.GetKey()+"`"), attribute.GetKey())
			}
		}
		for _, log := range logsOf(t, records) {
			if textOf(log) != "infusion-pump-001 alarm start: occlusion" {
				continue
			}
			body := map[string]any{}
			for _, field := range log.GetBody().GetKvlistValue().GetValues() {
				body[field.GetKey()] = field.GetValue().GetStringValue()
				if code, isCode := field.GetValue().GetValue().(*commonpb.AnyValue_IntValue); isCode {
					body[field.GetKey()] = code.IntValue
				}
			}
			sent, err := json.Marshal(body)
			require.NoError(t, err)
			require.JSONEq(t, string(example[1]), string(sent))
			found = true
		}
	}
	require.True(t, found, "no occlusion in a day")
}

// TestDataNote pins the sentence that says what the plugin does not do.
func TestDataNote(t *testing.T) {
	const note = "only synthetic device-operational telemetry, no patient or physiological data."
	for _, name := range []string{"README.md", "main.go"} {
		text, err := os.ReadFile(name)
		require.NoError(t, err)
		require.Contains(t, strings.Join(strings.Fields(strings.ReplaceAll(string(text), "//", "")), " "), note, name)
	}
}
