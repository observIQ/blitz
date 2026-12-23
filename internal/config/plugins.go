package config

import (
	"errors"
	"fmt"
	"maps"
	"math"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/spf13/viper"
	"go.yaml.in/yaml/v3"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
)

// Plugin is one entry of the plugins: list. Blitz runs the programs listed there
// and no others. docs/plugins.md describes the keys.
type Plugin struct {
	// Name is the name the plugin gives itself, and without Path also the name of
	// its file.
	Name string `yaml:"name"`
	// Path is the absolute path of the program. Empty means that Blitz looks for
	// Name in the plugin directories.
	Path string `yaml:"path,omitempty"`
	// Args are the program's arguments.
	Args []string `yaml:"args,omitempty"`
	// Seed is the plugin's seed. Nil or negative derives one from the shared seed
	// of the environment.
	Seed *int64 `yaml:"seed,omitempty"`
	// Rate is the time between requests for records, if the plugin makes any. Nil
	// is one second, as for a generator.
	Rate *time.Duration `yaml:"rate,omitempty"`
	// Priority allows the plugin every override that it claims, and ranks it among the
	// others for those and for its translations.
	Priority *int32 `yaml:"priority,omitempty"`
	// Datagen lists the datagen surfaces that this plugin may override, whatever the
	// priorities say.
	Datagen []string `yaml:"datagen,omitempty"`
	// Settings is the config: key, which belongs to the plugin.
	Settings PluginSettings `yaml:"-"`
}

// PluginSettings is a plugin's own configuration. It can hold credentials, so the
// values are in an unexported field, where printing or logging a Config does not
// reach them.
type PluginSettings struct {
	values *structpb.Struct
}

// NewPluginSettings returns settings that hold a copy of values.
func NewPluginSettings(values *structpb.Struct) PluginSettings {
	return PluginSettings{values: proto.CloneOf(values)}
}

// Struct returns a copy of the settings, or nil when the entry has none.
func (s PluginSettings) Struct() *structpb.Struct { return proto.CloneOf(s.values) }

// ApplyPlugins decodes the plugins: list of raw, the YAML that v has read, into
// cfg. v itself is of no use for that, because it lower-cases every key, the
// plugin's own included. Call it after v.Unmarshal(cfg).
//
// Errors name the key and never the value, which can be a credential.
func ApplyPlugins(v *viper.Viper, raw []byte, cfg *Config) error {
	const key = "plugins"
	cfg.Plugins = nil
	found := v.Get(key) // Also sees BLITZ_PLUGINS, which cannot hold a list.
	if found == nil {
		return nil
	}
	if _, ok := found.([]any); !ok {
		return errors.New("plugins must be a list of plugins, and only the configuration file can hold it")
	}
	// v has already refused YAML that is broken, refers to itself, or grows without
	// bounds when its aliases are followed.
	var document yaml.Node
	if err := yaml.Unmarshal(raw, &document); err != nil {
		return fmt.Errorf("parse plugins: %w", err) // Safety net, see above.
	}
	root, err := foldedKeys(&document)
	if err != nil {
		return fmt.Errorf("configuration file: %w", err)
	}
	list := root[key]
	entries, err := items(key, &list)
	if err != nil {
		return err // Safety net: v has seen a list.
	}
	for i := range entries {
		p, err := decodePlugin(fmt.Sprintf("plugins[%d]", i), &entries[i])
		if err != nil {
			return err
		}
		cfg.Plugins = append(cfg.Plugins, p)
	}
	return nil
}

func decodePlugin(at string, node *yaml.Node) (Plugin, error) {
	var p Plugin
	if resolve(node).Kind != yaml.MappingNode {
		return p, fmt.Errorf("%s must be a map of plugin settings", at)
	}
	fields, err := foldedKeys(node)
	if err != nil {
		return p, fmt.Errorf("%s: %w", at, err)
	}
	for _, key := range slices.Sorted(maps.Keys(fields)) {
		value, at := fields[key], at+"."+key
		if isNull(&value) {
			continue
		}
		switch key {
		case "name":
			p.Name, err = text(at, &value)
		case "path":
			p.Path, err = text(at, &value)
		case "args":
			p.Args, err = texts(at, &value)
		case "seed":
			p.Seed, err = integer[int64](at, &value, 64)
		case "rate":
			p.Rate, err = duration(at, &value)
		case "priority":
			p.Priority, err = integer[int32](at, &value, 32)
		case "datagen":
			p.Datagen, err = texts(at, &value)
		case "config":
			if resolve(&value).Kind != yaml.MappingNode {
				err = fmt.Errorf("%s must be a map", at)
				break
			}
			var settings *structpb.Value
			settings, err = toValue(at, &value)
			p.Settings.values = settings.GetStructValue()
		}
		if err != nil {
			return p, err
		}
	}
	// A misspelled key must not go unnoticed: it could be the path or the seed.
	known := []string{"name", "path", "args", "seed", "rate", "priority", "datagen", "config"}
	for _, key := range slices.Sorted(maps.Keys(fields)) {
		if !slices.Contains(known, key) {
			return p, fmt.Errorf("%s: unknown key %q, the keys are %s", at, key, strings.Join(known, ", "))
		}
	}
	return p, nil
}

// foldedKeys returns the entries of a map with their keys in lower case, since
// Blitz's own keys are not case-sensitive.
func foldedKeys(node *yaml.Node) (map[string]yaml.Node, error) {
	var fields map[string]yaml.Node // Decoding into a map also merges "<<".
	if err := node.Decode(&fields); err != nil {
		return nil, err // Safety net: v has read the same map.
	}
	folded := make(map[string]yaml.Node, len(fields))
	for key, value := range fields {
		key = strings.ToLower(key)
		if _, taken := folded[key]; taken {
			return nil, fmt.Errorf("%q is there twice", key)
		}
		folded[key] = value
	}
	return folded, nil
}

// resolve returns the node that an alias stands for.
func resolve(node *yaml.Node) *yaml.Node {
	for node.Kind == yaml.AliasNode {
		node = node.Alias
	}
	return node
}

func isNull(node *yaml.Node) bool { return resolve(node).ShortTag() == "!!null" }

func text(at string, node *yaml.Node) (string, error) {
	node = resolve(node)
	if node.Kind != yaml.ScalarNode || isNull(node) {
		return "", fmt.Errorf("%s must be text", at)
	}
	return node.Value, nil
}

func items(at string, node *yaml.Node) ([]yaml.Node, error) {
	var list []yaml.Node
	if resolve(node).Kind != yaml.SequenceNode || node.Decode(&list) != nil {
		return nil, fmt.Errorf("%s must be a list", at)
	}
	return list, nil
}

func texts(at string, node *yaml.Node) ([]string, error) {
	list, err := items(at, node)
	if err != nil {
		return nil, err
	}
	out := make([]string, len(list))
	for i := range list {
		if out[i], err = text(fmt.Sprintf("%s[%d]", at, i), &list[i]); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func integer[T int32 | int64](at string, node *yaml.Node, bits int) (*T, error) {
	var n T
	// Decode would also take a fraction, and cut it off.
	if resolve(node).ShortTag() != "!!int" || node.Decode(&n) != nil {
		return nil, fmt.Errorf("%s must be an integer of at most %d bits", at, bits)
	}
	return &n, nil
}

func duration(at string, node *yaml.Node) (*time.Duration, error) {
	d, err := time.ParseDuration(resolve(node).Value)
	if err != nil {
		return nil, fmt.Errorf("%s must be a duration such as 500ms", at)
	}
	return &d, nil
}

// maxExactInteger is the largest integer up to which a double holds every one.
const maxExactInteger = 1 << 53

var onlyDigits = regexp.MustCompile(`^[-+]?[0-9_]+$`)

// toValue converts a part of a plugin's configuration to the types of
// google.protobuf.Struct, which are those of JSON. It refuses what would arrive as
// something else than the user wrote.
func toValue(at string, node *yaml.Node) (*structpb.Value, error) {
	node = resolve(node)
	switch node.Kind {
	case yaml.MappingNode:
		for i := 0; i < len(node.Content); i += 2 {
			if isNull(node.Content[i]) { // Decode would drop the entry.
				return nil, fmt.Errorf("%s: a key is null, write it in quotes", at)
			}
		}
		var fields map[string]yaml.Node
		if err := node.Decode(&fields); err != nil {
			return nil, fmt.Errorf("%s: %w", at, err) // Safety net: viper has read the same map.
		}
		out := &structpb.Struct{Fields: make(map[string]*structpb.Value, len(fields))}
		for _, key := range slices.Sorted(maps.Keys(fields)) {
			field := fields[key]
			value, err := toValue(at+"."+key, &field)
			if err != nil {
				return nil, err
			}
			out.Fields[key] = value
		}
		return structpb.NewStructValue(out), nil
	case yaml.SequenceNode:
		list, err := items(at, node)
		if err != nil {
			return nil, err // Safety net: it is a list.
		}
		out := &structpb.ListValue{}
		for i := range list {
			value, err := toValue(fmt.Sprintf("%s[%d]", at, i), &list[i])
			if err != nil {
				return nil, err
			}
			out.Values = append(out.Values, value)
		}
		return structpb.NewListValue(out), nil
	}

	switch tag := node.ShortTag(); tag {
	case "!!null":
		return structpb.NewNullValue(), nil
	case "!!str", "!!timestamp": // JSON has no dates, so one arrives as it was written.
		return structpb.NewStringValue(node.Value), nil
	case "!!bool":
		var b bool
		err := node.Decode(&b)
		return structpb.NewBoolValue(b), err
	case "!!int", "!!float":
		// YAML makes an integer beyond 64 bits a float, which hides that it was one.
		var f float64
		var i int64
		whole := tag == "!!int" || onlyDigits.MatchString(node.Value)
		if whole && (node.Decode(&i) != nil || i > maxExactInteger || i < -maxExactInteger) {
			return nil, fmt.Errorf("%s: this integer is too large to reach a plugin unchanged, write it as text in quotes", at)
		}
		if err := node.Decode(&f); err != nil || math.IsInf(f, 0) || math.IsNaN(f) {
			return nil, fmt.Errorf("%s: not a number that a plugin can receive", at)
		}
		return structpb.NewNumberValue(f), nil
	default:
		return nil, fmt.Errorf("%s: the YAML tag %s is not supported", at, tag)
	}
}

// pluginName is what the plugin interface allows as a name. Without separators
// and dots, a name cannot lead out of a plugin directory.
var pluginName = regexp.MustCompile(`^[a-z0-9-]+$`)

// validatePlugins checks the entries and reports every problem at once.
func validatePlugins(plugins []Plugin) error {
	var errs []error
	taken := map[string]int{}
	for i, p := range plugins {
		if !pluginName.MatchString(p.Name) {
			errs = append(errs, fmt.Errorf(
				"plugins[%d]: name %q must consist of lowercase letters, digits and hyphens", i, p.Name))
		} else if first, ok := taken[p.Name]; ok {
			errs = append(errs, fmt.Errorf("plugins[%d]: name %q is already taken by plugins[%d]", i, p.Name, first))
		} else {
			taken[p.Name] = i
		}
		if p.Path != "" && !filepath.IsAbs(p.Path) {
			errs = append(errs, fmt.Errorf("plugins[%d]: path %q has to be absolute", i, p.Path))
		}
		if p.Rate != nil && *p.Rate <= 0 {
			errs = append(errs, fmt.Errorf("plugins[%d]: rate must be positive, got %v", i, *p.Rate))
		}
	}
	return errors.Join(errs...)
}
