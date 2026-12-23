package otlpgrpc

import (
	"encoding/binary"
	"math"
	"slices"
	"strings"
	"sync"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	"google.golang.org/protobuf/proto"
)

const (
	serviceName = "service.name"
	// defaultServiceName is the service of records whose generator names none.
	defaultServiceName = "blitz"
)

// maxResources is how many resources an output remembers before it forgets them all and
// starts again. A run can have any number of them, since each process that starts is a new
// one. A resource that was forgotten only costs another conversion.
const maxResources = 4096

// resource is the resource of one or more records. It does not change.
type resource struct {
	// key is the same for two resources if they are the same on the wire.
	key string
	pb  *resourcepb.Resource
}

// resources converts the resources of records, and remembers them, since most records
// have one that came before. The zero value is ready for use.
type resources struct {
	mu    sync.RWMutex
	known map[string]*resource
}

// of returns the resource with the given attributes. It does not keep the map, which can
// change after the write.
func (r *resources) of(attrs map[string]any) *resource {
	var scratch [1024]byte // so that a known resource costs no allocation
	key := appendKey(scratch[:0], attrs)

	r.mu.RLock()
	known := r.known[string(key)]
	r.mu.RUnlock()
	if known != nil {
		return known
	}

	res := &resource{key: string(key), pb: convertResource(attrs)}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.known == nil || len(r.known) >= maxResources {
		r.known = map[string]*resource{}
	}
	r.known[res.key] = res
	return res
}

// convertResource returns the OTLP resource with the given attributes, in the order of
// their keys.
func convertResource(attrs map[string]any) *resourcepb.Resource {
	kvs := anyMapToKeyValues(attrs)
	if attrs[serviceName] == nil {
		kvs = append(kvs, &commonpb.KeyValue{Key: serviceName, Value: toAnyValueSimple(defaultServiceName)})
	}
	slices.SortFunc(kvs, func(a, b *commonpb.KeyValue) int { return strings.Compare(a.Key, b.Key) })
	return &resourcepb.Resource{Attributes: kvs}
}

// appendKey appends the key of the resource that convertResource makes of attrs.
func appendKey(b []byte, attrs map[string]any) []byte {
	var scratch [32]string
	names := scratch[:0]
	for name, v := range attrs {
		if v != nil {
			names = append(names, name)
		}
	}
	if attrs[serviceName] == nil {
		names = append(names, serviceName)
	}
	slices.Sort(names)
	for _, name := range names {
		b = appendText(b, name)
		v := attrs[name]
		if v == nil {
			v = defaultServiceName
		}
		b = appendValue(b, v)
	}
	return b
}

// appendValue appends a value with its type, so that 1 and "1" differ. The types that
// resources have go without a conversion, for speed.
func appendValue(b []byte, v any) []byte {
	switch x := v.(type) {
	case string:
		return appendText(append(b, 's'), x)
	case []byte:
		return appendText(append(b, 'b'), string(x))
	case int:
		return binary.AppendVarint(append(b, 'i'), int64(x))
	case int64:
		return binary.AppendVarint(append(b, 'i'), x)
	case float64:
		return binary.BigEndian.AppendUint64(append(b, 'd'), math.Float64bits(x))
	case bool:
		if x {
			return append(b, 't')
		}
		return append(b, 'f')
	case []string:
		b = binary.AppendUvarint(append(b, 'l'), uint64(len(x)))
		for _, s := range x {
			b = appendText(b, s)
		}
		return b
	}
	converted := toAnyValueSimple(v)
	if text, ok := converted.GetValue().(*commonpb.AnyValue_StringValue); ok {
		return appendText(append(b, 's'), text.StringValue)
	}
	// Safety net: a type that toAnyValueSimple turns into something else than text belongs
	// in the switch above. Until it is there, its bytes on the wire tell it apart.
	wire, _ := proto.Marshal(converted)
	return appendText(append(b, 'o'), string(wire))
}

// appendText appends s with its length, so that no two sequences of texts look the same.
func appendText(b []byte, s string) []byte {
	return append(binary.AppendUvarint(b, uint64(len(s))), s...)
}

// group is the records of a batch that share a resource.
type group[T any] struct {
	resource *resource
	records  []T
}

// groupByResource divides the records of a batch by their resources, which has one
// element for each record. The groups are in the order in which their resources first
// come, and the records keep their order. There is at least one record.
func groupByResource[T any](records []T, resources []*resource) []group[T] {
	if !slices.ContainsFunc(resources, func(r *resource) bool { return r != resources[0] }) {
		return []group[T]{{resources[0], records}}
	}
	var groups []group[T]
	position := map[string]int{}
	for i, record := range records {
		at, ok := position[resources[i].key]
		if !ok {
			at = len(groups)
			position[resources[i].key] = at
			groups = append(groups, group[T]{resource: resources[i]})
		}
		groups[at].records = append(groups[at].records, record)
	}
	return groups
}
