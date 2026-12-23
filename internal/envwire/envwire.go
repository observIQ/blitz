// Package envwire converts a datagen.Environment to and from its wire form,
// the blitz.environment.v1 protobuf schema. Everything that sends an
// environment to another process goes through this package.
//
// docs/environment-schema.md explains the schema, what stays off the wire, and
// how to add a field.
package envwire

import (
	"errors"
	"fmt"
	"time"

	"github.com/observiq/blitz/internal/datagen"
	environmentv1 "github.com/observiq/blitz/proto/blitz/environment/v1"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// SchemaVersion is the schema version this build writes and the newest it
// reads. Raise it only for a change that older readers would misread. Adding a
// field is not one.
const SchemaVersion uint32 = 1

// ErrUnsupportedVersion reports a message whose schema version is not set, or
// is newer than SchemaVersion.
var ErrUnsupportedVersion = errors.New("unsupported environment schema version")

// checks are what an environment has to pass in both directions, in this order.
var checks = []func(*datagen.Environment) error{
	datagen.ValidateStart,
	builds(datagen.NewTimeCoordinator),
	builds(datagen.NewPhysicalLayout),
	datagen.ValidateAddresses,
	datagen.ValidateSecurity,
	builds(datagen.NewRelationshipGraph),
	datagen.ValidateChangeEvents,
	datagen.ValidateHardware,
	datagen.ValidateFailures,
	builds(datagen.NewPartitionMap),
	datagen.ValidateTraffic,
}

// builds is the check that build succeeds.
func builds[T any](build func(*datagen.Environment) (T, error)) func(*datagen.Environment) error {
	return func(env *datagen.Environment) error {
		_, err := build(env)
		return err
	}
}

func check(env *datagen.Environment) error {
	for _, c := range checks {
		if err := c(env); err != nil {
			return err
		}
	}
	return nil
}

// ToProto returns the wire form of env. The result shares no mutable memory
// with env, and its trace context is not set: a caller that is tracing sets it.
//
// It fails on an environment the wire cannot carry: one with a nil entry in a
// list, a time outside years 1 to 9999, an admin who is not in Users, or one that
// one of checks refuses.
func ToProto(env *datagen.Environment) (*environmentv1.Environment, error) {
	if env == nil {
		return nil, errors.New("environment is nil")
	}
	e := &encoder{users: usersByName(env.Users)}
	pb := e.environment(env)
	if e.err != nil {
		return nil, fmt.Errorf("encode environment: %w", e.err)
	}
	if err := check(env); err != nil {
		return nil, fmt.Errorf("encode environment: %w", err)
	}
	return pb, nil
}

// FromProto returns the environment pb describes. The result shares no mutable
// memory with pb. Empty lists read back as nil, and times as UTC. Fields this
// build does not know are dropped, so a relay forwards pb instead of
// converting it.
//
// It fails with ErrUnsupportedVersion on a schema version it cannot read, and on
// an environment that one of checks refuses, so a caller can rely on all of those
// succeeding.
func FromProto(pb *environmentv1.Environment) (*datagen.Environment, error) {
	env, err := PartFromProto(pb)
	if err != nil {
		return nil, err
	}
	if err := check(env); err != nil {
		return nil, fmt.Errorf("decode environment: %w", err)
	}
	return env, nil
}

// PartFromProto is FromProto for a message with only a part of an environment. It
// does not check whether the entries fit together, since what they refer to can be
// missing.
func PartFromProto(pb *environmentv1.Environment) (*datagen.Environment, error) {
	if pb == nil {
		return nil, errors.New("environment is nil")
	}
	if err := checkVersion(pb); err != nil {
		return nil, err
	}
	d := &decoder{}
	env := d.environment(pb)
	if d.err != nil {
		return nil, fmt.Errorf("decode environment: %w", d.err)
	}
	return env, nil
}

// Marshal returns the bytes of pb. One build of Blitz always gives the same
// bytes for the same message. Another build or another language may not, so
// compare decoded messages, not bytes, across processes.
func Marshal(pb *environmentv1.Environment) ([]byte, error) {
	if err := checkVersion(pb); err != nil {
		return nil, err
	}
	return proto.MarshalOptions{Deterministic: true}.Marshal(pb)
}

// Unmarshal parses bytes from Marshal, or from any other writer of the schema.
// It fails with ErrUnsupportedVersion on a schema version it cannot read.
func Unmarshal(b []byte) (*environmentv1.Environment, error) {
	pb := &environmentv1.Environment{}
	if err := proto.Unmarshal(b, pb); err != nil {
		return nil, fmt.Errorf("parse environment: %w", err)
	}
	if err := checkVersion(pb); err != nil {
		return nil, err
	}
	return pb, nil
}

func checkVersion(pb *environmentv1.Environment) error {
	if v := pb.GetSchemaVersion(); v == 0 || v > SchemaVersion {
		return fmt.Errorf("%w: got %d, this build reads 1 to %d", ErrUnsupportedVersion, v, SchemaVersion)
	}
	return nil
}

// usersByName indexes users by the name other identities refer to them by. The
// first user wins a name held twice, on both sides of the wire.
func usersByName(users []*datagen.UserIdentity) map[string]*datagen.UserIdentity {
	byName := make(map[string]*datagen.UserIdentity, len(users))
	for _, u := range users {
		if u == nil {
			continue // reported when the list itself is converted
		}
		if _, taken := byName[u.Username]; !taken {
			byName[u.Username] = u
		}
	}
	return byName
}

// converter holds the first error of a conversion, so the field-by-field code
// stays a plain list of fields.
type converter struct{ err error }

func (c *converter) fail(err error) {
	if c.err == nil {
		c.err = err
	}
}

// pointers converts a list of pointers. name is the list's wire name, for the
// error a nil entry causes. An empty list gives nil.
func pointers[From, To any](c *converter, name string, in []*From, convert func(*From) To) []To {
	if len(in) == 0 {
		return nil
	}
	out := make([]To, len(in))
	for i, v := range in {
		if v == nil {
			c.fail(fmt.Errorf("%s[%d] is nil", name, i))
			continue
		}
		out[i] = convert(v)
	}
	return out
}

// values converts a list of structs. An empty list gives nil.
func values[From, To any](in []From, convert func(*From) To) []To {
	if len(in) == 0 {
		return nil
	}
	out := make([]To, len(in))
	for i := range in {
		out[i] = convert(&in[i])
	}
	return out
}

// optional converts a pointer that may be nil.
func optional[From, To any](in *From, convert func(*From) *To) *To {
	if in == nil {
		return nil
	}
	return convert(in)
}

// value adapts a converter that returns a pointer for a list of structs.
func value[From, To any](convert func(*From) *To) func(*From) To {
	return func(in *From) To { return *convert(in) }
}

// texts copies a list of strings. An empty list gives nil.
func texts(in []string) []string { return append([]string(nil), in...) }

// intFrom narrows a wire integer to T, which is int outside of tests. An int
// is 32 bits on some platforms Blitz runs on.
func intFrom[T ~int | ~int32](c *converter, name string, v int64) T {
	n := T(v)
	if int64(n) != v {
		c.fail(fmt.Errorf("%s: %d does not fit this platform's integers", name, v))
		return 0
	}
	return n
}

// timestamp converts a time. The zero time gives nil, which is how the wire
// says "not set".
func (c *converter) timestamp(name string, t time.Time) *timestamppb.Timestamp {
	if t.IsZero() {
		return nil
	}
	ts := timestamppb.New(t)
	if err := ts.CheckValid(); err != nil {
		c.fail(fmt.Errorf("%s: %w", name, err))
	}
	return ts
}

// time is the reverse of timestamp.
func (c *converter) time(name string, ts *timestamppb.Timestamp) time.Time {
	if ts == nil {
		return time.Time{}
	}
	if err := ts.CheckValid(); err != nil {
		c.fail(fmt.Errorf("%s: %w", name, err))
	}
	return ts.AsTime()
}
