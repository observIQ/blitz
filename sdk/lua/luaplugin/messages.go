package luaplugin

import (
	"fmt"
	"math"
	"slices"
	"strings"

	lua "github.com/yuin/gopher-lua"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// unopened is a message whose fields are not in its table yet. An environment can
// be large, and most scripts look at little of it, so a table is filled when the
// script first reads or sets a field. Until then it has a metatable of its own, whose
// metatable is this. A script can reach neither, so it finds the table empty.
type unopened struct{ protoreflect.Message }

// messageTable returns a message as a table, with the field names of the .proto
// file.
func (a *api) messageTable(message protoreflect.Message) *lua.LTable {
	methods := *a.messageMethods(message.Descriptor()) // The copy shares the functions, so it is cheap.
	methods.Metatable = &lua.LUserData{Value: unopened{message}, Env: a.state.Env, Metatable: lua.LNil}
	table := a.state.CreateTable(0, 0)
	table.Metatable = &methods
	return table
}

// messageMethods returns the metatable of the tables for one type of message.
func (a *api) messageMethods(descriptor protoreflect.MessageDescriptor) *lua.LTable {
	if methods, ok := a.messages[descriptor.FullName()]; ok {
		return methods
	}
	methods := a.state.NewTable()
	methods.RawSetString("__index", a.state.NewFunction(func(L *lua.LState) int {
		table, key := L.CheckTable(1), L.CheckAny(2)
		a.fill(table)
		value := table.RawGet(key)
		if value == lua.LNil && fieldNamed(descriptor, key) == nil {
			L.RaiseError("%s has no field %q", descriptor.Name(), key.String())
		}
		L.Push(value)
		return 1
	}))
	// Lua calls this for a field that the table does not have, so for the first one that a
	// script sets. Filled any later, the table would get a field back that was set to nil.
	methods.RawSetString("__newindex", a.state.NewFunction(func(L *lua.LState) int {
		table := L.CheckTable(1)
		a.fill(table)
		L.RawSet(table, L.CheckAny(2), L.CheckAny(3))
		return 0
	}))
	protect(methods)
	a.messages[descriptor.FullName()] = methods
	return methods
}

func fieldNamed(descriptor protoreflect.MessageDescriptor, key lua.LValue) protoreflect.FieldDescriptor {
	name, ok := key.(lua.LString)
	if !ok {
		return nil
	}
	return descriptor.Fields().ByName(protoreflect.Name(name))
}

// unopenedIn returns the message that a table stands for, if the table was never
// used.
func unopenedIn(table *lua.LTable) (protoreflect.Message, bool) {
	methods, ok := table.Metatable.(*lua.LTable)
	if !ok {
		return nil, false
	}
	holder, ok := methods.Metatable.(*lua.LUserData)
	if !ok {
		return nil, false
	}
	message, ok := holder.Value.(unopened)
	return message.Message, ok
}

// fill puts the fields of a message into its table, unless that has happened.
func (a *api) fill(table *lua.LTable) {
	message, ok := unopenedIn(table)
	if !ok {
		return
	}
	table.Metatable = a.messageMethods(message.Descriptor())
	fields := message.Descriptor().Fields()
	for i := range fields.Len() {
		field := fields.Get(i)
		// A field that knows whether it is set stays nil when it is not.
		if field.HasPresence() && !message.Has(field) {
			continue
		}
		table.RawSetString(string(field.Name()), a.fieldValue(field, message.Get(field)))
	}
}

func (a *api) fieldValue(field protoreflect.FieldDescriptor, value protoreflect.Value) lua.LValue {
	switch {
	case field.IsMap():
		table := a.state.NewTable()
		var keys []protoreflect.MapKey
		value.Map().Range(func(key protoreflect.MapKey, _ protoreflect.Value) bool {
			keys = append(keys, key)
			return true
		})
		// Lua goes through a table in the order in which it was filled.
		slices.SortFunc(keys, func(x, y protoreflect.MapKey) int { return strings.Compare(x.String(), y.String()) })
		for _, key := range keys {
			table.RawSet(a.scalarValue(field.MapKey(), key.Value()), a.scalarValue(field.MapValue(), value.Map().Get(key)))
		}
		return table
	case field.IsList():
		list := value.List()
		table := a.state.CreateTable(list.Len(), 0)
		for i := range list.Len() {
			table.Append(a.scalarValue(field, list.Get(i)))
		}
		return table
	}
	return a.scalarValue(field, value)
}

func (a *api) scalarValue(field protoreflect.FieldDescriptor, value protoreflect.Value) lua.LValue {
	switch v := value.Interface().(type) {
	case bool:
		return lua.LBool(v)
	case string:
		return lua.LString(v)
	case []byte:
		return lua.LString(v)
	case int32:
		return lua.LNumber(v)
	case uint32:
		return lua.LNumber(v)
	case int64:
		return a.int64Value(v)
	case uint64:
		return a.uint64Value(v)
	case float32:
		return lua.LNumber(v)
	case float64:
		return lua.LNumber(v)
	case protoreflect.EnumNumber:
		if known := field.Enum().Values().ByNumber(v); known != nil {
			return lua.LString(known.Name())
		}
		return lua.LNumber(v)
	}
	return a.messageTable(value.Message())
}

// setMessage copies the fields of a table into a message.
func (a *api) setMessage(message protoreflect.Message, table *lua.LTable, depth int) error {
	descriptor := message.Descriptor()
	if depth > maxDepth {
		return errTooDeep
	}
	a.fill(table)
	return eachField(table, func(key, value lua.LValue) error {
		field := fieldNamed(descriptor, key)
		if field == nil {
			return fmt.Errorf("%s has no field %q", descriptor.Name(), key.String())
		}
		if err := a.setField(message, field, value, depth); err != nil {
			return fmt.Errorf("%s: %w", field.Name(), err)
		}
		return nil
	})
}

func (a *api) setField(message protoreflect.Message, field protoreflect.FieldDescriptor, value lua.LValue, depth int) error {
	if !field.IsMap() && !field.IsList() {
		converted, err := a.toField(field, value, func() protoreflect.Value { return message.NewField(field) }, depth)
		if err == nil {
			message.Set(field, converted)
		}
		return err
	}
	table, ok := value.(*lua.LTable)
	if !ok {
		return fmt.Errorf("%s is not a table", describeValue(value))
	}
	if field.IsMap() {
		entries := message.Mutable(field).Map()
		return eachField(table, func(key, value lua.LValue) error {
			newKey, err := a.toField(field.MapKey(), key, nil, depth)
			if err != nil {
				return err
			}
			newValue, err := a.toField(field.MapValue(), value, entries.NewValue, depth)
			if err != nil {
				return err
			}
			entries.Set(newKey.MapKey(), newValue)
			return nil
		})
	}
	items, err := listItems(table)
	if err != nil {
		return err
	}
	list := message.Mutable(field).List()
	for _, item := range items {
		converted, err := a.toField(field, item, list.NewElement, depth)
		if err != nil {
			return err
		}
		list.Append(converted)
	}
	return nil
}

// toField converts one value for a field. empty makes the message to fill for a
// field that holds one.
func (a *api) toField(field protoreflect.FieldDescriptor, value lua.LValue, empty func() protoreflect.Value, depth int) (protoreflect.Value, error) {
	none := protoreflect.Value{}
	switch field.Kind() {
	case protoreflect.BoolKind:
		if v, ok := value.(lua.LBool); ok {
			return protoreflect.ValueOfBool(bool(v)), nil
		}
	case protoreflect.StringKind:
		if v, ok := value.(lua.LString); ok {
			return protoreflect.ValueOfString(string(v)), nil
		}
	case protoreflect.BytesKind:
		if v, ok := value.(lua.LString); ok {
			return protoreflect.ValueOfBytes([]byte(v)), nil
		}
	case protoreflect.EnumKind:
		number, err := toEnum(field.Enum(), value)
		return protoreflect.ValueOfEnum(number), err
	case protoreflect.Int32Kind, protoreflect.Sint32Kind, protoreflect.Sfixed32Kind:
		n, err := toInt32(value)
		return protoreflect.ValueOfInt32(n), err
	case protoreflect.Int64Kind, protoreflect.Sint64Kind, protoreflect.Sfixed64Kind:
		n, err := toInt64(value)
		return protoreflect.ValueOfInt64(n), err
	case protoreflect.Uint32Kind, protoreflect.Fixed32Kind:
		n, err := toUint(value, 32)
		return protoreflect.ValueOfUint32(uint32(n)), err // #nosec G115 -- toUint checks it
	case protoreflect.Uint64Kind, protoreflect.Fixed64Kind:
		n, err := toUint(value, 64)
		return protoreflect.ValueOfUint64(n), err
	case protoreflect.DoubleKind, protoreflect.FloatKind:
		f, err := toDouble(value)
		if field.Kind() == protoreflect.FloatKind {
			return protoreflect.ValueOfFloat32(float32(f)), err
		}
		return protoreflect.ValueOfFloat64(f), err
	case protoreflect.MessageKind, protoreflect.GroupKind:
		if table, ok := value.(*lua.LTable); ok {
			message := empty()
			return message, a.setMessage(message.Message(), table, depth+1)
		}
		return none, fmt.Errorf("%s is not a table", describeValue(value))
	}
	return none, fmt.Errorf("%s does not fit, it has to be %v", describeValue(value), field.Kind())
}

// toDouble reads a number for a place that only holds doubles. An integer beyond
// 2^53 would be rounded there, so blitz.double has to ask for that.
func toDouble(value lua.LValue) (float64, error) {
	switch v := value.(type) {
	case lua.LNumber:
		return float64(v), nil
	case *lua.LUserData:
		if d, ok := v.Value.(double); ok {
			return float64(d), nil
		}
	}
	return 0, fmt.Errorf("%s is not a Lua number", describeValue(value))
}

func toInt32(value lua.LValue) (int32, error) {
	n, err := toInt64(value)
	if err == nil && (n < math.MinInt32 || n > math.MaxInt32) {
		err = fmt.Errorf("%d is too large for a signed 32-bit integer", n)
	}
	if err != nil {
		return 0, err
	}
	return int32(n), nil // #nosec G115 -- checked above
}

// toEnum reads the name or the number of an enum value.
func toEnum(enum protoreflect.EnumDescriptor, value lua.LValue) (protoreflect.EnumNumber, error) {
	if name, ok := value.(lua.LString); ok {
		known := enum.Values().ByName(protoreflect.Name(name))
		if known == nil {
			return 0, fmt.Errorf("%q is not a %s", string(name), enum.Name())
		}
		return known.Number(), nil
	}
	n, err := toInt32(value)
	return protoreflect.EnumNumber(n), err
}

// eachField goes through a table in its own order, which is the same on every run.
func eachField(table *lua.LTable, use func(key, value lua.LValue) error) error {
	for key, value := table.Next(lua.LNil); key != lua.LNil; key, value = table.Next(key) {
		if err := use(key, value); err != nil {
			return err
		}
	}
	return nil
}

// listItems returns the items of a list, and an error for any other table.
func listItems(table *lua.LTable) ([]lua.LValue, error) {
	items := make([]lua.LValue, 0, table.Len())
	err := eachField(table, func(key, value lua.LValue) error {
		if key != lua.LNumber(len(items)+1) {
			return fmt.Errorf("the table is not a list: it has the key %q after %d items", key.String(), len(items))
		}
		items = append(items, value)
		return nil
	})
	return items, err
}

// describeValue names a value in an error message.
func describeValue(value lua.LValue) string {
	switch v := value.(type) {
	case *lua.LNilType:
		return "nil"
	case lua.LString:
		if len(v) > 40 {
			return fmt.Sprintf("the text %q...", string(v[:40]))
		}
		return fmt.Sprintf("%q", string(v))
	case lua.LNumber, lua.LBool:
		return value.String()
	case *lua.LUserData:
		if named, ok := v.Value.(fmt.Stringer); ok {
			return named.String()
		}
	}
	return "a " + value.Type().String()
}
