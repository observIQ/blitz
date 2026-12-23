package blitzplugin

import (
	"bytes"
	"encoding/json"
	"strings"

	"google.golang.org/protobuf/types/known/structpb"
)

// Config is the plugin's own section of the Blitz configuration. The zero value
// is an empty one.
//
// Every number in it went through a float64, so an integer beyond 2^53 has to be
// configured as text.
type Config struct {
	values *structpb.Struct
}

// Decode stores the configuration in the struct that into points to, by the rules
// of encoding/json. A setting without a field is an error, because it is most
// likely a typing mistake. Fields without a setting keep their value, so set
// defaults before. The error is a ConfigErrorf, ready to be returned.
func (c Config) Decode(into any) error {
	data, err := json.Marshal(c.Map())
	if err != nil {
		return ConfigErrorf("the configuration cannot be read: %w", err) // Safety net: it only has types of JSON.
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(into); err != nil {
		return ConfigErrorf("the configuration is wrong: %s", strings.TrimPrefix(err.Error(), "json: "))
	}
	return nil
}

// Map returns a copy of the configuration. Its values are nil, bool, float64,
// string, []any and map[string]any.
func (c Config) Map() map[string]any { return c.values.AsMap() }
