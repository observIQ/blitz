package blitzplugin_test

import (
	"context"
	"testing"

	"github.com/observiq/blitz/internal/envwire"
	pluginv1 "github.com/observiq/blitz/proto/blitz/plugin/v1"
	"github.com/observiq/blitz/sdk/go/blitzplugin"
	"github.com/observiq/blitz/sdk/go/blitzplugin/plugintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
)

func produceNothing(context.Context, *blitzplugin.Tick, blitzplugin.Emit) error { return nil }

func deliverNothing(context.Context, *blitzplugin.Batch) error { return nil }

func translateNothing(context.Context, *blitzplugin.Batch, blitzplugin.Emit) error { return nil }

func contributeNothing(context.Context, *blitzplugin.ContributeRequest) (*blitzplugin.Contribution, error) {
	return &blitzplugin.Contribution{}, nil
}

func doNothing(context.Context) error { return nil }

const pump = "type.googleapis.com/acme.medical.v1.InfusionPump"

func complete() blitzplugin.Plugin {
	return blitzplugin.Plugin{
		Name:       "complete-1",
		Version:    "1.4.0",
		Producer:   &blitzplugin.Producer{Produces: []string{blitzplugin.Logs, pump}, Produce: produceNothing},
		Output:     &blitzplugin.Output{Delivers: []string{blitzplugin.Metrics}, Deliver: deliverNothing},
		Translator: &blitzplugin.Translator{Translates: []blitzplugin.Translation{{From: pump, To: blitzplugin.Logs}}, Translate: translateNothing},
		Effector:   &blitzplugin.Effector{Start: doNothing, Stop: doNothing},
		DatagenProvider: &blitzplugin.DatagenProvider{
			Contributes: []blitzplugin.Claim{blitzplugin.AddClaim("environment.users"), blitzplugin.OverrideClaim("naming.hostname")},
			Contribute:  contributeNothing,
		},
	}
}

func TestDescribe(t *testing.T) {
	plugin := complete()
	host := plugintest.New(t, plugin)
	plugin.Producer.Produces[0] = "changed afterwards"
	got, err := host.Client.Describe(t.Context(), &pluginv1.DescribeRequest{})
	require.NoError(t, err)
	want := &pluginv1.DescribeResponse{
		InterfaceVersions: []uint32{1},
		Name:              "complete-1",
		Version:           "1.4.0",
		Producer:          &pluginv1.ProducerCapability{TypeUrls: []string{blitzplugin.Logs, pump}},
		Output:            &pluginv1.OutputCapability{TypeUrls: []string{blitzplugin.Metrics}},
		Translator:        &pluginv1.TranslatorCapability{Translations: []*pluginv1.Translation{{FromTypeUrl: pump, ToTypeUrl: blitzplugin.Logs}}},
		Effector:          &pluginv1.EffectorCapability{},
		DatagenProvider: &pluginv1.DatagenProviderCapability{Claims: []*pluginv1.SurfaceClaim{
			{Surface: "environment.users", Mode: blitzplugin.ModeAdd},
			{Surface: "naming.hostname", Mode: blitzplugin.ModeOverride},
		}},
	}
	assert.Truef(t, proto.Equal(want, got), "%v", got)
}

func TestDescribeOnlyWhatIsDeclared(t *testing.T) {
	host := plugintest.New(t, blitzplugin.Plugin{Name: "a", Effector: &blitzplugin.Effector{Start: doNothing, Stop: doNothing}})
	got, err := host.Client.Describe(t.Context(), &pluginv1.DescribeRequest{})
	require.NoError(t, err)
	want := &pluginv1.DescribeResponse{InterfaceVersions: []uint32{1}, Name: "a", Effector: &pluginv1.EffectorCapability{}}
	assert.Truef(t, proto.Equal(want, got), "%v", got)
}

func TestWrongDeclarations(t *testing.T) {
	claim := func(claims ...blitzplugin.Claim) func(*blitzplugin.Plugin) {
		return func(p *blitzplugin.Plugin) { p.DatagenProvider.Contributes = claims }
	}
	for _, test := range []struct {
		message string
		change  func(*blitzplugin.Plugin)
	}{
		{"no capability", func(p *blitzplugin.Plugin) { *p = blitzplugin.Plugin{Name: "a"} }},
		{`"Door_Badges"`, func(p *blitzplugin.Plugin) { p.Name = "Door_Badges" }},
		{`""`, func(p *blitzplugin.Plugin) { p.Name = "" }},
		{"Version", func(p *blitzplugin.Plugin) { p.Version = "\xff" }},
		{"Producer.Produces is empty", func(p *blitzplugin.Plugin) { p.Producer.Produces = nil }},
		{"Producer.Produce is not set", func(p *blitzplugin.Plugin) { p.Producer.Produce = nil }},
		{"Output.Delivers is empty", func(p *blitzplugin.Plugin) { p.Output.Delivers = nil }},
		{"Output.Deliver is not set", func(p *blitzplugin.Plugin) { p.Output.Deliver = nil }},
		{"Translator.Translates is empty", func(p *blitzplugin.Plugin) { p.Translator.Translates = nil }},
		{"Translator.Translate is not set", func(p *blitzplugin.Plugin) { p.Translator.Translate = nil }},
		{"Effector.Start is not set", func(p *blitzplugin.Plugin) { p.Effector.Start = nil }},
		{"Effector.Stop is not set", func(p *blitzplugin.Plugin) { p.Effector.Stop = nil }},
		{"DatagenProvider.Contributes is empty", claim()},
		{"DatagenProvider.Contribute is not set", func(p *blitzplugin.Plugin) { p.DatagenProvider.Contribute = nil }},
		{`"acme.v1.Pump" is not a type URL`, func(p *blitzplugin.Plugin) { p.Producer.Produces[1] = "acme.v1.Pump" }},
		{"not a type URL", func(p *blitzplugin.Plugin) { p.Producer.Produces[1] = "type.googleapis.com/" }},
		{"not a type URL", func(p *blitzplugin.Plugin) { p.Producer.Produces[1] = "type.googleapis.com/acme..Pump" }},
		{"not a type URL", func(p *blitzplugin.Plugin) { p.Output.Delivers[0] = "example.com/acme.v1.Pump" }},
		{"not a type URL", func(p *blitzplugin.Plugin) { p.Translator.Translates[0].From = "" }},
		{"not a type URL", func(p *blitzplugin.Plugin) { p.Translator.Translates[0].To = "x" }},
		{"on both sides", func(p *blitzplugin.Plugin) { p.Translator.Translates[0].To = pump }},
		{`"hostname" is not a surface`, claim(blitzplugin.AddClaim("hostname"))},
		{"not a surface", claim(blitzplugin.AddClaim("value."))},
		{"not a surface", claim(blitzplugin.AddClaim("profile.load"))},
		{"not a surface", claim(blitzplugin.AddClaim("host.name"))},
		{"mode", claim(blitzplugin.Claim{Surface: "value.department"})},
		{"mode", claim(blitzplugin.Claim{Surface: "value.department", Mode: 7})},
		{"can only be overridden", claim(blitzplugin.AddClaim("naming.hostname"))},
		{"can only be overridden", claim(blitzplugin.AddClaim("seed.users"))},
		{"can only be overridden", claim(blitzplugin.AddClaim("environment.domain"))},
		{"can only be added to", claim(blitzplugin.OverrideClaim("identity.acme.v1.Pump"))},
	} {
		plugin := complete()
		test.change(&plugin)
		_, err := blitzplugin.NewService(plugin)
		assert.ErrorContains(t, err, test.message)
	}
}

func TestAllWrongDeclarationsAreReported(t *testing.T) {
	plugin := complete()
	plugin.Name, plugin.Output.Deliver = "", nil
	_, err := blitzplugin.NewService(plugin)
	assert.ErrorContains(t, err, "Name")
	assert.ErrorContains(t, err, "Output.Deliver")
}

// The SDK cannot import the constant, because that would link the environment
// generator into every plugin.
func TestSchemaVersionIsTheOneBlitzWrites(t *testing.T) {
	host := plugintest.New(t, complete())
	host.Context.Environment.SchemaVersion = envwire.SchemaVersion
	assert.NoError(t, host.Initialize(nil))
}
