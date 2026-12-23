package luaplugin

import (
	"fmt"
	"math"
	"math/big"
	"reflect"
	"strings"

	lua "github.com/yuin/gopher-lua"
	"github.com/yuin/gopher-lua/ast"
)

// maxExact is the largest integer up to which a double holds every one.
const maxExact = 1 << 53

var (
	minInteger = big.NewInt(math.MinInt64)
	maxInteger = new(big.Int).SetUint64(math.MaxUint64)
)

// integer is a whole number that a Lua number cannot hold. A script sees whole
// numbers up to 2^53 as Lua numbers and only larger ones as this. So there is one
// form for each value, and comparing for equality works.
type integer struct{ *big.Int }

// integerValue returns the form in which a script sees a whole number.
func (a *api) integerValue(n *big.Int) lua.LValue {
	if n.IsInt64() && n.Int64() >= -maxExact && n.Int64() <= maxExact {
		return lua.LNumber(n.Int64())
	}
	return a.object(a.integers, integer{n})
}

func (a *api) int64Value(n int64) lua.LValue   { return a.integerValue(big.NewInt(n)) }
func (a *api) uint64Value(n uint64) lua.LValue { return a.integerValue(new(big.Int).SetUint64(n)) }

// toInteger reads a whole number. It refuses a Lua number beyond 2^53, which may have
// been rounded. 2^53 itself may be too, but it is also the form of the exact value.
func toInteger(value lua.LValue) (*big.Int, error) {
	switch v := value.(type) {
	case lua.LNumber:
		f := float64(v)
		if f != math.Trunc(f) || math.IsInf(f, 0) {
			return nil, fmt.Errorf("%v is not a whole number", f)
		}
		if math.Abs(f) > maxExact {
			return nil, fmt.Errorf("%v is beyond 2^53, so it may have been rounded: use blitz.integer", f)
		}
		return big.NewInt(int64(f)), nil
	case *lua.LUserData:
		if n, ok := v.Value.(integer); ok {
			return n.Int, nil
		}
	}
	return nil, fmt.Errorf("%s is not a whole number", describeValue(value))
}

func toInt64(value lua.LValue) (int64, error) {
	n, err := toInteger(value)
	if err == nil && !n.IsInt64() {
		err = fmt.Errorf("%v is too large for a signed 64-bit integer", n)
	}
	if err != nil {
		return 0, err
	}
	return n.Int64(), nil
}

// toUint reads a whole number from 0 to 2^bits - 1.
func toUint(value lua.LValue, bits int) (uint64, error) {
	n, err := toInteger(value)
	if err == nil && (n.Sign() < 0 || n.BitLen() > bits) {
		err = fmt.Errorf("%v is not from 0 to 2^%d - 1", n, bits)
	}
	if err != nil {
		return 0, err
	}
	return n.Uint64(), nil
}

// toBits reads a whole number as 64 bits, a negative one as its two's complement.
func toBits(value lua.LValue) (uint64, error) {
	n, err := toInteger(value)
	if err != nil {
		return 0, err
	}
	if n.Sign() < 0 {
		return uint64(n.Int64()), nil // #nosec G115 -- the two's complement is meant
	}
	return n.Uint64(), nil
}

// newInteger is blitz.integer. It takes text too, for what cannot be written as a
// Lua number.
func (a *api) newInteger(L *lua.LState) int {
	value := L.CheckAny(1)
	if text, ok := value.(lua.LString); ok {
		n, ok := new(big.Int).SetString(string(text), 10)
		if !ok {
			L.RaiseError("%q is not a whole number", string(text))
		}
		L.Push(a.checkRange(L, n))
		return 1
	}
	n, err := toInteger(value)
	if err != nil {
		raise(L, err)
	}
	L.Push(a.integerValue(n))
	return 1
}

func (a *api) checkRange(L *lua.LState, n *big.Int) lua.LValue {
	if n.Cmp(minInteger) < 0 || n.Cmp(maxInteger) > 0 {
		L.RaiseError("%v does not fit in 64 bits", n)
	}
	return a.integerValue(n)
}

// integerMethods returns the metatable that makes operators work.
func (a *api) integerMethods(L *lua.LState) *lua.LTable {
	operands := func(L *lua.LState) (x, y *big.Int) {
		x, err := toInteger(L.Get(1))
		if err == nil {
			y, err = toInteger(L.Get(2))
		}
		if err != nil {
			raise(L, err)
		}
		return x, y
	}
	arithmetic := func(calculate func(z, x, y *big.Int)) lua.LGFunction {
		return func(L *lua.LState) int {
			x, y := operands(L)
			z := new(big.Int)
			calculate(z, x, y)
			L.Push(a.checkRange(L, z))
			return 1
		}
	}
	// Division rounds down, as the remainder of Lua expects.
	divide := func(quotient bool) lua.LGFunction {
		return func(L *lua.LState) int {
			x, y := operands(L)
			if y.Sign() == 0 {
				L.RaiseError("division by zero")
			}
			q, m := new(big.Int).QuoRem(x, y, new(big.Int))
			if m.Sign() != 0 && m.Sign() != y.Sign() {
				q.Sub(q, big.NewInt(1))
				m.Add(m, y)
			}
			if quotient {
				m = q
			}
			L.Push(a.checkRange(L, m))
			return 1
		}
	}
	compare := func(holds func(int) bool) lua.LGFunction {
		return func(L *lua.LState) int {
			x, y := operands(L)
			L.Push(lua.LBool(holds(x.Cmp(y))))
			return 1
		}
	}
	return L.SetFuncs(L.NewTable(), map[string]lua.LGFunction{
		"__add": arithmetic(func(z, x, y *big.Int) { z.Add(x, y) }),
		"__sub": arithmetic(func(z, x, y *big.Int) { z.Sub(x, y) }),
		"__mul": arithmetic(func(z, x, y *big.Int) { z.Mul(x, y) }),
		"__div": divide(true),
		"__mod": divide(false),
		"__eq":  compare(func(c int) bool { return c == 0 }),
		"__lt":  compare(func(c int) bool { return c < 0 }),
		"__le":  compare(func(c int) bool { return c <= 0 }),
		"__unm": func(L *lua.LState) int {
			L.Push(a.checkRange(L, new(big.Int).Neg(L.CheckUserData(1).Value.(integer).Int)))
			return 1
		},
		"__tostring": func(L *lua.LState) int {
			L.Push(lua.LString(L.CheckUserData(1).Value.(integer).String()))
			return 1
		},
		"__concat": func(L *lua.LState) int {
			x, y := L.Get(1), L.Get(2)
			left, ok1 := joinable(x)
			right, ok2 := joinable(y)
			if !ok1 || !ok2 { // The VM says the same about other values.
				L.RaiseError("cannot perform concat operation between %s and %s", x.Type(), y.Type())
			}
			L.Push(lua.LString(left + right))
			return 1
		},
	})
}

// joinable returns the text of what the operator .. takes: text, a number or an integer.
func joinable(value lua.LValue) (string, bool) {
	if object, ok := value.(*lua.LUserData); ok {
		n, ok := object.Value.(integer)
		if !ok {
			return "", false
		}
		return n.String(), true
	}
	return lua.LVAsString(value), lua.LVCanConvToString(value)
}

// readNumber returns what the VM makes of a number in the source. It turns what it cannot
// read into NaN.
func readNumber(number *ast.NumberExpr) float64 {
	chunk, err := lua.Compile([]ast.Stmt{&ast.ReturnStmt{Exprs: []ast.Expr{number}}}, "")
	if err == nil && len(chunk.Constants) == 1 {
		if value, ok := chunk.Constants[0].(lua.LNumber); ok {
			return float64(value)
		}
	}
	return math.NaN() // Safety net: the VM keeps every number as a constant.
}

// checkLiteral refuses a number that the VM cannot read, and a whole one that it would
// round or take for another. With a point or an exponent, a number beyond 64 bits stands
// for the nearest double.
func checkLiteral(number *ast.NumberExpr) error {
	text, value := strings.TrimSpace(number.Value), readNumber(number)
	exact, isWhole := new(big.Int), false
	if digits, isHex := strings.CutPrefix(strings.ToLower(text), "0x"); isHex {
		exact, isWhole = exact.SetString(digits, 16)
	} else if ratio, ok := new(big.Rat).SetString(text); ok && ratio.IsInt() {
		exact, isWhole = ratio.Num(), true
	}
	advice := ""
	if isWhole && exact.Cmp(maxInteger) <= 0 {
		advice = fmt.Sprintf(": use blitz.integer(%q)", exact.String())
	}
	if math.IsNaN(value) {
		return fmt.Errorf("the runner cannot read the number %s%s", text, advice)
	}
	if !isWhole || new(big.Rat).SetFloat64(value).Cmp(new(big.Rat).SetInt(exact)) == 0 {
		return nil
	}
	if _, accuracy := new(big.Float).SetInt(exact).Float64(); accuracy == big.Exact {
		return fmt.Errorf("leading zeros make another number of %s: write it without them", exact)
	}
	if advice == "" && strings.ContainsAny(text, ".eE") {
		return nil
	}
	return fmt.Errorf("a Lua number cannot hold %s%s", text, advice)
}

// checkLiterals applies checkLiteral to every number in the source.
func checkLiterals(name string, node reflect.Value) error {
	switch node.Kind() {
	case reflect.Interface, reflect.Pointer:
		if node.IsNil() {
			return nil
		}
		if number, ok := node.Interface().(*ast.NumberExpr); ok {
			if err := checkLiteral(number); err != nil {
				return fmt.Errorf("%s:%d: %w", name, number.Line(), err)
			}
			return nil
		}
		return checkLiterals(name, node.Elem())
	case reflect.Slice:
		for i := range node.Len() {
			if err := checkLiterals(name, node.Index(i)); err != nil {
				return err
			}
		}
	case reflect.Struct:
		for i := range node.NumField() {
			if !node.Type().Field(i).IsExported() {
				continue
			}
			if err := checkLiterals(name, node.Field(i)); err != nil {
				return err
			}
		}
	}
	return nil
}
