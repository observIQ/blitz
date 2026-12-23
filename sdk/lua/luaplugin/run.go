package luaplugin

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/observiq/blitz/sdk/go/blitzplugin"
	lua "github.com/yuin/gopher-lua"
)

// stopGrace is how long a script that has to stop may go on. The VM looks before
// each instruction whether it has to, so only a function written in Go takes
// longer.
const stopGrace = time.Second

// script is a loaded script. Its VM runs one function at a time, and whoever
// holds the turn may touch it.
type script struct {
	state   *lua.LState
	turn    chan struct{} // has room for the one that holds it
	timeout time.Duration
	stuck   func(hook string)
	clock   clockwork.Clock

	api    *api        // in turn
	plugin *lua.LTable // in turn
	now    *run        // in turn
}

// call runs a function of the script on a thread of its own. The threads share
// all variables, but not the stack, so another call can run while this one waits
// in emit. prepare makes the arguments and finish gets the result, both in turn. A
// plugin does not need every function, so without one only prepare runs.
func (s *script) call(ctx context.Context, hook string, function *lua.LFunction,
	prepare func() ([]lua.LValue, error), finish func(lua.LValue) error) error {
	select {
	case s.turn <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-s.turn }()

	args, err := prepare()
	if err != nil || function == nil {
		return err
	}
	limit := s.timeout
	if deadline, ok := ctx.Deadline(); ok { // Leave time to report it.
		limit = min(limit, time.Until(deadline)*4/5)
	}
	thread, _ := s.state.NewThread()
	r := &run{script: s, hook: hook, thread: thread, left: limit, done: make(chan struct{})}
	thread.SetContext(r)
	thread.G.CurrentThread = thread
	s.now = r
	r.begin()
	defer context.AfterFunc(ctx, func() { r.stop(ctx.Err()) })()
	err = thread.CallByParam(lua.P{Fn: function, NRet: 1, Protect: true}, args...)
	r.pause()
	s.now = nil
	thread.G.CurrentThread = s.state

	if stopped := r.Err(); stopped != nil { // The script may have caught the error.
		return stopped
	}
	if err != nil {
		return scriptError(hook, err)
	}
	if r.lost != nil {
		return r.lost
	}
	return finish(thread.Get(-1))
}

// scriptError turns what a script raised into an error for the SDK.
func scriptError(hook string, err error) error {
	raised := &lua.ApiError{}
	if !errors.As(err, &raised) {
		return err // Safety net: the VM has no other errors.
	}
	if object, ok := raised.Object.(*lua.LUserData); ok {
		if failure, ok := object.Value.(*failure); ok {
			return blitzplugin.Errorf(failure.code, "%s", failure.message)
		}
	}
	// gRPC cannot send text that is not valid UTF-8.
	text := strings.ToValidUTF8(raised.Object.String(), "\uFFFD")
	if hook == loading {
		return errors.New(text) // The caller ends the program with it.
	}
	slog.Error("the script failed", "function", hook, "error", text, "stack", raised.StackTrace)
	return errors.New(text)
}

// run is one call of a function of the script. For the VM it is a context, whose
// end stops the script. A context.Context of the standard library cannot pause.
type run struct {
	script *script
	hook   string
	thread *lua.LState
	done   chan struct{}
	lost   error // the first one of emit, in turn. The script may have caught it.

	mu      sync.Mutex
	running bool          // rather than waiting in emit or finished
	left    time.Duration // of the time limit, when since
	since   time.Time
	timer   clockwork.Timer // the time limit, or the grace once stopped
	reason  error           // why it was stopped
}

var _ context.Context = (*run)(nil)

func (r *run) Deadline() (time.Time, bool) { return time.Time{}, false }
func (r *run) Done() <-chan struct{}       { return r.done }
func (r *run) Value(any) any               { return nil }

func (r *run) Err() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.reason
}

// begin lets the time run.
func (r *run) begin() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.running, r.since = true, r.script.clock.Now()
	if r.reason != nil {
		r.timer = r.script.clock.AfterFunc(stopGrace, r.checkStuck)
		return
	}
	r.timer = r.script.clock.AfterFunc(r.left, r.checkTime)
}

// pause stops the time.
func (r *run) pause() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.running = false
	r.timer.Stop()
	r.left -= r.script.clock.Since(r.since)
}

func (r *run) checkTime() {
	r.mu.Lock()
	running := r.running // The timer may have ended just before a pause.
	r.mu.Unlock()
	if running {
		r.stop(fmt.Errorf("the script was stopped in %s because it ran for too long", r.hook))
	}
}

func (r *run) checkStuck() {
	r.mu.Lock()
	running := r.running
	r.mu.Unlock()
	if running && r.script.stuck != nil {
		r.script.stuck(r.hook)
	}
}

// stop makes the VM raise an error before every further instruction, so the script
// cannot catch it and go on.
func (r *run) stop(reason error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.reason != nil {
		return
	}
	r.reason = reason
	close(r.done)
	if r.running {
		r.timer.Stop()
		r.timer = r.script.clock.AfterFunc(stopGrace, r.checkStuck)
	}
}

// wait runs something that waits for Blitz, and gives other calls the turn
// meanwhile. Otherwise a plugin that both produces and delivers could hang: Blitz
// may deliver a record before it takes the next one.
func (r *run) wait(L *lua.LState, something func() error) error {
	if L != r.thread {
		return errors.New("emit does not work inside of a coroutine")
	}
	s := r.script
	r.pause()
	<-s.turn
	err := something()
	s.turn <- struct{}{} // Without ctx, because the script goes on in any case.
	s.now, L.G.CurrentThread = r, L
	r.begin()
	return err
}
