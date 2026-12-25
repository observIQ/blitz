package config

import (
	"fmt"
	"reflect"
	"regexp"
	"strings"

	"google.golang.org/protobuf/proto"
)

// loadSetting matches the settings that can change while Blitz runs.
var loadSetting = regexp.MustCompile(`^(generator|generators\[\d+\])\.[^.]+\.(workers|rate)$|^(output|outputs\[\d+\])\.hec\.(workers|batchSize)$`)

// NeedRestart returns the paths of the settings that differ between c and other and that
// a running Blitz cannot take over. It never returns values, since those can be
// credentials.
func (c *Config) NeedRestart(other *Config) []string {
	var paths []string
	differing("", reflect.ValueOf(*c), reflect.ValueOf(*other), func(path string) {
		if !loadSetting.MatchString(path) {
			paths = append(paths, path)
		}
	})
	return paths
}

func differing(path string, a, b reflect.Value, report func(path string)) {
	if settings, ok := a.Interface().(PluginSettings); ok {
		if !proto.Equal(settings.values, b.Interface().(PluginSettings).values) {
			report(path)
		}
		return
	}
	switch {
	case a.Kind() == reflect.Struct:
		for i := range a.NumField() {
			field := a.Type().Field(i)
			if !field.IsExported() { // Not a setting.
				continue
			}
			key, _, _ := strings.Cut(field.Tag.Get("yaml"), ",")
			switch key {
			case "": // An embedded struct, which viper knows by its name.
				key = strings.ToLower(field.Name)
			case "-":
				key = "config" // The settings of a plugin.
			}
			at := strings.TrimPrefix(path+"."+key, ".")
			differing(at, a.Field(i), b.Field(i), report)
		}
	case a.Kind() == reflect.Slice && a.Len() == 0 && b.Len() == 0:
	case a.Kind() == reflect.Slice && a.Len() == b.Len() && a.Type().Elem().Kind() == reflect.Struct:
		for i := range a.Len() {
			differing(fmt.Sprintf("%s[%d]", path, i), a.Index(i), b.Index(i), report)
		}
	case !reflect.DeepEqual(a.Interface(), b.Interface()):
		report(path)
	}
}
