package plugins

import (
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/observiq/blitz/coordination"
	"github.com/observiq/blitz/internal/envshare"
	"github.com/observiq/blitz/internal/pluginhost"
	pluginv1 "github.com/observiq/blitz/proto/blitz/plugin/v1"
	"go.uber.org/zap"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// Mesh is what plugins learn about the other instances of the simulation. A
// coordination.Node is one.
type Mesh interface {
	// Snapshot returns the instances that are members now.
	Snapshot() []coordination.Member
	// Watch returns a channel that signals each change of the members, until cancel.
	Watch() (changed <-chan struct{}, cancel func())
}

const (
	changeDelivered = "updated the environment of a plugin"
	changeFailed    = "a plugin did not take the changed environment"

	// The pauses after a failed change double up to the longest. That one is long
	// because the plugin can do nothing else while it has a change.
	firstPause   = time.Second
	longestPause = 5 * time.Minute
)

// contexts holds the newest EnvironmentContext. One goroutine replaces it and each
// plugin has one that delivers it, so a slow plugin skips what it missed and holds
// up nobody.
type contexts struct {
	mu       sync.Mutex
	newest   *pluginv1.EnvironmentContext // never changed, only replaced
	replaced chan struct{}                // closed when newest is no longer the newest
}

func newContexts(first *pluginv1.EnvironmentContext) *contexts {
	return &contexts{newest: first, replaced: make(chan struct{})}
}

func (c *contexts) now() (newest *pluginv1.EnvironmentContext, replaced <-chan struct{}) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.newest, c.replaced
}

// replace makes next the newest one, with the next revision.
func (c *contexts) replace(next *pluginv1.EnvironmentContext) {
	c.mu.Lock()
	defer c.mu.Unlock()
	next.Revision = c.newest.GetRevision() + 1
	c.newest = next
	close(c.replaced)
	c.replaced = make(chan struct{})
}

// run is one run of one instance.
type run struct {
	instance    string
	incarnation uint64
}

// withPeers returns a copy of env that names this instance and the others that share
// the environment, and says which runs of them these are. The environment itself is
// the same for the whole run, so both use the same one.
func withPeers(env *pluginv1.EnvironmentContext, members []coordination.Member) (*pluginv1.EnvironmentContext, []run) {
	out := &pluginv1.EnvironmentContext{}
	env.ProtoReflect().Range(func(field protoreflect.FieldDescriptor, value protoreflect.Value) bool {
		out.ProtoReflect().Set(field, value)
		return true
	})
	out.PeerInstances = nil
	for _, m := range members {
		if m.Self {
			out.Instance = m.Instance
		}
	}
	var runs []run
	for _, m := range envshare.Sharing(members) {
		out.PeerInstances = append(out.PeerInstances, m.Instance)
		runs = append(runs, run{m.Instance, m.Incarnation})
	}
	return out, runs
}

// watch returns the contexts that follow from env and the mesh, and keeps them up to
// date until life ends. A nil mesh never changes.
func (s *Set) watch(env *pluginv1.EnvironmentContext, mesh Mesh) *contexts {
	if mesh == nil {
		return newContexts(env)
	}
	// Watching first means that no change is missed after the first look.
	changed, cancel := mesh.Watch()
	first, runs := withPeers(env, mesh.Snapshot())
	c := newContexts(first)
	s.background.Go(func() {
		defer cancel()
		for {
			select {
			case <-s.life.Done():
				return
			case <-changed:
			}
			// Most signals are about something else, such as the rates that
			// instances share.
			next, now := withPeers(env, mesh.Snapshot())
			if !slices.Equal(now, runs) {
				runs = now
				c.replace(next)
			}
		}
	})
	return c
}

// follow gives a running plugin each new context until life ends or the plugin does.
// The plugin has the one with the given revision.
func (s *Set) follow(p *Plugin, c *contexts, revision uint64) {
	logger := s.logger.With(zap.String("plugin", p.Name()))
	pause := firstPause
	for {
		newest, replaced := c.now()
		var again <-chan time.Time
		if newest.GetRevision() != revision {
			fields := []zap.Field{zap.Uint64("revision", newest.GetRevision()), zap.Strings("peer_instances", newest.GetPeerInstances())}
			err := p.UpdateEnvironment(s.life, newest)
			switch {
			case s.life.Err() != nil || errors.Is(err, pluginhost.ErrNotRunning):
				return
			case err == nil:
				logger.Debug(changeDelivered, fields...)
				revision, pause = newest.GetRevision(), firstPause
			case isFinal(err):
				logger.Warn(changeFailed, append(fields, zap.Error(err))...)
				revision = newest.GetRevision()
			default:
				logger.Warn(changeFailed, append(fields, zap.Error(err), zap.Duration("retry_in", pause))...)
				again = s.clock.After(pause)
				pause = min(2*pause, longestPause)
			}
		}
		select {
		case <-s.life.Done():
			return
		case <-p.Done():
			return
		case <-replaced:
		case <-again:
		}
	}
}

// isFinal reports whether the same change would fail again.
func isFinal(err error) bool {
	switch status.Code(err) {
	case codes.InvalidArgument, codes.FailedPrecondition, codes.Unimplemented, codes.ResourceExhausted:
		return true
	}
	return errors.Is(err, pluginhost.ErrTooLarge)
}
