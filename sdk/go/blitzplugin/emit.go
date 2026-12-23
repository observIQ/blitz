package blitzplugin

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"

	pluginv1 "github.com/observiq/blitz/proto/blitz/plugin/v1"
	"google.golang.org/protobuf/proto"
)

const (
	// maxPartSize is what a message with records stays below. The host reads more,
	// but the contract asks for it.
	maxPartSize = 4 << 20
	// recordFraming is what a record takes in a message besides its own bytes: a tag
	// of one byte, and a length of up to four.
	recordFraming = 5
)

// emitter groups records into messages.
type emitter struct {
	ctx     context.Context
	allowed []string // type URLs
	send    func(*pluginv1.GenerateResponse) error

	mu   sync.Mutex
	part *pluginv1.GenerateResponse
	size int
	err  error // the first one
}

func newEmitter(ctx context.Context, allowed []string, send func(*pluginv1.GenerateResponse) error) *emitter {
	return &emitter{ctx: ctx, allowed: allowed, send: send, part: &pluginv1.GenerateResponse{}}
}

// run calls a function of the plugin with an Emit for it. Records from before an
// error are sent, because they count.
func (e *emitter) run(function func(Emit) error) error {
	err := guard(func() error { return function(e.emit) })
	e.mu.Lock()
	defer e.mu.Unlock()
	if err == nil {
		err = e.err
	}
	if e.ctx.Err() == nil {
		if sent := e.flush(); err == nil {
			err = sent
		}
	}
	e.err = errors.New("the function that emit was for has returned")
	return err
}

func (e *emitter) emit(record *Record, err error) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.err != nil {
		return e.err
	}
	if err == nil {
		err = e.add(record)
	}
	e.err = err
	return err
}

func (e *emitter) add(record *Record) error {
	if err := e.ctx.Err(); err != nil {
		return err
	}
	if url := record.GetPayload().GetTypeUrl(); !slices.Contains(e.allowed, url) {
		return fmt.Errorf("the plugin emitted a record of undeclared type %q", url)
	}
	size := proto.Size(record) + recordFraming
	if size >= maxPartSize {
		return fmt.Errorf("a record of %d bytes is too large: a message has to be below 4 MiB", size)
	}
	if e.size+size >= maxPartSize {
		if err := e.flush(); err != nil {
			return err
		}
	}
	e.part.Records = append(e.part.Records, record)
	e.size += size
	return nil
}

func (e *emitter) flush() error {
	if len(e.part.Records) == 0 {
		return nil
	}
	part := e.part
	e.part, e.size = &pluginv1.GenerateResponse{}, 0
	return e.send(part)
}
