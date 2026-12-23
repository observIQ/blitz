package luaplugin_test

import (
	"io"
	"os"
	"testing"

	"github.com/observiq/blitz/sdk/lua/luaplugin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Each of these could reach files, processes, other modules or the VM itself.
func TestNotInTheSandbox(t *testing.T) {
	for _, name := range []string{
		"os", "io", "package", "require", "module", "dofile", "loadfile", "load", "loadstring", "debug", "getfenv", "setfenv",
		"string.dump", "collectgarbage", "newproxy", "_printregs", "channel",
	} {
		assert.Equal(t, []any{"nil"}, values(t, "return line(type("+name+"))"), name)
	}
	// Nothing else is there, by any name.
	assert.Equal(t, []any{"_G _VERSION assert blitz coroutine error getmetatable ipairs math next pairs pcall print rawequal rawget " +
		"rawset select setmetatable string table tonumber tostring type unpack xpcall"}, values(t, `
  local names = {}
  for name in pairs(_G) do names[#names + 1] = name end
  table.sort(names)
  return line(table.concat(names, " "))`))
	assert.Equal(t, []any{"nil", "false", "false", "false", "false"}, values(t, `
  return {line(type(getmetatable("").__index.dump)), line(tostring(getmetatable(tick.random))),
    line(tostring(getmetatable(blitz))), line(tostring(getmetatable(self.environment))),
    line(tostring(getmetatable(blitz.integer("9007199254740993"))))}`))
}

func TestMathRandom(t *testing.T) {
	assert.Contains(t, failure(t, "return line(math.random())"), "use tick.random")
	assert.Contains(t, failure(t, "math.randomseed(1)"), "use tick.random")
}

// Under Blitz, the standard error is the log.
func TestPrint(t *testing.T) {
	before := os.Stderr
	read, write, err := os.Pipe()
	require.NoError(t, err)
	os.Stderr = write
	defer func() { os.Stderr = before }()
	_, err = luaplugin.Load("test.lua", []byte(`print("a", 1, nil, blitz.integer("9007199254740993")) print() return {}`), luaplugin.Options{})
	require.NoError(t, err)
	require.NoError(t, write.Close())
	printed, err := io.ReadAll(read)
	require.NoError(t, err)
	assert.Equal(t, "a\t1\tnil\t9007199254740993\n\n", string(printed))
}

func TestStringFormat(t *testing.T) {
	assert.Equal(t, []any{
		"a 5 5 -5 % 007 +3 1.50 1.5 1e+20 ff FF 17 A true", "ffffffffffffffff", "9007199254740993 1705311000000000000 1.70531e+18",
		"  x|x  |ab", "\"a\\\"b\\\\c\\\nd\\re\\000\"", "0.1 100000 1e+06", "3 12",
	}, values(t, `return {
    line(string.format("%s %d %i %d %% %03d %+d %.2f %g %g %x %X %o %c %s", "a", 5, 5.9, -5.9, 7, 3, 1.5, 1.5, 1e20, 255, 255, 15, 65, true)),
    line(string.format("%x", -1)),
    line(string.format("%d %s %g", blitz.integer("9007199254740993"), tick.time_unix_nano, tick.time_unix_nano)),
    line(string.format("%3s|%-3s|%.2s", "x", "x", "abc")),
    line(string.format("%q", 'a"b\\c\nd\re\0')),
    line(string.format("%g %g %g", 0.1, 100000, 1000000)),
    line(("%d %u"):format("3", 12)),
  }`))
	for source, want := range map[string]string{
		`string.format("%d")`:             "no value for %d",
		`string.format("%d", "x")`:        "number expected, got string",
		`string.format("%f", {})`:         "number expected, got table",
		`string.format("%d", 1/0)`:        "a whole number expected, not +Inf",
		`string.format("%y", 1)`:          "invalid option %y in string.format",
		`string.format("%", 1)`:           `invalid option in string.format near "%"`,
		`string.format("%123456789d", 1)`: `invalid option in string.format near "%123456789d"`,
	} {
		assert.Contains(t, failure(t, source), want, source)
	}
}

func TestStringRep(t *testing.T) {
	assert.Equal(t, []any{"ababab", "", int64(16 << 20)}, values(t, `
  return {line(string.rep("ab", 3)), line(("x"):rep(-1)), line(#("x"):rep(16 * 1024 * 1024))}`))
	assert.Contains(t, failure(t, `string.rep("x", 1e18)`), "string.rep makes at most 16777216 bytes")
	assert.Contains(t, failure(t, `("xx"):rep(8 * 1024 * 1024 + 1)`), "string.rep makes at most 16777216 bytes")
}

func TestToNumber(t *testing.T) {
	assert.Equal(t, []any{9007199254740992.0, int64(5), int64(255), "nil"}, values(t, `
  return {line(blitz.double(tonumber(blitz.integer("9007199254740993")))), line(tonumber("5")), line(tonumber("ff", 16)),
    line(tostring(tonumber({} and "x")))}`))
}

func TestCoroutines(t *testing.T) {
	host := start(t, `
local plugin = {name = "test", produces = {blitz.LOGS}}
local next_line = coroutine.wrap(function(first)
  while true do first = coroutine.yield("got " .. first) end
end)
local counter = coroutine.create(function()
  for i = 1, 3 do coroutine.yield(i) end
end)
function plugin:produce(tick)
  local ok, count = coroutine.resume(counter)
  return blitz.log_record{body = next_line(tostring(tick.index)) .. " " .. tostring(ok) .. " " .. tostring(count),
    time_unix_nano = 1, resource = {["host.name"] = "h", ["telemetry.source"] = "t"}}
end
return plugin`)
	require.NoError(t, host.Initialize(nil))
	// They go on in a later call, whose time limit then applies.
	for tick, want := range []string{"got 0 true 1", "got 1 true 2", "got 2 true 3", "got 3 true nil", "got 4 false can not resume a dead thread"} {
		records, err := host.Produce(uint64(tick)) // #nosec G115 -- small
		require.NoError(t, err)
		assert.Equal(t, []any{want}, bodies(t, records))
	}
	for _, source := range []string{
		`pcall(function() coroutine.yield(1) end)`,
		`table.sort({2, 1}, function() coroutine.yield(1) end)`,
		`string.gsub("a", "a", function() coroutine.yield(1) end)`,
	} {
		got := values(t, `
  local caught
  local ok, e = coroutine.resume(coroutine.create(function()
    local ok, e = pcall(function() `+source+` end)
    if not ok then error(e) end
  end))
  return line(tostring(e))`)
		if source[0] == 'p' { // The inner pcall has the error, and the outer one none.
			assert.Equal(t, []any{"nil"}, got)
			continue
		}
		assert.Contains(t, got[0], "cannot yield inside of", source)
	}
	// These fail less clearly, but the plugin goes on.
	broken := start(t, producer(`
  if tick.index % 2 == 1 then return line("fine") end
  local thread = coroutine.create(function()
    if tick.index == 0 then
      for _ in function() return coroutine.yield(1) end do end
    else
      return setmetatable({}, {__index = function() return coroutine.yield(1) end}).x
    end
  end)
  coroutine.resume(thread)
  coroutine.resume(thread)
  error("it went on")`))
	require.NoError(t, broken.Initialize(nil))
	for tick := range uint64(4) {
		records, err := broken.Produce(tick)
		if tick%2 == 0 {
			assert.ErrorContains(t, err, "runtime error")
			continue
		}
		require.NoError(t, err)
		assert.Equal(t, []any{"fine"}, bodies(t, records))
	}
	assert.Contains(t, failure(t, "coroutine.yield(1)"), "outside of a coroutine")
	assert.Contains(t, failure(t, "coroutine.create(5)"), "function expected")
	assert.Contains(t, failure(t, "coroutine.resume(5)"), "thread expected")
}
