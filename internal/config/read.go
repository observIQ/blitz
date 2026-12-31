package config

import (
	"fmt"
	"io"
	"strings"

	"github.com/spf13/viper"
	"go.yaml.in/yaml/v3"
)

// ReadConfig reads a YAML config into v, in place of the one that v has.
//
// It leaves out settings without a value. Viper would take an empty section as the
// defaults of that section, and going through its keys in random order, put them over
// what a flag or an environment variable sets there. A value in place of a section is an
// error for the same reason: an override in the section could hide it.
func ReadConfig(v *viper.Viper, r io.Reader) error {
	data, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	settings := map[string]any{}
	if err := yaml.Unmarshal(data, &settings); err != nil {
		return fmt.Errorf("parse config: %w", err)
	}
	dropEmpty(settings)

	// Without the defaults and overrides that v has. It also ignores the case of a key.
	file := viper.New()
	if err := file.MergeConfigMap(settings); err != nil {
		return err
	}
	for _, o := range DefaultOverrides() {
		if err := checkSections(file, o.Field); err != nil {
			return err
		}
		for _, d := range deprecatedSections {
			if setting, found := strings.CutPrefix(o.Field, d.parent+"."+d.to+"."); found {
				if err := checkSections(file, d.parent+"."+d.from+"."+setting); err != nil {
					return err
				}
			}
		}
	}

	v.SetConfigType("yaml")
	if err := v.ReadConfig(strings.NewReader("")); err != nil {
		// Safety net: an empty config is valid.
		return err
	}
	return v.MergeConfigMap(settings)
}

// dropEmpty removes the settings without a value, at every level.
func dropEmpty[K comparable](settings map[K]any) {
	for key, value := range settings {
		switch value := value.(type) {
		case nil:
			delete(settings, key)
		case map[string]any:
			dropEmpty(value)
		case map[any]any: // one with a key that is not a string
			dropEmpty(value)
		}
	}
}

// checkSections returns an error if a section around field has a value of its own. The
// error leaves out the value, which can be a misplaced secret. It looks at every section,
// since one can be there without the section around it, as the key "environment.seed_config".
func checkSections(file *viper.Viper, field string) error {
	for i, c := range field {
		if c != '.' {
			continue
		}
		switch file.Get(field[:i]).(type) {
		case nil, map[string]any:
		default:
			return fmt.Errorf("%s has to be a section with settings such as %s", field[:i], field)
		}
	}
	return nil
}
