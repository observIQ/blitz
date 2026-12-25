// Package blitzplugin is the SDK for writing Blitz plugins in Go.
//
// A plugin is a program of its own that Blitz starts and calls over gRPC. Fill in
// a Plugin with functions for the capabilities it has, and hand it to Serve in
// main. The SDK does the process and protocol part of the contract, which is
// docs/plugin-interface.md. The guide is sdk/go/README.md, and package plugintest
// runs a plugin inside of a test.
package blitzplugin

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

	environmentv1 "github.com/observiq/blitz/proto/blitz/environment/v1"
	pluginv1 "github.com/observiq/blitz/proto/blitz/plugin/v1"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"
)

// Plugin describes a plugin and holds its code. A capability is declared by
// setting its field, and a plugin has at least one.
//
// Blitz makes one call per capability at a time, but calls for different
// capabilities do overlap, so protect what they share. Initialize,
// EnvironmentChanged and Contribute never overlap with anything, except that the
// functions of a PushAdapter overlap with EnvironmentChanged.
//
// The context of each call ends when Blitz gives up on the call, and at the
// latest when the function returns. Do not use it for work that goes on after
// that.
type Plugin struct {
	// Name has lowercase letters, digits and hyphens. Error messages use it.
	Name string
	// Version is the plugin's own version.
	Version string

	// Initialize, if set, checks the configuration and gets the plugin ready.
	// Return ConfigErrorf if the user has to change something.
	Initialize func(ctx context.Context, req *InitializeRequest) error
	// EnvironmentChanged, if set, updates what was made from the environment. Each
	// Tick and Batch has the current snapshot, so most plugins do not need it.
	//
	// Blitz calls it when another instance joins or leaves. If it fails, Blitz can
	// call it again with the same revision, so make it safe to repeat. Make it quick
	// too, because the plugin does nothing else meanwhile.
	EnvironmentChanged func(ctx context.Context, snapshot *Snapshot) error

	// Producer declares that the plugin makes records.
	Producer *Producer
	// Output declares that the plugin delivers records.
	Output *Output
	// Translator declares that the plugin turns records of one type into another.
	Translator *Translator
	// Effector declares that the plugin acts outside of Blitz.
	Effector *Effector
	// DatagenProvider declares that the plugin contributes to the simulated
	// environment.
	DatagenProvider *DatagenProvider

	// PushAdapter is no capability of its own. It says that the plugin also serves
	// blitz.push.v1, with which Blitz pushes telemetry to the clients of a protocol.
	PushAdapter *PushAdapter
}

// Producer makes records.
type Producer struct {
	// Produces has the type URLs of the records, such as Logs.
	Produces []string
	// Produce emits the records of a tick.
	Produce func(ctx context.Context, tick *Tick, emit Emit) error
}

// Output delivers records.
type Output struct {
	// Delivers has the type URLs of the records it takes, such as Logs.
	Delivers []string
	// Deliver returns once the records have arrived where they should go.
	Deliver func(ctx context.Context, batch *Batch) error
}

// Translator turns records of one type into another.
type Translator struct {
	// Translates has the pairs of types it handles.
	Translates []Translation
	// Translate emits all results for a batch. It holds nothing back for a later
	// one.
	Translate func(ctx context.Context, batch *Batch, emit Emit) error
}

// Translation is one direction of translation between two type URLs.
type Translation struct {
	From, To string
}

// Effector acts outside of Blitz, such as by running a server.
type Effector struct {
	// Start begins the side effects and returns once they are running.
	Start func(ctx context.Context) error
	// Stop ends them. It also runs after Start has failed.
	Stop func(ctx context.Context) error
}

// DatagenProvider contributes to the simulated environment.
type DatagenProvider struct {
	// Contributes has the surfaces it can contribute to.
	Contributes []Claim
	// Contribute returns a contribution for every granted surface. It runs before
	// Initialize, any number of times. The same request has to give the same
	// answer.
	Contribute func(ctx context.Context, req *ContributeRequest) (*Contribution, error)
}

// Emit hands over one record. It takes both results of a function that makes a
// record, so that one check covers both:
//
//	if err := emit(blitzplugin.LogRecord{...}.Record()); err != nil {
//		return err
//	}
//
// After an error all further calls return it too, and the call to the plugin
// fails with it. Records from before the error still count. Do not change a
// record after it was emitted.
//
// Emit waits when Blitz does not keep up. It is safe for concurrent use, but then
// the order of the records is no longer the same on every run.
type Emit func(record *Record, err error) error

// Record is one item of telemetry.
type Record = pluginv1.Record

// InitializeRequest is what a plugin gets before it runs.
type InitializeRequest struct {
	// Config is the plugin's own section of the Blitz configuration.
	Config Config
	// Seed is for every random choice. Tick.Random already uses it.
	Seed int64
	// Snapshot is the first environment.
	Snapshot *Snapshot
}

// Tick is one step of a Producer's schedule.
type Tick struct {
	// Index is the number of the tick, from 0.
	Index uint64
	// Time is the simulated time. Use it for timestamps, and not the clock.
	Time time.Time
	// Random has the random numbers of this tick. They follow from the seed and
	// the index. It is not safe for concurrent use.
	Random *Random
	// Snapshot is the current environment.
	Snapshot *Snapshot
}

// Batch has records to deliver or to translate.
type Batch struct {
	// Records are the records, at least one.
	Records []*Record
	// Translation is what to translate from and to. It is empty when the records
	// are to be delivered.
	Translation Translation
	// Snapshot is the current environment.
	Snapshot *Snapshot

	mu       sync.Mutex
	rejected map[int]string
}

// Reject gives up on the record at a position in Records, because it can never
// succeed. Blitz does not send it again. It panics if there is no such record. It
// is safe for concurrent use.
func (b *Batch) Reject(index int, reason string) {
	if index < 0 || index >= len(b.Records) {
		panic(fmt.Sprintf("blitzplugin: the batch has %d records and none at %d", len(b.Records), index))
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.rejected == nil {
		b.rejected = map[int]string{}
	}
	b.rejected[index] = reason
}

// Snapshot is the simulated environment and the Blitz instances that share it.
// Everything that uses the environment shares it, so do not change the messages
// it returns.
type Snapshot struct {
	context *pluginv1.EnvironmentContext
}

// Environment returns the whole environment.
func (s *Snapshot) Environment() *environmentv1.Environment { return s.context.GetEnvironment() }

// Systems returns the hosts: machines that run a general-purpose operating
// system. Storage arrays and network devices are in Environment.
func (s *Snapshot) Systems() []*environmentv1.System { return s.Environment().GetSystems() }

// Users returns the people. Without a domain in the environment they have no SID, UPN or DN.
func (s *Snapshot) Users() []*environmentv1.User { return s.Environment().GetUsers() }

// Networks returns the subnets.
func (s *Snapshot) Networks() []*environmentv1.Network { return s.Environment().GetNetworks() }

// Revision starts at 1 and grows with every change.
func (s *Snapshot) Revision() uint64 { return s.context.GetRevision() }

// Instance returns the name of the Blitz instance that runs this plugin. It is
// empty when the environment is not shared between instances.
func (s *Snapshot) Instance() string { return s.context.GetInstance() }

// Peers returns the names of the other instances that run now and use the same
// environment. The machines that belong to each instance do not depend on that: they
// are in the partitions of Environment.
func (s *Snapshot) Peers() []string { return slices.Clone(s.context.GetPeerInstances()) }

// ExtraIdentities returns the identities of all types that DatagenProvider plugins
// contributed, unopened. Identities is the convenient way when the type is known
// at compile time.
func (s *Snapshot) ExtraIdentities() []*anypb.Any {
	return slices.Clone(s.context.GetExtraIdentities())
}

// Identities returns the identities of one type that DatagenProvider plugins
// contributed, such as Identities[*acme.InfusionPump](snapshot).
func Identities[M proto.Message](s *Snapshot) ([]M, error) {
	var message M
	url := TypeURL(message)
	var found []M
	for _, identity := range s.context.GetExtraIdentities() {
		if identity.GetTypeUrl() != url {
			continue
		}
		opened, err := open[M](identity)
		if err != nil {
			return nil, err
		}
		found = append(found, opened)
	}
	return found, nil
}
