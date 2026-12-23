package luaplugin

import (
	"context"
	"errors"
	"math/big"
	"strings"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/observiq/blitz/sdk/go/blitzplugin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	lua "github.com/yuin/gopher-lua"
)

const waitFor, tick = 20 * time.Second, time.Millisecond

// loops are ways to run forever that end once the time is up.
var loops = map[string]string{
	"loop":       `while true do end`,
	"pcall":      `while true do pcall(function() while true do end end) end`,
	"caught":     `return pcall(function() while true do end end)`, // The function returns without an error.
	"xpcall":     `xpcall(function() while true do end end, function() while true do end end)`,
	"coroutine":  `coroutine.wrap(function() while true do end end)()`,
	"resume":     `while true do coroutine.resume(coroutine.create(function() while true do end end)) end`,
	"sort":       `table.sort({3, 2, 1}, function() while true do end end)`,
	"gsub":       `string.gsub("aaa", "a", function() while true do end end)`,
	"metamethod": `local t = setmetatable({}, {__index = function() while true do end end}); return t.x`,
	"library":    `while true do string.rep("x", 1000000) end`,
	"find":       `while true do string.find(("a"):rep(100), "(a*)*b") end`,
}

// hooks calls each function of a plugin.
var hooks = map[string]func(context.Context, blitzplugin.Plugin) error{
	"initialize": func(ctx context.Context, p blitzplugin.Plugin) error {
		return p.Initialize(ctx, &blitzplugin.InitializeRequest{Snapshot: &blitzplugin.Snapshot{}})
	},
	"environment_changed": func(ctx context.Context, p blitzplugin.Plugin) error {
		return p.EnvironmentChanged(ctx, &blitzplugin.Snapshot{})
	},
	"produce": func(ctx context.Context, p blitzplugin.Plugin) error {
		return p.Producer.Produce(ctx, &blitzplugin.Tick{Time: time.Unix(0, 0), Random: blitzplugin.NewRandom(0)}, take)
	},
	"deliver": func(ctx context.Context, p blitzplugin.Plugin) error {
		return p.Output.Deliver(ctx, &blitzplugin.Batch{})
	},
	"translate": func(ctx context.Context, p blitzplugin.Plugin) error {
		return p.Translator.Translate(ctx, &blitzplugin.Batch{}, take)
	},
	"start": func(ctx context.Context, p blitzplugin.Plugin) error { return p.Effector.Start(ctx) },
	"stop":  func(ctx context.Context, p blitzplugin.Plugin) error { return p.Effector.Stop(ctx) },
	"contribute": func(ctx context.Context, p blitzplugin.Plugin) error {
		_, err := p.DatagenProvider.Contribute(ctx, &blitzplugin.ContributeRequest{Now: time.Unix(0, 0)})
		return err
	},
}

func take(_ *blitzplugin.Record, err error) error { return err }

// scriptOf returns a plugin whose functions all run body.
func scriptOf(body string) string {
	var source strings.Builder
	source.WriteString("local plugin = {name = 'x', produces = {}, delivers = {}, translates = {}, contributes = {}}\n")
	source.WriteString("local function record() return blitz.log_record{body = 'x', time_unix_nano = 1, resource = {['host.name'] = 'h', ['telemetry.source'] = 't'}} end\n")
	for name := range hooks {
		source.WriteString("function plugin:" + name + "(argument) " + body + " end\n")
	}
	return source.String() + "return plugin"
}

// result runs something that has to be stopped by the clock.
func result(t *testing.T, clock *clockwork.FakeClock, advance time.Duration, something func() error) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- something() }()
	require.NoError(t, clock.BlockUntilContext(t.Context(), 1))
	clock.Advance(advance)
	select {
	case err := <-done:
		return err
	case <-time.After(waitFor):
		require.Fail(t, "the script goes on")
		return nil
	}
}

func TestTimeoutInEveryFunction(t *testing.T) {
	for hook, call := range hooks {
		t.Run(hook, func(t *testing.T) {
			clock := clockwork.NewFakeClock()
			plugin, err := load("x.lua", []byte(scriptOf(loops["pcall"])), Options{Timeout: time.Minute}, clock)
			require.NoError(t, err)
			err = result(t, clock, time.Minute, func() error { return call(t.Context(), plugin) })
			assert.EqualError(t, err, "the script was stopped in "+hook+" because it ran for too long")
		})
	}
	t.Run("loading", func(t *testing.T) {
		clock := clockwork.NewFakeClock()
		err := result(t, clock, DefaultTimeout, func() error {
			_, err := load("x.lua", []byte(loops["pcall"]), Options{}, clock)
			return err
		})
		assert.EqualError(t, err, "the script was stopped in loading because it ran for too long")
	})
}

func TestTimeoutOfEveryLoop(t *testing.T) {
	for name, loop := range loops {
		t.Run(name, func(t *testing.T) {
			clock := clockwork.NewFakeClock()
			plugin, err := load("x.lua", []byte(scriptOf(loop)), Options{Stuck: func(string) { t.Error("stuck") }}, clock)
			require.NoError(t, err)
			err = result(t, clock, DefaultTimeout, func() error { return hooks["produce"](t.Context(), plugin) })
			assert.EqualError(t, err, "the script was stopped in produce because it ran for too long")
		})
	}
}

// After a timeout, the next call works.
func TestTimeoutIsNotTheEnd(t *testing.T) {
	clock := clockwork.NewFakeClock()
	// Only produce has an argument. The script cannot count its calls, since the
	// time may be up before its first instruction.
	plugin, err := load("x.lua", []byte(scriptOf(`while argument do end`)), Options{}, clock)
	require.NoError(t, err)
	require.Error(t, result(t, clock, DefaultTimeout, func() error { return hooks["produce"](t.Context(), plugin) }))
	require.NoError(t, hooks["start"](t.Context(), plugin))
}

// Blitz hears about the timeout only if it comes before its own.
func TestTimeoutIsBeforeTheDeadline(t *testing.T) {
	plugin, err := Load("x.lua", []byte(scriptOf(`while true do end`)), Options{})
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	assert.EqualError(t, hooks["start"](ctx, plugin), "the script was stopped in start because it ran for too long")
	assert.NoError(t, ctx.Err())
}

func TestCancelledCall(t *testing.T) {
	plugin, err := Load("x.lua", []byte(scriptOf(`argument:emit(record()) while true do end`)), Options{})
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	produce := func(ctx context.Context) error {
		return plugin.Producer.Produce(ctx, &blitzplugin.Tick{Time: time.Unix(0, 0), Random: blitzplugin.NewRandom(0)},
			func(*blitzplugin.Record, error) error { cancel(); return nil })
	}
	assert.ErrorIs(t, produce(ctx), context.Canceled)
	assert.ErrorIs(t, produce(ctx), context.Canceled, "it does not wait for the turn either")
}

func TestCancelledWhileWaitingForTheTurn(t *testing.T) {
	clock := clockwork.NewFakeClock()
	plugin, err := load("x.lua", []byte(scriptOf(loops["loop"])), Options{}, clock)
	require.NoError(t, err)
	done := make(chan error, 1)
	go func() { done <- hooks["produce"](t.Context(), plugin) }()
	require.NoError(t, clock.BlockUntilContext(t.Context(), 1)) // It has the turn now.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	assert.ErrorIs(t, hooks["deliver"](ctx, plugin), context.Canceled)
	clock.Advance(DefaultTimeout)
	assert.Error(t, <-done)
}

// The call was cancelled while emit waited, so the script gets the grace and no more.
func TestStoppedWhileWaiting(t *testing.T) {
	clock := clockwork.NewFakeClock()
	stuck := make(chan string, 1)
	r := &run{script: &script{clock: clock, stuck: func(hook string) { stuck <- hook }}, hook: "produce", left: time.Hour, done: make(chan struct{})}
	r.begin()
	r.pause()
	r.stop(context.Canceled)
	r.stop(errors.New("later"))
	r.begin()
	assert.ErrorIs(t, r.Err(), context.Canceled)
	clock.Advance(stopGrace)
	require.Eventually(t, func() bool { return len(stuck) == 1 }, waitFor, tick)

	_, hasDeadline := r.Deadline() // The VM asks for neither.
	assert.False(t, hasDeadline)
	assert.Nil(t, r.Value("key"))
}

// Nothing interrupts one long call of a library function. This one stands for a slow
// string.find, which the test of the program has.
func TestStuck(t *testing.T) {
	clock := clockwork.NewFakeClock()
	stuck, started, end := make(chan string, 1), make(chan struct{}), make(chan struct{})
	s := &script{state: newState(), turn: make(chan struct{}, 1), timeout: time.Minute, clock: clock, stuck: func(hook string) { stuck <- hook }}
	slow := s.state.NewFunction(func(*lua.LState) int {
		close(started)
		<-end
		return 0
	})
	done := make(chan error, 1)
	go func() { done <- s.call(t.Context(), "deliver", slow, nothing, ignore) }()
	<-started
	clock.Advance(time.Minute)
	// The second timer is there once the first has run.
	require.Eventually(t, func() bool {
		clock.Advance(stopGrace)
		return len(stuck) == 1
	}, waitFor, tick)
	assert.Equal(t, "deliver", <-stuck)
	close(end)
	assert.EqualError(t, <-done, "the script was stopped in deliver because it ran for too long")
}

// The time in which Blitz does not take a record is not the script's.
func TestWaitingIsNotRunning(t *testing.T) {
	clock := clockwork.NewFakeClock()
	plugin, err := load("x.lua", []byte(scriptOf(`argument:emit(record()) argument:emit(record())`)), Options{}, clock)
	require.NoError(t, err)
	emitted := 0
	require.NoError(t, plugin.Producer.Produce(t.Context(), &blitzplugin.Tick{Time: time.Unix(0, 0), Random: blitzplugin.NewRandom(0)},
		func(*blitzplugin.Record, error) error {
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
			defer cancel()
			assert.Error(t, clock.BlockUntilContext(ctx, 1), "no timer runs")
			clock.Advance(time.Hour)
			emitted++
			return nil
		}))
	assert.Equal(t, 2, emitted)
}

// Blitz may deliver a record before it takes the next one.
func TestDeliverWhileProduceWaits(t *testing.T) {
	plugin, err := Load("x.lua", []byte(`
local seen = {}
local function record(text)
  return blitz.log_record{body = text, time_unix_nano = 1, resource = {["host.name"] = "h", ["telemetry.source"] = "t"}}
end
return {name = "x", produces = {blitz.LOGS}, delivers = {blitz.LOGS},
  deliver = function(self, batch) seen[#seen + 1] = "delivered" end,
  produce = function(self, tick)
    for i = 1, 3 do
      tick:emit(record("x"))
      seen[#seen + 1] = "emitted"
    end
    return record(table.concat(seen, " "))
  end}`), Options{})
	require.NoError(t, err)
	var last *blitzplugin.Record
	require.NoError(t, plugin.Producer.Produce(t.Context(), &blitzplugin.Tick{Time: time.Unix(0, 0), Random: blitzplugin.NewRandom(0)},
		func(record *blitzplugin.Record, _ error) error {
			last = record
			return plugin.Output.Deliver(t.Context(), &blitzplugin.Batch{Records: []*blitzplugin.Record{record}})
		}))
	assert.Contains(t, string(last.GetPayload().GetValue()), "delivered emitted delivered emitted delivered emitted")
}

// Calls from many goroutines, for the race detector.
func TestOverlappingCalls(t *testing.T) {
	plugin, err := Load("x.lua", []byte(scriptOf(`
    count = (count or 0) + 1
    if argument and rawget(argument, "emit") then for i = 1, 5 do argument:emit(record()) end end
    local names = {} for name in pairs(self.environment or {}) do names[#names + 1] = name end`)), Options{})
	require.NoError(t, err)
	require.NoError(t, hooks["initialize"](t.Context(), plugin))
	const calls = 50
	done := make(chan error, 3*calls)
	for range calls {
		for _, hook := range []string{"produce", "deliver", "translate"} {
			go func() { done <- hooks[hook](t.Context(), plugin) }()
		}
	}
	for range 3 * calls {
		require.NoError(t, <-done)
	}
}

func TestScriptErrorOfAnotherKind(t *testing.T) {
	err := errors.New("other")
	assert.Equal(t, err, scriptError("produce", err))
}

func TestNearest(t *testing.T) {
	assert.Equal(t, lua.LNumber(1<<53), nearest(big.NewInt(1<<53+1)))
}
