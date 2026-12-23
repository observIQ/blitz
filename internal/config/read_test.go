package config

import (
	"strings"
	"testing"

	"github.com/spf13/viper"
	"github.com/stretchr/testify/require"
)

// sectionYAML returns a config that has only the given section, with value in it.
func sectionYAML(section, value string) string {
	var b strings.Builder
	path := strings.Split(section, ".")
	for i, key := range path {
		b.WriteString(strings.Repeat("  ", i) + key + ":")
		if i < len(path)-1 {
			b.WriteString("\n")
		}
	}
	return b.String() + " " + value + "\n"
}

// sectionsOf returns the sections around a setting, from the outermost on.
func sectionsOf(field string) []string {
	var sections []string
	for i, c := range field {
		if c == '.' {
			sections = append(sections, field[:i])
		}
	}
	return sections
}

// TestAnEmptySectionKeepsOverrides covers a section whose settings are all commented out.
// Viper then took the section's defaults or the environment variable of a setting in it,
// depending on the order in which it went through a map.
func TestAnEmptySectionKeepsOverrides(t *testing.T) {
	for _, o := range DefaultOverrides() {
		t.Setenv(o.Env, "from the environment")
		for _, section := range sectionsOf(o.Field) {
			for _, empty := range []string{"", "{}"} {
				v := viper.New()
				SetDefaults(v)
				require.NoError(t, v.BindEnv(o.Field, o.Env))
				require.NoError(t, ReadConfig(v, strings.NewReader(sectionYAML(section, empty))))
				var got any = v.AllSettings()
				for key := range strings.SplitSeq(strings.ToLower(o.Field), ".") {
					settings, _ := got.(map[string]any)
					got = settings[key]
				}
				require.Equal(t, "from the environment", got, "%s with an empty %s", o.Field, section)
			}
		}
	}
}

// TestAnEmptySectionBesideAStrayKey has a key that is not a string, for which the YAML
// library returns another type of map.
func TestAnEmptySectionBesideAStrayKey(t *testing.T) {
	const yaml = "environment:\n  1: a\n  seed_config:\n  counts:\n    true: b\n    users:\n"
	v := viper.New()
	require.NoError(t, ReadConfig(v, strings.NewReader(yaml)))
	require.Equal(t, map[string]any{"environment": map[string]any{"1": "a", "counts": map[string]any{"true": "b"}}}, v.AllSettings())
	require.False(t, v.IsSet("environment.seed_config"))
	require.Equal(t, map[string]any{"1": "a", "counts": map[string]any{"true": "b"}}, v.Get("environment"))
}

// TestAValueInPlaceOfASection covers a setting written one level too high, such as
// "seed_config: 5". An override of a setting in the section must not hide it.
func TestAValueInPlaceOfASection(t *testing.T) {
	for _, o := range DefaultOverrides() {
		for _, section := range sectionsOf(o.Field) {
			for _, value := range []string{"5", "secret", "[a]"} {
				err := ReadConfig(viper.New(), strings.NewReader(sectionYAML(section, value)))
				require.ErrorContains(t, err, section+" has to be a section with settings such as "+section+".")
				require.NotContains(t, err.Error(), "secret")
				// Viper takes a key with dots as a path.
				require.ErrorContains(t, ReadConfig(viper.New(), strings.NewReader(section+": "+value)), section+" has to be")
			}
		}
	}
	for _, section := range []string{"generator.paloAlto", "output.otlpGrpc", "output.otlpGrpc.tls"} {
		err := ReadConfig(viper.New(), strings.NewReader(sectionYAML(section, "5")))
		require.ErrorContains(t, err, strings.ToLower(section)+" has to be a section", "a deprecated name")
	}
}

// TestAnEmptyMapInPlaceOfAnotherValue keeps an empty map from being taken for a setting
// that was left out.
func TestAnEmptyMapInPlaceOfAnotherValue(t *testing.T) {
	read := func(yaml string) *viper.Viper {
		v := viper.New()
		SetDefaults(v)
		require.NoError(t, ReadConfig(v, strings.NewReader(yaml)))
		return v
	}
	require.ErrorContains(t, ValidateExclusiveOutputConfig(read("outputs: {}\n"), nil), "outputs must be a list")
	require.ErrorContains(t, ValidateExclusiveGeneratorConfig(read("generators: {}\n"), nil), "generators must be a list")
	require.Error(t, read("generator: {json: {rate: {}}}\n").Unmarshal(NewConfig()))
}

// TestReadConfigReplaces keeps a reload from adding to the config that was read before.
func TestReadConfigReplaces(t *testing.T) {
	v := viper.New()
	require.NoError(t, ReadConfig(v, strings.NewReader("generator: {type: json}\nlogging: {level: debug}\n")))
	require.NoError(t, ReadConfig(v, strings.NewReader("generator: {type: nop}\n")))
	require.Equal(t, map[string]any{"generator": map[string]any{"type": "nop"}}, v.AllSettings())
	require.Error(t, ReadConfig(v, strings.NewReader("a: b: c")))
}
