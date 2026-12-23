package luaplugin

import (
	"fmt"
	"math"
	"math/big"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"

	lua "github.com/yuin/gopher-lua"
)

// allowed has the global names of Lua that a script keeps. What is missing can
// reach files and processes, loads code, or stops the whole program to collect
// garbage.
var allowed = []string{
	"_G", "_VERSION", "assert", "coroutine", "error", "getmetatable", "ipairs", "math", "next", "pairs", "pcall", "print",
	"rawequal", "rawget", "rawset", "select", "setmetatable", "string", "table", "tonumber", "tostring", "type", "unpack", "xpcall",
}

// maxText is the longest text that string.rep makes. No record can be as large.
const maxText = 16 << 20

// newState returns a VM with the safe part of the standard library.
func newState() *lua.LState {
	L := lua.NewState(lua.Options{
		SkipOpenLibs: true,
		// Each call gets a stack of its own, so it starts small.
		CallStackSize:       1000,
		MinimizeStackMemory: true,
		RegistrySize:        1 << 10,
		RegistryGrowStep:    1 << 14,
		RegistryMaxSize:     1 << 20,
	})
	for name, open := range map[string]lua.LGFunction{
		lua.BaseLibName: lua.OpenBase, lua.StringLibName: lua.OpenString, lua.TabLibName: lua.OpenTable,
		lua.MathLibName: lua.OpenMath, lua.CoroutineLibName: lua.OpenCoroutine,
	} {
		L.Push(L.NewFunction(open))
		L.Push(lua.LString(name))
		L.Call(1, 0)
	}
	globals := L.G.Global
	var unwanted []lua.LValue
	globals.ForEach(func(name, _ lua.LValue) {
		if !slices.Contains(allowed, name.String()) {
			unwanted = append(unwanted, name)
		}
	})
	for _, name := range unwanted {
		globals.RawSet(name, lua.LNil)
	}

	replace := func(library string, functions map[string]lua.LGFunction) {
		table := globals
		if library != "" {
			table = globals.RawGetString(library).(*lua.LTable)
		}
		L.SetFuncs(table, functions)
	}
	original := func(library, name string) lua.LGFunction {
		return globals.RawGetString(library).(*lua.LTable).RawGetString(name).(*lua.LFunction).GFunction
	}
	replace("", map[string]lua.LGFunction{"print": printToLog, "tonumber": toNumber(globals.RawGetString("tonumber").(*lua.LFunction).GFunction)})
	replace("math", map[string]lua.LGFunction{"random": noRandom, "randomseed": noRandom})
	replace("string", map[string]lua.LGFunction{"format": format, "rep": repeat(original("string", "rep"))})
	globals.RawGetString("string").(*lua.LTable).RawSetString("dump", lua.LNil)
	replace("coroutine", map[string]lua.LGFunction{
		"create": create(original("coroutine", "create")),
		"resume": resume(original("coroutine", "resume")),
		"wrap":   wrap(original("coroutine", "wrap")),
		"yield":  yield,
	})
	return L
}

// openAll makes the functions that go past __index and __newindex work on all fields of a
// message, see unopened.
func (a *api) openAll(L *lua.LState) {
	for _, name := range []string{"next", "pairs", "rawget", "rawset"} {
		function := L.G.Global.RawGetString(name).(*lua.LFunction)
		original := function.GFunction
		function.GFunction = func(L *lua.LState) int {
			if table, ok := L.Get(1).(*lua.LTable); ok {
				a.fill(table)
			}
			return original(L)
		}
	}
}

// printToLog is print. It writes to the standard error, which is Blitz's log. The standard output
// belongs to the handshake at first.
func printToLog(L *lua.LState) int {
	words := make([]string, L.GetTop())
	for i := range words {
		words[i] = L.ToStringMeta(L.Get(i + 1)).String()
	}
	fmt.Fprintln(os.Stderr, strings.Join(words, "\t"))
	return 0
}

func noRandom(L *lua.LState) int {
	L.RaiseError("math.random would give other numbers on every run: use tick.random or blitz.Random")
	return 0
}

// toNumber makes tonumber take a blitz.integer, which it rounds.
func toNumber(original lua.LGFunction) lua.LGFunction {
	return func(L *lua.LState) int {
		if object, ok := L.Get(1).(*lua.LUserData); ok {
			if n, ok := object.Value.(integer); ok {
				L.Push(nearest(n.Int))
				return 1
			}
		}
		return original(L)
	}
}

func repeat(original lua.LGFunction) lua.LGFunction {
	return func(L *lua.LState) int {
		if text, count := L.CheckString(1), L.CheckNumber(2); float64(len(text))*float64(count) > maxText {
			L.RaiseError("string.rep makes at most %d bytes", maxText)
		}
		return original(L)
	}
}

// The VM gives a new coroutine a context that depends on the call it was made in,
// and a goroutine to watch that. A coroutine can outlive the call, so it gets the
// context of the call that resumes it instead.

func create(original lua.LGFunction) lua.LGFunction {
	return func(L *lua.LState) int {
		L.CheckFunction(1)
		ctx := L.RemoveContext()
		defer L.SetContext(ctx)
		return original(L)
	}
}

func resume(original lua.LGFunction) lua.LGFunction {
	return func(L *lua.LState) int {
		L.CheckThread(1).SetContext(L.Context())
		return original(L)
	}
}

func wrap(original lua.LGFunction) lua.LGFunction {
	created := create(original)
	return func(L *lua.LState) int {
		created(L)
		wrapped := L.Get(-1).(*lua.LFunction)
		thread := wrapped.Upvalues[0].Value()
		L.Push(L.NewClosure(func(L *lua.LState) int {
			L.ToThread(lua.UpvalueIndex(1)).SetContext(L.Context())
			return wrapped.GFunction(L)
		}, thread))
		return 1
	}
}

// yield checks what the VM does not: a yield inside of a function written in Go,
// such as pcall, would end that function and go on as if nothing had happened. In a
// metamethod or an iterator it cannot be told from here, and the VM ends the
// coroutine with an error of its own.
func yield(L *lua.LState) int {
	for level := 1; ; level++ {
		frame, ok := L.GetStack(level)
		if !ok {
			return -1 // This is how a function yields its arguments.
		}
		if _, err := L.GetInfo("S", frame, lua.LNil); err == nil && frame.What == "G" {
			L.RaiseError("cannot yield inside of pcall, xpcall, string.gsub or table.sort")
		}
	}
}

// directive is one placeholder of string.format, in the limits that Lua has.
var directive = regexp.MustCompile(`^%([-+ #0]*)([0-9]{0,2})(\.[0-9]{0,2})?([a-zA-Z])`)

// format is string.format. The one of the VM ignores missing arguments, prints
// integers of blitz wrongly, and has Go's meaning of %g and %q.
func format(L *lua.LState) int {
	text := L.CheckString(1)
	var out strings.Builder
	argument := 1
	for {
		before, after, found := strings.Cut(text, "%")
		out.WriteString(before)
		if !found {
			break
		}
		if strings.HasPrefix(after, "%") {
			out.WriteByte('%')
			text = after[1:]
			continue
		}
		parts := directive.FindStringSubmatch("%" + after)
		if parts == nil {
			L.RaiseError("invalid option in string.format near %q", "%"+after[:min(len(after), 10)])
		}
		text = after[len(parts[0])-1:]
		argument++
		if argument > L.GetTop() {
			L.ArgError(argument, "no value for "+parts[0])
		}
		out.WriteString(formatOne(L, argument, parts))
	}
	L.Push(lua.LString(out.String()))
	return 1
}

func formatOne(L *lua.LState, argument int, parts []string) string {
	value, verb := L.Get(argument), parts[4]
	layout := "%" + parts[1] + parts[2] + parts[3]
	switch verb {
	case "s":
		return fmt.Sprintf(layout+"s", L.ToStringMeta(value).String())
	case "q":
		return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", "\\\n", "\r", `\r`, "\x00", `\000`).Replace(L.CheckString(argument)) + `"`
	case "c":
		return string([]byte{byte(wholePart(L, argument).Int64())}) // #nosec G115 -- C cuts it off too
	case "d", "i":
		return fmt.Sprintf(layout+"d", wholePart(L, argument))
	case "o", "u", "x", "X":
		n := wholePart(L, argument)
		if n.Sign() < 0 { // C takes it as unsigned.
			n = new(big.Int).Add(n, new(big.Int).Lsh(big.NewInt(1), 64))
		}
		return fmt.Sprintf(layout+strings.Replace(verb, "u", "d", 1), n)
	case "e", "E", "f", "g", "G":
		if parts[3] == "" && strings.EqualFold(verb, "g") {
			layout += ".6"
		}
		if object, ok := value.(*lua.LUserData); ok {
			if n, ok := object.Value.(integer); ok {
				return fmt.Sprintf(layout+verb, float64(nearest(n.Int)))
			}
		}
		return fmt.Sprintf(layout+verb, float64(checkNumber(L, argument)))
	}
	L.RaiseError("invalid option %s in string.format", parts[0])
	return "" // Safety net: RaiseError does not return.
}

// wholePart returns an argument as an integer, without its fraction.
func wholePart(L *lua.LState, argument int) *big.Int {
	if object, ok := L.Get(argument).(*lua.LUserData); ok {
		if n, ok := object.Value.(integer); ok {
			return n.Int
		}
	}
	number := float64(checkNumber(L, argument))
	if math.IsNaN(number) || math.IsInf(number, 0) {
		L.ArgError(argument, "a whole number expected, not "+lua.LNumber(number).String())
	}
	n, _ := big.NewFloat(number).Int(nil)
	return n
}

// checkNumber returns an argument that is a number, or text that holds one.
func checkNumber(L *lua.LState, argument int) lua.LNumber {
	if text, ok := L.Get(argument).(lua.LString); ok {
		if number, err := strconv.ParseFloat(strings.TrimSpace(string(text)), 64); err == nil {
			return lua.LNumber(number)
		}
	}
	return L.CheckNumber(argument)
}
