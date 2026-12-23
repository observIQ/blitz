package luaplugin

import (
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math/big"
	"slices"
	"strconv"
	"strings"
	"time"

	environmentv1 "github.com/observiq/blitz/proto/blitz/environment/v1"
	"github.com/observiq/blitz/sdk/go/blitzplugin"
	lua "github.com/yuin/gopher-lua"
	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

const typeURLPrefix = "type.googleapis.com/"

// maxRandomBytes keeps a wrong length from using up the memory.
const maxRandomBytes = 1 << 20

// api is what a script can use besides Lua itself. Like the VM, it belongs to
// whoever has the turn.
type api struct {
	state *lua.LState

	// Metatables, by what a value is.
	integers, plain, records, randoms, failures *lua.LTable
	messages                                    map[protoreflect.FullName]*lua.LTable
}

// failure is an error that a script raises to tell Blitz what went wrong.
type failure struct {
	message string
	name    string
	code    codes.Code
}

func (f *failure) String() string { return f.message }

// newAPI sets the global variable blitz.
func newAPI(state *lua.LState) *api {
	a := &api{state: state, messages: map[protoreflect.FullName]*lua.LTable{}}
	a.integers = a.integerMethods(state)
	a.plain = state.SetFuncs(state.NewTable(), map[string]lua.LGFunction{"__tostring": stringOf})
	a.records = state.SetFuncs(state.NewTable(), map[string]lua.LGFunction{"__index": recordField})
	a.failures = state.SetFuncs(state.NewTable(), map[string]lua.LGFunction{"__tostring": stringOf, "__index": failureField})
	a.randoms = state.NewTable()
	a.randoms.RawSetString("__index", state.SetFuncs(state.NewTable(), a.randomMethods()))
	for _, methods := range []*lua.LTable{a.integers, a.plain, a.records, a.failures, a.randoms} {
		protect(methods)
	}

	functions := a.recordFunctions()
	maps.Copy(functions, map[string]lua.LGFunction{
		"integer":        a.newInteger,
		"double":         a.newDouble,
		"bytes":          a.newBytes,
		"type_url":       typeURL,
		"format_time":    formatTime,
		"contribution":   a.newContribution,
		"ConfigError":    a.newFailure(codes.InvalidArgument, "INVALID_ARGUMENT"),
		"RetryableError": a.newFailure(codes.Unavailable, "UNAVAILABLE"),
		"PluginError":    a.newPluginError,
	})
	module := state.SetFuncs(state.NewTable(), functions)
	for name, url := range map[string]string{
		"LOGS": blitzplugin.Logs, "METRICS": blitzplugin.Metrics, "TRACES": blitzplugin.Traces, "FLOWS": blitzplugin.Flows,
	} {
		module.RawSetString(name, lua.LString(url))
	}
	module.RawSetString("log", a.strict("blitz.log", state.SetFuncs(state.NewTable(), map[string]lua.LGFunction{
		"info":    logFunction(slog.LevelInfo),
		"warning": logFunction(slog.LevelWarn),
		"error":   logFunction(slog.LevelError),
	})))
	module.RawSetString("Claim", a.strict("blitz.Claim", state.SetFuncs(state.NewTable(), map[string]lua.LGFunction{
		"add": func(L *lua.LState) int {
			L.Push(a.object(a.plain, claim{blitzplugin.AddClaim(L.CheckString(1))}))
			return 1
		},
		"override": func(L *lua.LState) int {
			L.Push(a.object(a.plain, claim{blitzplugin.OverrideClaim(L.CheckString(1))}))
			return 1
		},
	})))
	// blitz.Random is a function that also has a field, blitz.Random.derive.
	random := a.strict("blitz.Random", state.SetFuncs(state.NewTable(), map[string]lua.LGFunction{"derive": a.deriveRandom}))
	random.Metatable.(*lua.LTable).RawSetString("__call", state.NewFunction(a.newRandom))
	module.RawSetString("Random", random)
	state.SetGlobal("blitz", a.strict("blitz", module))
	return a
}

// claim gives a claim a text for messages.
type claim struct{ blitzplugin.Claim }

func (c claim) String() string { return "the claim on " + c.Surface }

// raise ends the function that the script called with an error. The script sees it
// with the line of the call.
func raise(L *lua.LState, err error) { L.RaiseError("%s", err.Error()) }

func (a *api) object(methods *lua.LTable, value any) *lua.LUserData {
	return &lua.LUserData{Value: value, Env: a.state.Env, Metatable: methods}
}

// protect keeps a metatable from scripts, since all values of a kind share it.
func protect(methods *lua.LTable) { methods.RawSetString("__metatable", lua.LFalse) }

// strict makes a missing field of a table an error, since nil would only show up
// somewhere else.
func (a *api) strict(name string, table *lua.LTable) *lua.LTable {
	methods := a.state.NewTable()
	methods.RawSetString("__index", a.state.NewFunction(func(L *lua.LState) int {
		L.RaiseError("%s has no field %q", name, L.CheckAny(2).String())
		return 0
	}))
	protect(methods)
	table.Metatable = methods
	return table
}

// method returns a function to call with a colon on table. With a dot, it would get
// its first argument in the place of the table.
func (a *api) method(table *lua.LTable, name string, function lua.LGFunction) {
	table.RawSetString(name, a.state.NewFunction(func(L *lua.LState) int {
		if L.Get(1) != table {
			L.RaiseError("call %s with a colon, as in x:%s(...)", name, name)
		}
		return function(L)
	}))
}

func stringOf(L *lua.LState) int {
	L.Push(lua.LString(L.CheckUserData(1).Value.(fmt.Stringer).String()))
	return 1
}

func (a *api) newDouble(L *lua.LState) int {
	value := L.CheckAny(1)
	number, ok := value.(lua.LNumber)
	if !ok {
		n, err := toInteger(value)
		if err != nil {
			L.RaiseError("%s is not a number", describeValue(value))
		}
		number = nearest(n)
	}
	L.Push(a.object(a.plain, double(number)))
	return 1
}

// nearest rounds an integer to a Lua number.
func nearest(n *big.Int) lua.LNumber {
	f, _ := new(big.Float).SetInt(n).Float64()
	return lua.LNumber(f)
}

func (a *api) newBytes(L *lua.LState) int {
	L.Push(a.object(a.plain, binary(L.CheckString(1))))
	return 1
}

func typeURL(L *lua.LState) int {
	L.Push(lua.LString(typeURLPrefix + L.CheckString(1)))
	return 1
}

func recordField(L *lua.LState) int {
	record, err := toRecord(L.CheckAny(1))
	if err != nil {
		raise(L, err) // Safety net: a script cannot get this function by itself.
	}
	switch name := L.CheckString(2); name {
	case "type_url":
		L.Push(lua.LString(record.GetPayload().GetTypeUrl()))
	case "value":
		L.Push(lua.LString(record.GetPayload().GetValue()))
	default:
		L.RaiseError("a record has no field %q, only type_url and value: blitz.unpack opens it", name)
	}
	return 1
}

func (a *api) newFailure(code codes.Code, name string) lua.LGFunction {
	return func(L *lua.LState) int {
		message := strings.ToValidUTF8(L.CheckString(1), "\uFFFD")
		L.Push(a.object(a.failures, &failure{message: message, name: name, code: code}))
		return 1
	}
}

func (a *api) newPluginError(L *lua.LState) int {
	name := L.OptString(2, "INTERNAL")
	var code codes.Code
	if err := code.UnmarshalJSON([]byte(strconv.Quote(name))); err != nil || code == codes.OK {
		L.RaiseError("%q is not the name of a gRPC status for an error, such as \"NOT_FOUND\"", name)
	}
	return a.newFailure(code, name)(L)
}

func failureField(L *lua.LState) int {
	f := L.CheckUserData(1).Value.(*failure)
	switch name := L.CheckString(2); name {
	case "message":
		L.Push(lua.LString(f.message))
	case "code":
		L.Push(lua.LString(f.name))
	default:
		L.RaiseError("an error has no field %q, only message and code", name)
	}
	return 1
}

func logFunction(level slog.Level) lua.LGFunction {
	return func(L *lua.LState) int {
		slog.Log(L.Context(), level, L.ToStringMeta(L.CheckAny(1)).String())
		return 0
	}
}

func (a *api) newRandom(L *lua.LState) int { // Argument 1 is blitz.Random itself.
	state, err := toBits(L.CheckAny(2))
	if err != nil {
		raise(L, err)
	}
	L.Push(a.random(blitzplugin.NewRandom(state)))
	return 1
}

func (a *api) deriveRandom(L *lua.LState) int {
	seed, err := toInt64(L.CheckAny(1))
	if err != nil {
		raise(L, err)
	}
	L.Push(a.random(blitzplugin.DeriveRandom(seed, numbersFrom(L, 2)...)))
	return 1
}

func numbersFrom(L *lua.LState, first int) []uint64 {
	var numbers []uint64
	for i := first; i <= L.GetTop(); i++ {
		n, err := toBits(L.Get(i))
		if err != nil {
			raise(L, err)
		}
		numbers = append(numbers, n)
	}
	return numbers
}

func (a *api) random(r *blitzplugin.Random) lua.LValue { return a.object(a.randoms, r) }

func (a *api) randomMethods() map[string]lua.LGFunction {
	method := func(draw func(L *lua.LState, r *blitzplugin.Random) lua.LValue) lua.LGFunction {
		return func(L *lua.LState) int {
			object, _ := L.Get(1).(*lua.LUserData)
			if object == nil {
				L.RaiseError("call the methods of a random generator with a colon, as in tick.random:random()")
			}
			r, ok := object.Value.(*blitzplugin.Random)
			if !ok {
				L.ArgError(1, "a random generator expected")
			}
			L.Push(draw(L, r))
			return 1
		}
	}
	return map[string]lua.LGFunction{
		"uint64": method(func(_ *lua.LState, r *blitzplugin.Random) lua.LValue { return a.uint64Value(r.Uint64()) }),
		"below": method(func(L *lua.LState, r *blitzplugin.Random) lua.LValue {
			limit, err := toUint(L.CheckAny(2), 64)
			if err == nil && limit == 0 {
				err = errors.New("there is no number below 0")
			}
			if err != nil {
				raise(L, err)
			}
			return a.uint64Value(r.Below(limit))
		}),
		"random": method(func(_ *lua.LState, r *blitzplugin.Random) lua.LValue { return lua.LNumber(r.Float64()) }),
		"choice": method(func(L *lua.LState, r *blitzplugin.Random) lua.LValue {
			options := L.CheckTable(2)
			count := options.Len()
			if count == 0 {
				L.RaiseError("there is nothing to choose from")
			}
			return options.RawGetInt(int(r.Below(uint64(count))) + 1) // #nosec G115 -- it is below count
		}),
		"bytes": method(func(L *lua.LState, r *blitzplugin.Random) lua.LValue {
			count, err := toUint(L.CheckAny(2), 32)
			if err == nil && count > maxRandomBytes {
				err = fmt.Errorf("%d bytes are more than %d", count, maxRandomBytes)
			}
			if err != nil {
				raise(L, err)
			}
			return lua.LString(r.Bytes(int(count))) // #nosec G115 -- checked above
		}),
	}
}

// nanoseconds returns a time as nanoseconds since 1970. A time.Time can be too
// early or too late for its own method.
func (a *api) nanoseconds(t time.Time) lua.LValue {
	n := new(big.Int).Mul(big.NewInt(t.Unix()), big.NewInt(int64(time.Second)))
	return a.integerValue(n.Add(n, big.NewInt(int64(t.Nanosecond()))))
}

// timeFormats has the letters of strftime that format_time knows, for Go.
var timeFormats = map[byte]string{
	'a': "Mon", 'A': "Monday", 'b': "Jan", 'B': "January", 'd': "02", 'e': "_2", 'F': "2006-01-02",
	'H': "15", 'I': "03", 'j': "002", 'm': "01", 'M': "04", 'p': "PM", 'S': "05", 'T': "15:04:05", 'y': "06", 'Y': "2006",
}

// formatTime is blitz.format_time. Lua has this only in os.
func formatTime(L *lua.LState) int {
	at, err := toTime(L.CheckAny(1))
	if err != nil {
		raise(L, err)
	}
	format := L.CheckString(2)
	var out strings.Builder
	for i := 0; i < len(format); i++ {
		if format[i] != '%' {
			out.WriteByte(format[i])
			continue
		}
		i++
		if i == len(format) {
			L.RaiseError("the format %q ends with a single %%", format)
		}
		layout, known := timeFormats[format[i]]
		switch {
		case format[i] == '%':
			out.WriteByte('%')
		case format[i] == 'f': // Go only has it after a dot.
			fmt.Fprintf(&out, "%06d", at.Nanosecond()/1000)
		case known:
			out.WriteString(at.Format(layout))
		default:
			L.RaiseError("the format %q has %%%c, which is not known", format, format[i])
		}
	}
	L.Push(lua.LString(out.String()))
	return 1
}

// configTable returns a configuration as tables.
func (a *api) configTable(config map[string]any) (*lua.LTable, error) {
	table := a.state.NewTable()
	for _, key := range slices.Sorted(maps.Keys(config)) {
		value, err := a.configValue(config[key])
		if err != nil {
			return nil, fmt.Errorf("%s: %w", key, err)
		}
		table.RawSetString(key, value) // A null is then as good as no setting.
	}
	return table, nil
}

func (a *api) configValue(value any) (lua.LValue, error) {
	switch v := value.(type) {
	case bool:
		return lua.LBool(v), nil
	case float64:
		return lua.LNumber(v), nil
	case string:
		return lua.LString(v), nil
	case map[string]any:
		return a.configTable(v)
	case []any:
		items := a.state.CreateTable(len(v), 0)
		for i, one := range v {
			item, err := a.configValue(one)
			if err != nil {
				return nil, err
			}
			if item == lua.LNil {
				return nil, fmt.Errorf("item %d of the list is null, which a list in Lua cannot hold", i+1)
			}
			items.Append(item)
		}
		return items, nil
	}
	return lua.LNil, nil
}

// snapshotTable returns what a script sees of an environment.
func (a *api) snapshotTable(snapshot *blitzplugin.Snapshot) *lua.LTable {
	table := a.strict("a snapshot", a.state.NewTable())
	table.RawSetString("environment", a.messageTable(snapshot.Environment().ProtoReflect()))
	table.RawSetString("revision", a.uint64Value(snapshot.Revision()))
	table.RawSetString("instance", lua.LString(snapshot.Instance()))
	peers := a.state.NewTable()
	for _, peer := range snapshot.Peers() {
		peers.Append(lua.LString(peer))
	}
	table.RawSetString("peers", peers)
	a.method(table, "identities", func(L *lua.LState) int {
		url := L.CheckString(2)
		found := L.NewTable()
		for _, identity := range snapshot.ExtraIdentities() {
			if identity.GetTypeUrl() == url {
				found.Append(a.object(a.records, &blitzplugin.Record{Payload: identity}))
			}
		}
		L.Push(found)
		return 1
	})
	return table
}

func (a *api) requestTable(req *blitzplugin.ContributeRequest) (*lua.LTable, error) {
	table := a.strict("a request", a.state.NewTable())
	config, err := a.configTable(req.Config.Map())
	if err != nil {
		return nil, blitzplugin.ConfigErrorf("the configuration is wrong: %w", err)
	}
	table.RawSetString("config", config)
	table.RawSetString("seed", a.int64Value(req.Seed))
	table.RawSetString("now_unix_nano", a.nanoseconds(req.Now))
	grants := a.state.NewTable()
	for _, surface := range slices.Sorted(maps.Keys(req.Grants)) {
		mode := "add"
		if req.Grants[surface] == blitzplugin.ModeOverride {
			mode = "override"
		}
		grants.RawSetString(surface, lua.LString(mode))
	}
	table.RawSetString("grants", grants)
	table.RawSetString("base", a.messageTable(req.Base.ProtoReflect())) // Of no base, an empty one.
	subjects := a.state.NewTable()
	for _, subject := range req.NameSubjects {
		subjects.Append(a.messageTable(subject.ProtoReflect()))
	}
	table.RawSetString("name_subjects", subjects)
	a.method(table, "random", func(L *lua.LState) int {
		L.Push(a.random(req.Random(numbersFrom(L, 2)...)))
		return 1
	})
	return table, nil
}

// newContribution is blitz.contribution.
func (a *api) newContribution(L *lua.LState) int {
	f := newFields(a, L.CheckTable(1))
	contribution := &blitzplugin.Contribution{
		Seeds: read(f, "seeds", func(value lua.LValue) (map[string]int64, error) { return toMap(value, toInt64) }),
		Values: read(f, "values", func(value lua.LValue) (map[string][]blitzplugin.WeightedValue, error) {
			return toMap(value, func(value lua.LValue) ([]blitzplugin.WeightedValue, error) { return toList(value, toWeighted) })
		}),
		Names: list(f, "names", toText),
		Environment: read(f, "environment", func(value lua.LValue) (*environmentv1.Environment, error) {
			table, err := toTable(value)
			if err != nil {
				return nil, err
			}
			environment := &environmentv1.Environment{}
			return environment, a.setMessage(environment.ProtoReflect(), table, 0)
		}),
		Identities: list(f, "identities", func(value lua.LValue) (proto.Message, error) {
			record, err := toRecord(value)
			return record.GetPayload(), err
		}),
	}
	if err := f.finish(); err != nil {
		raise(L, err)
	}
	L.Push(a.object(a.plain, contributed{contribution}))
	return 1
}

// contributed gives a contribution a text for messages.
type contributed struct{ *blitzplugin.Contribution }

func (contributed) String() string { return "a contribution" }

// toMap reads a table with surfaces as keys.
func toMap[T any](value lua.LValue, convert func(lua.LValue) (T, error)) (map[string]T, error) {
	table, err := toTable(value)
	if err != nil {
		return nil, err
	}
	converted := map[string]T{}
	return converted, eachField(table, func(key, value lua.LValue) error {
		name, err := toText(key)
		if err == nil {
			converted[name], err = convert(value)
		}
		return err
	})
}

// toWeighted reads a value to draw from: text, or a list of text and its weight.
func toWeighted(value lua.LValue) (blitzplugin.WeightedValue, error) {
	if text, ok := value.(lua.LString); ok {
		return blitzplugin.WeightedValue{Value: string(text), Weight: 1}, nil
	}
	var weighted blitzplugin.WeightedValue
	table, err := toTable(value)
	if err != nil {
		return weighted, err
	}
	pair, err := listItems(table)
	if err != nil {
		return weighted, err
	}
	if len(pair) != 2 {
		return weighted, errors.New("a value is text, or text and its weight")
	}
	if weighted.Value, err = toText(pair[0]); err != nil {
		return weighted, err
	}
	weight, err := toUint(pair[1], 32)
	weighted.Weight = uint32(weight) // #nosec G115 -- toUint checks it
	return weighted, err
}
