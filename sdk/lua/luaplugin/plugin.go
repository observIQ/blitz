// Package luaplugin runs a Lua script as a Blitz plugin. The program
// sdk/lua/cmd/blitz-lua is built on it, and sdk/lua/README.md is the guide for
// authors of scripts.
//
// The script sees tables and functions, and package blitzplugin does everything
// that is about Blitz: the process, the protocol and the checks.
package luaplugin

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/observiq/blitz/sdk/go/blitzplugin"
	lua "github.com/yuin/gopher-lua"
	"github.com/yuin/gopher-lua/parse"
)

// loading stands for the name of a function while the script itself runs.
const loading = "loading"

// DefaultTimeout is how long a function of a script may run. Blitz waits for at
// least 30 seconds, except when it stops.
const DefaultTimeout = 20 * time.Second

// Options are settings for running a script.
type Options struct {
	// Timeout limits each call of a function of the script, and loading it. The time
	// in which the script waits for Blitz to take a record does not count. 0 is
	// DefaultTimeout.
	Timeout time.Duration
	// Stuck, if set, is called when a function of the script has been told to stop
	// and still runs a second later. That happens in a long call of a library
	// function such as string.find, which nothing can interrupt. The program should
	// exit then, because the plugin takes no more calls.
	Stuck func(function string)
}

// Load runs a script and returns the plugin that it describes. The name of the
// script is for messages.
func Load(name string, source []byte, options Options) (blitzplugin.Plugin, error) {
	return load(name, source, options, clockwork.NewRealClock())
}

func load(name string, source []byte, options Options, clock clockwork.Clock) (blitzplugin.Plugin, error) {
	none := blitzplugin.Plugin{}
	if options.Timeout < 0 {
		return none, fmt.Errorf("the timeout has to be positive, not %v", options.Timeout)
	}
	if options.Timeout == 0 {
		options.Timeout = DefaultTimeout
	}
	s := &script{state: newState(), turn: make(chan struct{}, 1), timeout: options.Timeout, stuck: options.Stuck, clock: clock}
	s.api = newAPI(s.state)
	s.api.openAll(s.state)

	if bytes.HasPrefix(source, []byte("#")) { // The line with which a system finds the runner.
		source = append([]byte("--"), source...)
	}
	chunk, err := parse.Parse(bytes.NewReader(source), name)
	if err != nil {
		return none, fmt.Errorf("the script cannot be read: %w", err)
	}
	if err := checkLiterals(name, reflect.ValueOf(chunk)); err != nil {
		return none, err
	}
	compiled, err := lua.Compile(chunk, name)
	if err != nil {
		return none, fmt.Errorf("the script cannot be read: %w", err)
	}
	var plugin blitzplugin.Plugin
	err = s.call(context.Background(), loading, s.state.NewFunctionFromProto(compiled), nothing, func(returned lua.LValue) error {
		table, ok := returned.(*lua.LTable)
		if !ok {
			return fmt.Errorf("the script has to end with return and the table of its plugin, but it returned %s", describeValue(returned))
		}
		s.plugin = table
		plugin, err = s.describe()
		return err
	})
	return plugin, err
}

// describe reads what the plugin declares. The Go SDK checks the values.
func (s *script) describe() (blitzplugin.Plugin, error) {
	var errs []error
	note := func(name string, err error) {
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", name, err))
		}
	}
	text := func(name string) string {
		value := s.plugin.RawGetString(name)
		if value == lua.LNil {
			return ""
		}
		text, err := toText(value)
		note(name, err)
		return text
	}
	function := func(name string) *lua.LFunction {
		value := s.plugin.RawGetString(name)
		function, ok := value.(*lua.LFunction)
		if !ok && value != lua.LNil {
			note(name, fmt.Errorf("%s is not a function", describeValue(value)))
		}
		return function
	}
	// declared reports whether the plugin has a capability, which takes a function
	// and a list.
	declared := func(name, attribute string) (*lua.LFunction, bool) {
		function := function(name)
		if (function != nil) != (s.plugin.RawGetString(attribute) != lua.LNil) {
			errs = append(errs, fmt.Errorf("%s() and %s belong together, but the plugin has only one of them", name, attribute))
			return nil, false
		}
		return function, function != nil
	}

	plugin := blitzplugin.Plugin{Name: text("name"), Version: text("version")}
	plugin.Initialize = s.initialize(function("initialize"))
	plugin.EnvironmentChanged = s.environmentChanged(function("environment_changed"))
	if function, ok := declared("produce", "produces"); ok {
		urls, err := toList(s.plugin.RawGetString("produces"), toText)
		note("produces", err)
		plugin.Producer = &blitzplugin.Producer{Produces: urls, Produce: s.produce(function)}
	}
	if function, ok := declared("deliver", "delivers"); ok {
		urls, err := toList(s.plugin.RawGetString("delivers"), toText)
		note("delivers", err)
		plugin.Output = &blitzplugin.Output{Delivers: urls, Deliver: s.deliver(function)}
	}
	if function, ok := declared("translate", "translates"); ok {
		pairs, err := toList(s.plugin.RawGetString("translates"), toTranslation)
		note("translates", err)
		plugin.Translator = &blitzplugin.Translator{Translates: pairs, Translate: s.translate(function)}
	}
	start, stop := function("start"), function("stop")
	if (start != nil) != (stop != nil) {
		errs = append(errs, errors.New("an Effector needs both start() and stop()"))
	} else if start != nil {
		plugin.Effector = &blitzplugin.Effector{Start: s.simple("start", start), Stop: s.simple("stop", stop)}
	}
	if function, ok := declared("contribute", "contributes"); ok {
		claims, err := toList(s.plugin.RawGetString("contributes"), toClaim)
		note("contributes", err)
		plugin.DatagenProvider = &blitzplugin.DatagenProvider{Contributes: claims, Contribute: s.contribute(function)}
	}
	return plugin, errors.Join(errs...)
}

func toTranslation(value lua.LValue) (blitzplugin.Translation, error) {
	pair, err := toList(value, toText)
	if err == nil && len(pair) != 2 {
		err = errors.New("a translation is a list of two type URLs, from and to")
	}
	if err != nil {
		return blitzplugin.Translation{}, err
	}
	return blitzplugin.Translation{From: pair[0], To: pair[1]}, nil
}

func toClaim(value lua.LValue) (blitzplugin.Claim, error) {
	if object, ok := value.(*lua.LUserData); ok {
		if c, ok := object.Value.(claim); ok {
			return c.Claim, nil
		}
	}
	return blitzplugin.Claim{}, fmt.Errorf("%s is not a claim: use blitz.Claim.add or blitz.Claim.override", describeValue(value))
}

func nothing() ([]lua.LValue, error) { return nil, nil }
func ignore(lua.LValue) error        { return nil }

// simple returns a function without arguments or result.
func (s *script) simple(name string, function *lua.LFunction) func(context.Context) error {
	return func(ctx context.Context) error {
		return s.call(ctx, name, function, func() ([]lua.LValue, error) { return []lua.LValue{s.plugin}, nil }, ignore)
	}
}

func (s *script) initialize(function *lua.LFunction) func(context.Context, *blitzplugin.InitializeRequest) error {
	return func(ctx context.Context, req *blitzplugin.InitializeRequest) error {
		return s.call(ctx, "initialize", function, func() ([]lua.LValue, error) {
			config, err := s.api.configTable(req.Config.Map())
			if err != nil {
				return nil, blitzplugin.ConfigErrorf("the configuration is wrong: %w", err)
			}
			s.plugin.RawSetString("config", config)
			s.plugin.RawSetString("seed", s.api.int64Value(req.Seed))
			s.setSnapshot(req.Snapshot)
			return []lua.LValue{s.plugin}, nil
		}, ignore)
	}
}

func (s *script) environmentChanged(function *lua.LFunction) func(context.Context, *blitzplugin.Snapshot) error {
	return func(ctx context.Context, snapshot *blitzplugin.Snapshot) error {
		return s.call(ctx, "environment_changed", function, func() ([]lua.LValue, error) {
			s.setSnapshot(snapshot)
			return []lua.LValue{s.plugin}, nil
		}, ignore)
	}
}

func (s *script) setSnapshot(snapshot *blitzplugin.Snapshot) {
	table := s.api.snapshotTable(snapshot)
	s.plugin.RawSetString("snapshot", table)
	s.plugin.RawSetString("environment", table.RawGetString("environment"))
}

// emitting calls a function that gives records, and emits them. It returns the ones
// from its result once the script no longer has the turn.
func (s *script) emitting(ctx context.Context, name string, function *lua.LFunction, emit blitzplugin.Emit, argument func() *lua.LTable) error {
	var records []*blitzplugin.Record
	err := s.call(ctx, name, function, func() ([]lua.LValue, error) {
		table := argument()
		s.api.method(table, "emit", func(L *lua.LState) int {
			record, err := toRecord(L.Get(2))
			if err == nil {
				err = s.now.wait(L, func() error { return emit(record, nil) })
			}
			if err != nil {
				s.now.lost = cmp.Or(s.now.lost, err)
				raise(L, err)
			}
			return 0
		})
		return []lua.LValue{s.plugin, table}, nil
	}, func(result lua.LValue) (err error) {
		if records, err = toRecords(result); err != nil {
			err = fmt.Errorf("%s has to return records: %w", name, err)
		}
		return err
	})
	if err != nil {
		return err
	}
	for _, record := range records {
		if err := emit(record, nil); err != nil {
			return err
		}
	}
	return nil
}

func (s *script) produce(function *lua.LFunction) func(context.Context, *blitzplugin.Tick, blitzplugin.Emit) error {
	return func(ctx context.Context, tick *blitzplugin.Tick, emit blitzplugin.Emit) error {
		return s.emitting(ctx, "produce", function, emit, func() *lua.LTable {
			table := s.api.strict("a tick", s.state.NewTable())
			table.RawSetString("index", s.api.uint64Value(tick.Index))
			table.RawSetString("time_unix_nano", s.api.nanoseconds(tick.Time))
			table.RawSetString("random", s.api.random(tick.Random))
			return table
		})
	}
}

func (s *script) deliver(function *lua.LFunction) func(context.Context, *blitzplugin.Batch) error {
	return func(ctx context.Context, batch *blitzplugin.Batch) error {
		return s.call(ctx, "deliver", function, func() ([]lua.LValue, error) {
			return []lua.LValue{s.plugin, s.batchTable(batch)}, nil
		}, ignore)
	}
}

func (s *script) translate(function *lua.LFunction) func(context.Context, *blitzplugin.Batch, blitzplugin.Emit) error {
	return func(ctx context.Context, batch *blitzplugin.Batch, emit blitzplugin.Emit) error {
		return s.emitting(ctx, "translate", function, emit, func() *lua.LTable { return s.batchTable(batch) })
	}
}

func (s *script) batchTable(batch *blitzplugin.Batch) *lua.LTable {
	table := s.api.strict("a batch", s.state.NewTable())
	records := s.state.CreateTable(len(batch.Records), 0)
	for _, record := range batch.Records {
		records.Append(s.api.object(s.api.records, record))
	}
	table.RawSetString("records", records)
	table.RawSetString("from_type_url", lua.LString(batch.Translation.From))
	table.RawSetString("to_type_url", lua.LString(batch.Translation.To))
	s.api.method(table, "reject", func(L *lua.LState) int {
		position, err := toInt64(L.CheckAny(2))
		if err == nil && (position < 1 || position > int64(len(batch.Records))) {
			err = fmt.Errorf("the batch has %d records and none at %d", len(batch.Records), position)
		}
		if err != nil {
			raise(L, err)
		}
		batch.Reject(int(position)-1, strings.ToValidUTF8(L.CheckString(3), "\uFFFD")) // #nosec G115 -- checked above
		return 0
	})
	return table
}

func (s *script) contribute(function *lua.LFunction) func(context.Context, *blitzplugin.ContributeRequest) (*blitzplugin.Contribution, error) {
	return func(ctx context.Context, req *blitzplugin.ContributeRequest) (contribution *blitzplugin.Contribution, err error) {
		err = s.call(ctx, "contribute", function, func() ([]lua.LValue, error) {
			table, err := s.api.requestTable(req)
			return []lua.LValue{s.plugin, table}, err
		}, func(result lua.LValue) error {
			if object, ok := result.(*lua.LUserData); ok {
				if c, ok := object.Value.(contributed); ok {
					contribution = c.Contribution
					return nil
				}
			}
			return fmt.Errorf("contribute has to return a blitz.contribution, not %s", describeValue(result))
		})
		return contribution, err
	}
}
