package plugins

import (
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/observiq/blitz/internal/config"
	pluginv1 "github.com/observiq/blitz/proto/blitz/plugin/v1"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
)

const (
	add      = pluginv1.ContributionMode_CONTRIBUTION_MODE_ADD
	override = pluginv1.ContributionMode_CONTRIBUTION_MODE_OVERRIDE
	thing    = "type.googleapis.com/acme.v1.Thing"
	other    = "type.googleapis.com/acme.v1.Other"
)

func claim(surface string, mode pluginv1.ContributionMode, priority int32) *pluginv1.SurfaceClaim {
	return &pluginv1.SurfaceClaim{Surface: surface, Mode: mode, Priority: priority}
}

func provider(name string, claims ...*pluginv1.SurfaceClaim) *pluginv1.DescribeResponse {
	return &pluginv1.DescribeResponse{
		Name: name, InterfaceVersions: []uint32{1}, DatagenProvider: &pluginv1.DatagenProviderCapability{Claims: claims},
	}
}

// configured is a candidate whose plugin is started.
func configured(entry config.Plugin, desc *pluginv1.DescribeResponse) candidate {
	return candidate{config: entry, desc: desc, plugin: &Plugin{Config: entry}}
}

func named(name string, claims ...*pluginv1.SurfaceClaim) candidate {
	return configured(config.Plugin{Name: name}, provider(name, claims...))
}

func (c candidate) assigned(surfaces ...string) candidate {
	c.config.Datagen = surfaces
	return c
}

func (c candidate) ranked(priority int32) candidate {
	c.config.Priority = &priority
	return c
}

// summary writes surfaces down in a way that is easy to compare.
func summary(surfaces []Surface) []string {
	var out []string
	for _, s := range surfaces {
		line := s.Name
		if s.Override != nil {
			line += " override=" + s.Override.Config.Name
		}
		if s.Assigned {
			line += " assigned"
		}
		for _, p := range s.Add {
			line += " add=" + p.Config.Name
		}
		for _, p := range s.PassedOver {
			line += " not=" + p.Config.Name
		}
		out = append(out, line)
	}
	return out
}

func TestResolve(t *testing.T) {
	const surface = "naming.hostname"
	for name, tc := range map[string]struct {
		in   []candidate
		want []string
	}{
		"nothing": {nil, nil},
		"no provider": {
			[]candidate{configured(config.Plugin{Name: "a"}, effector("a"))}, nil,
		},
		"a priority allows the override": {
			[]candidate{named("a", claim(surface, override, 0)).ranked(0)},
			[]string{surface + " override=a"},
		},
		"an assignment allows it": {
			[]candidate{named("a", claim(surface, override, 0)).assigned(surface)},
			[]string{surface + " override=a assigned"},
		},
		"the highest priority wins": {
			[]candidate{named("a", claim(surface, override, 9)).ranked(-5), named("b", claim(surface, override, 0)).ranked(7), named("c", claim(surface, override, 8)).ranked(0)},
			[]string{surface + " override=b not=a not=c"},
		},
		"a tie below the winner does not matter": {
			[]candidate{named("a", claim(surface, override, 0)).ranked(1), named("b", claim(surface, override, 0)).ranked(1), named("c", claim(surface, override, 0)).ranked(2)},
			[]string{surface + " override=c not=a not=b"},
		},
		"a priority beats a plugin without permission": {
			[]candidate{named("a", claim(surface, override, 5)), named("b", claim(surface, override, 0)).ranked(-1)},
			[]string{surface + " override=b not=a"},
		},
		"an assignment beats every priority": {
			[]candidate{named("a", claim(surface, override, 0)).ranked(2147483647), named("b", claim(surface, override, 0)).ranked(-2147483648).assigned(surface)},
			[]string{surface + " override=b assigned not=a"},
		},
		"an assignment settles a tie": {
			[]candidate{named("a", claim(surface, override, 0)).ranked(1), named("b", claim(surface, override, 0)).ranked(1).assigned(surface, surface)},
			[]string{surface + " override=b assigned not=a"},
		},
		"any number can add": {
			[]candidate{named("b", claim("value.department", add, 1)), named("a", claim("value.department", add, 1))},
			[]string{"value.department add=b add=a"},
		},
		"adding and overriding go together": {
			[]candidate{named("a", claim("environment.users", add, 0)), named("b", claim("environment.users", override, 0)).ranked(0)},
			[]string{"environment.users override=b add=a"},
		},
		"the loser of an override can still add": {
			[]candidate{
				named("a", claim("environment.users", add, 0), claim("environment.users", override, 0)).ranked(0),
				named("b", claim("environment.users", add, 0), claim("environment.users", override, 0)).ranked(1),
			},
			[]string{"environment.users override=b add=a not=a"},
		},
		"without permission, a plugin that can do both adds": {
			[]candidate{
				named("a", claim("environment.users", override, 3), claim("environment.users", add, 0)),
				named("b", claim("environment.users", override, 3), claim("environment.users", add, 0)),
			},
			[]string{"environment.users add=a add=b not=a not=b"},
		},
		"surfaces are sorted and settled one by one": {
			[]candidate{
				named("a", claim("seed.users", override, 0), claim("identity.acme.v1.Pump", add, 0), claim("environment.domain", override, 0)).ranked(1).assigned("environment.domain"),
				named("b", claim("seed.users", override, 0), claim("environment.domain", override, 0)).ranked(2),
			},
			[]string{"environment.domain override=a assigned not=b", "identity.acme.v1.Pump add=a", "seed.users override=b not=a"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := resolve(tc.in, nil)
			require.NoError(t, err)
			require.Equal(t, tc.want, summary(got))
		})
	}
}

func TestResolveConflicts(t *testing.T) {
	const surface = "naming.hostname"
	for name, tc := range map[string]struct {
		in   []candidate
		want string
	}{
		"tie": {
			[]candidate{named("a", claim(surface, override, 0)).ranked(3), named("b", claim(surface, override, 0)).ranked(1), named("c", claim(surface, override, 0)).ranked(3)},
			`surface "naming.hostname": plugins "a" and "c" both override it with priority 3. ` +
				`List the surface under datagen: of one of them, or give them different priorities`,
		},
		"tie of three": {
			[]candidate{named("a", claim(surface, override, 1)).ranked(9), named("b", claim(surface, override, 9)).ranked(9), named("c", claim(surface, override, 2)).ranked(9)},
			`surface "naming.hostname": plugins "a", "b" and "c" all override it with priority 9. ` +
				`List the surface under datagen: of one of them, or give them different priorities`,
		},
		"no permission": {
			[]candidate{named("a", claim(surface, override, 2147483647))},
			`plugins[0] "a": it replaces "naming.hostname", which its entry does not allow. This allows it:
  - name: a
    datagen: [naming.hostname]`,
		},
		"no permission for several surfaces": {
			[]candidate{named("a", claim("seed.users", override, 0), claim("environment.domain", override, 0), claim("naming.hostname", override, 0)).assigned("naming.hostname")},
			`plugins[0] "a": it replaces "environment.domain" and "seed.users", which its entry does not allow. This allows it:
  - name: a
    datagen: [environment.domain, naming.hostname, seed.users]`,
		},
		"no permission for one that adds elsewhere": {
			[]candidate{named("a", claim("environment.users", add, 0), claim("environment.users", override, 0), claim(surface, override, 0))},
			`plugins[0] "a": it replaces "naming.hostname", which its entry does not allow. This allows it:
  - name: a
    datagen: [naming.hostname]`,
		},
		"several without permission": {
			[]candidate{named("a", claim(surface, override, 1)), named("b", claim(surface, override, 2))},
			`surface "naming.hostname": plugins "a" and "b" both replace it, which their entries do not allow. This allows it for one of them:
  - name: a
    datagen: [naming.hostname]`,
		},
		"one of the two without permission can add": {
			[]candidate{named("a", claim("environment.users", override, 1)), named("b", claim("environment.users", override, 2), claim("environment.users", add, 0))},
			`plugins[0] "a": it replaces "environment.users", which its entry does not allow. This allows it:
  - name: a
    datagen: [environment.users]`,
		},
		"two assignments": {
			[]candidate{named("a", claim(surface, override, 1)).assigned(surface), named("b", claim(surface, override, 2)).assigned(surface)},
			`surface "naming.hostname": it is listed under datagen: of plugins "a" and "b". Only one plugin can override it`,
		},
		"assignment without a claim": {
			[]candidate{named("a", claim("seed.users", override, 0)).assigned(surface, "seed.users"), named("b", claim(surface, override, 0)).ranked(1)},
			`plugins[0] "a": datagen: lists "naming.hostname", but the plugin does not offer to override it. It offers "seed.users"`,
		},
		"assignment of a surface that is only added to": {
			[]candidate{named("a", claim("value.department", add, 0)).assigned("value.department")},
			`plugins[0] "a": datagen: lists "value.department", but the plugin does not offer to override it. It offers none`,
		},
		"assignment without the capability": {
			[]candidate{configured(config.Plugin{Name: "a"}, effector("a")).assigned(surface)},
			`plugins[0] "a": datagen: lists "naming.hostname", but the plugin does not offer to override it. It offers none`,
		},
		"priority without an override": {
			[]candidate{named("a", claim("value.department", add, 0)).ranked(1)},
			`plugins[0] "a": it has a priority, but the plugin neither offers to override anything nor translates`,
		},
		"another name": {
			[]candidate{configured(config.Plugin{Name: "a"}, effector("b"))},
			`plugins[0] "a": the program calls itself "b". Use that as the name, and path if its file is called otherwise`,
		},
		"no name": {
			[]candidate{configured(config.Plugin{Name: "a"}, effector(""))},
			`plugins[0] "a": the program does not say what it is called`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			surfaces, err := resolve(tc.in, nil)
			require.EqualError(t, err, tc.want)
			require.Nil(t, surfaces)
		})
	}
}

// TestResolveWithASettingOfTheUser pins that a plugin does not replace a value that
// the user has set, whatever its entry allows.
func TestResolveWithASettingOfTheUser(t *testing.T) {
	set := map[string]string{"seed.users": "environment.seed_config.users", "seed.groups": "environment.seed_config.groups"}
	_, err := resolve([]candidate{named("a", claim("seed.users", override, 0), claim("seed.shared", override, 0)).ranked(1)}, set)
	require.EqualError(t, err, `surface "seed.users": plugin "a" overrides it, but environment.seed_config.users is set as well. Remove one of the two`)

	// Without permission, only that is the problem.
	_, err = resolve([]candidate{named("a", claim("seed.users", override, 0))}, set)
	require.ErrorContains(t, err, "does not allow")
	require.NotContains(t, err.Error(), "seed_config")
}

func TestResolveRefusesInvalidDeclarations(t *testing.T) {
	with := func(change func(*pluginv1.DescribeResponse)) *pluginv1.DescribeResponse {
		d := &pluginv1.DescribeResponse{Name: "a", InterfaceVersions: []uint32{1}}
		change(d)
		return d
	}
	urls := func(list ...string) *pluginv1.DescribeResponse {
		return with(func(d *pluginv1.DescribeResponse) { d.Producer = &pluginv1.ProducerCapability{TypeUrls: list} })
	}
	translate := func(list ...*pluginv1.Translation) *pluginv1.DescribeResponse {
		return with(func(d *pluginv1.DescribeResponse) {
			d.Translator = &pluginv1.TranslatorCapability{Translations: list}
		})
	}
	const form = ` is not a signal type: it has to be "type.googleapis.com/" and the full name of a message`
	for name, tc := range map[string]struct {
		desc *pluginv1.DescribeResponse
		want string
	}{
		"no capability":     {with(func(*pluginv1.DescribeResponse) {}), "it has no capability"},
		"empty producer":    {urls(), "the Producer capability lists no signal types"},
		"empty output":      {with(func(d *pluginv1.DescribeResponse) { d.Output = &pluginv1.OutputCapability{} }), "the Output capability lists no signal types"},
		"empty translator":  {translate(), "the Translator capability lists no translations"},
		"empty provider":    {provider("a"), "the DatagenProvider capability lists no surfaces"},
		"other prefix":      {urls("example.com/acme.v1.Thing"), `the Producer capability: "example.com/acme.v1.Thing"` + form},
		"no prefix":         {urls("acme.v1.Thing"), `"acme.v1.Thing"` + form},
		"no message":        {urls("type.googleapis.com/"), `"type.googleapis.com/"` + form},
		"path in a type":    {urls("type.googleapis.com/a/b.C"), `"type.googleapis.com/a/b.C"` + form},
		"empty type":        {urls(thing, ""), `""` + form},
		"output type":       {with(func(d *pluginv1.DescribeResponse) { d.Output = &pluginv1.OutputCapability{TypeUrls: []string{"x"}} }), `the Output capability: "x"` + form},
		"translation from":  {translate(&pluginv1.Translation{FromTypeUrl: "x", ToTypeUrl: thing}), `the Translator capability: "x"` + form},
		"translation to":    {translate(&pluginv1.Translation{FromTypeUrl: thing}), `the Translator capability: ""` + form},
		"translation same":  {translate(&pluginv1.Translation{FromTypeUrl: thing, ToTypeUrl: thing}), `it translates "` + thing + `" into itself`},
		"mode not set":      {provider("a", claim("seed.users", 0, 0)), `surface "seed.users": the mode is not set or not known (0)`},
		"unknown mode":      {provider("a", claim("seed.users", 7, 0)), `surface "seed.users": the mode is not set or not known (7)`},
		"no family":         {provider("a", claim("hostname", add, 0)), `Blitz has no surface "hostname"`},
		"unknown family":    {provider("a", claim("host.name", add, 0)), `Blitz has no surface "host.name"`},
		"no member":         {provider("a", claim("naming.", override, 0)), `Blitz has no surface "naming."`},
		"empty surface":     {provider("a", claim("", override, 0)), `Blitz has no surface ""`},
		"unknown value":     {provider("a", claim("value.badge", add, 0)), `Blitz has no surface "value.badge"`},
		"unknown name":      {provider("a", claim("naming.printer", override, 0)), `Blitz has no surface "naming.printer"`},
		"names of users":    {provider("a", claim("naming.username", override, 0)), `Blitz has no surface "naming.username"`},
		"profile":           {provider("a", claim("profile.login", add, 0)), `surface "profile.login": Blitz has no behavior profiles yet`},
		"derived field":     {provider("a", claim("environment.relationships", add, 0)), `surface "environment.relationships": Blitz derives it from the rest of the environment, so a plugin cannot change it`},
		"other identities":  {provider("a", claim("environment.extra_identities", add, 0)), `Blitz has no surface "environment.extra_identities"`},
		"odd member":        {provider("a", claim("value.a b", add, 0)), `Blitz has no surface "value.a b"`},
		"unknown seed":      {provider("a", claim("seed.dogs", override, 0)), `Blitz has no surface "seed.dogs"`},
		"unknown field":     {provider("a", claim("environment.dogs", add, 0)), `Blitz has no surface "environment.dogs"`},
		"bookkeeping field": {provider("a", claim("environment.schema_version", override, 0)), `Blitz has no surface "environment.schema_version"`},
		"trace":             {provider("a", claim("environment.trace_context", override, 0)), `Blitz has no surface "environment.trace_context"`},
		"identity form":     {provider("a", claim("identity.acme..Pump", add, 0)), `Blitz has no surface "identity.acme..Pump"`},
		"built-in identity": {provider("a", claim("identity.blitz.environment.v1.User", add, 0)), `Blitz has no surface "identity.blitz.environment.v1.User"`},
		"add a domain":      {provider("a", claim("environment.domain", add, 0)), `surface "environment.domain" holds one answer, so a plugin can only override it`},
		"add a name":        {provider("a", claim("naming.hostname", add, 0)), `surface "naming.hostname" holds one answer, so a plugin can only override it`},
		"add a seed":        {provider("a", claim("seed.users", add, 0)), `surface "seed.users" holds one answer, so a plugin can only override it`},
		"override identity": {provider("a", claim("identity.acme.v1.Pump", override, 0)), `surface "identity.acme.v1.Pump" has nothing built in, so a plugin can only add to it`},
		"claimed twice":     {provider("a", claim("value.title", add, 1), claim("value.title", add, 2)), `surface "value.title" is there twice with the same mode`},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := resolve([]candidate{configured(config.Plugin{Name: "a"}, tc.desc)}, nil)
			require.ErrorContains(t, err, `plugins[0] "a": `)
			require.ErrorContains(t, err, tc.want)
			require.NotContains(t, err.Error(), "\n", "one mistake is one line")
		})
	}
}

func TestResolveAcceptsEveryKindOfSurface(t *testing.T) {
	var claims []*pluginv1.SurfaceClaim
	for _, name := range []string{
		"seed.shared", "seed.systems", "seed.users", "seed.groups", "seed.services", "seed.applications", "seed.networks",
		"seed.domains", "seed.storage_systems", "seed.network_systems", "seed.machine_types", "seed.time",
		"seed.physical_locations", "seed.security", "seed.relationships", "seed.change_events",
		"naming.hostname", "environment.domain",
	} {
		claims = append(claims, claim(name, override, 0))
	}
	for _, name := range []string{
		"environment.networks", "environment.users", "environment.groups", "environment.systems",
		"environment.storage_systems", "environment.network_systems", "environment.object_stores",
		"environment.backup_appliances", "environment.hci_nodes", "environment.mainframes", "environment.edge_gateways",
		"value.first_name", "value.surname", "value.department", "value.title",
	} {
		claims = append(claims, claim(name, override, 0), claim(name, add, 0))
	}
	claims = append(claims, claim("identity.acme.medical.v1.InfusionPump", add, 0))
	d := provider("a", claims...)
	d.Producer = &pluginv1.ProducerCapability{TypeUrls: []string{thing}}
	d.Output = &pluginv1.OutputCapability{TypeUrls: []string{thing}}
	d.Translator = &pluginv1.TranslatorCapability{Translations: []*pluginv1.Translation{
		{FromTypeUrl: thing, ToTypeUrl: other}, {FromTypeUrl: other, ToTypeUrl: thing},
	}}
	got, err := resolve([]candidate{configured(config.Plugin{Name: "a"}, d).ranked(1)}, nil)
	require.NoError(t, err)
	require.Len(t, got, 34)
}

// TestResolveReportsEverythingInAFixedOrder puts all kinds of problems into one
// configuration, and shuffles whatever a plugin may answer in another order.
func TestResolveReportsEverythingInAFixedOrder(t *testing.T) {
	in := []candidate{
		configured(config.Plugin{Name: "a"}, provider("z",
			claim("seed.users", override, 1), claim("naming.hostname", override, 1), claim("nothing.here", add, 0), claim("seed.dogs", override, 0))).ranked(1),
		named("b", claim("seed.users", override, 1), claim("naming.hostname", override, 1)).ranked(1),
		named("c", claim("environment.domain", override, 1)).assigned("environment.domain"),
		named("d", claim("environment.domain", override, 1)).assigned("environment.domain", "seed.groups"),
		named("e", claim("seed.time", override, 1), claim("seed.security", override, 1), claim("seed.networks", override, 1)),
		named("f", claim("seed.networks", override, 1)),
	}
	in[1].desc.Producer = &pluginv1.ProducerCapability{TypeUrls: []string{"y", "x", thing}}
	in[2].desc.Translator = &pluginv1.TranslatorCapability{Translations: []*pluginv1.Translation{
		{FromTypeUrl: thing, ToTypeUrl: thing}, {FromTypeUrl: other, ToTypeUrl: other},
	}}
	want := strings.Join([]string{
		`plugins[0] "a": the program calls itself "z". Use that as the name, and path if its file is called otherwise`,
		`plugins[0] "a": Blitz has no surface "nothing.here"`,
		`plugins[0] "a": Blitz has no surface "seed.dogs"`,
		`plugins[1] "b": the Producer capability: "x" is not a signal type: it has to be "type.googleapis.com/" and the full name of a message`,
		`plugins[1] "b": the Producer capability: "y" is not a signal type: it has to be "type.googleapis.com/" and the full name of a message`,
		`plugins[2] "c": the Translator capability: it translates "type.googleapis.com/acme.v1.Other" into itself`,
		`plugins[2] "c": the Translator capability: it translates "type.googleapis.com/acme.v1.Thing" into itself`,
		`plugins[3] "d": datagen: lists "seed.groups", but the plugin does not offer to override it. It offers "environment.domain"`,
		"plugins[4] \"e\": it replaces \"seed.security\" and \"seed.time\", which its entry does not allow. This allows it:\n  - name: e\n    datagen: [seed.security, seed.time]",
		`surface "environment.domain": it is listed under datagen: of plugins "c" and "d". Only one plugin can override it`,
		`surface "naming.hostname": plugins "a" and "b" both override it with priority 1. List the surface under datagen: of one of them, or give them different priorities`,
		"surface \"seed.networks\": plugins \"e\" and \"f\" both replace it, which their entries do not allow. This allows it for one of them:\n  - name: e\n    datagen: [seed.networks]",
		`surface "seed.users": plugins "a" and "b" both override it with priority 1. List the surface under datagen: of one of them, or give them different priorities`,
	}, "\n")
	for range 50 {
		for i := range in {
			d := proto.CloneOf(in[i].desc)
			claims, urls := d.GetDatagenProvider().GetClaims(), d.GetProducer().GetTypeUrls()
			rand.Shuffle(len(claims), func(i, j int) { claims[i], claims[j] = claims[j], claims[i] })
			translations := d.GetTranslator().GetTranslations()
			rand.Shuffle(len(translations), func(i, j int) { translations[i], translations[j] = translations[j], translations[i] })
			rand.Shuffle(len(urls), func(i, j int) { urls[i], urls[j] = urls[j], urls[i] })
			in[i].desc = d
		}
		before := proto.CloneOf(in[0].desc)
		_, err := resolve(slices.Clone(in), nil)
		require.EqualError(t, err, want)
		require.True(t, proto.Equal(before, in[0].desc), "the description stays as it was")
	}
}

// TestResolveIgnoresTheOrderOfRepeatedClaims covers a mistake whose message could
// depend on which of the two claims counts for a tie.
func TestResolveIgnoresTheOrderOfRepeatedClaims(t *testing.T) {
	low, high := claim("seed.users", override, 1), claim("seed.users", override, 2)
	rival := named("b", claim("seed.users", override, 1)).ranked(1)
	_, one := resolve([]candidate{named("a", low, high).ranked(1), rival}, nil)
	_, two := resolve([]candidate{named("a", high, low).ranked(1), rival}, nil)
	require.ErrorContains(t, one, "is there twice")
	require.EqualError(t, two, one.Error())
}

// TestResolveWithAPluginThatDidNotStart pins that its assignments still count, so
// that one failure does not bring up conflicts that are none.
func TestResolveWithAPluginThatDidNotStart(t *testing.T) {
	missing := candidate{config: config.Plugin{Name: "a", Datagen: []string{"seed.users"}}}
	_, err := resolve([]candidate{missing, named("b", claim("seed.users", override, 0)), named("c", claim("seed.users", override, 0))}, nil)
	require.NoError(t, err)

	_, err = resolve([]candidate{missing, named("b", claim("seed.users", override, 0)).assigned("seed.users")}, nil)
	require.EqualError(t, err, `surface "seed.users": it is listed under datagen: of plugins "a" and "b". Only one plugin can override it`)
}

// TestPriorityOfATranslator pins that a priority is of use to one.
func TestPriorityOfATranslator(t *testing.T) {
	c := configured(config.Plugin{Name: "a"}, effector("a")).ranked(1)
	c.desc.Translator = &pluginv1.TranslatorCapability{Translations: []*pluginv1.Translation{
		{FromTypeUrl: "type.googleapis.com/acme.v1.Thing", ToTypeUrl: "type.googleapis.com/acme.v1.Other"},
	}}
	_, err := resolve([]candidate{c}, nil)
	require.NoError(t, err)
}
