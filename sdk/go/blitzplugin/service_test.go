package blitzplugin_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"strings"
	"sync"
	"testing"
	"time"

	pluginv1 "github.com/observiq/blitz/proto/blitz/plugin/v1"
	"github.com/observiq/blitz/sdk/go/blitzplugin"
	"github.com/observiq/blitz/sdk/go/blitzplugin/plugintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

const (
	stringType = "type.googleapis.com/google.protobuf.StringValue"
	int64Type  = "type.googleapis.com/google.protobuf.Int64Value"

	patience = 20 * time.Second
	tick     = time.Millisecond
)

func stringRecord(value string) *blitzplugin.Record {
	record, err := blitzplugin.NewRecord(wrapperspb.String(value))
	if err != nil {
		panic(err)
	}
	return record
}

func values(t *testing.T, records []*blitzplugin.Record) []string {
	t.Helper()
	var got []string
	for _, record := range records {
		value, err := blitzplugin.Unpack[*wrapperspb.StringValue](record)
		require.NoError(t, err)
		got = append(got, value.GetValue())
	}
	return got
}

func assertStatus(t *testing.T, err error, code codes.Code, message string) {
	t.Helper()
	assert.Equalf(t, code, status.Code(err), "%v", err)
	assert.ErrorContains(t, err, message)
}

func producer(produce func(context.Context, *blitzplugin.Tick, blitzplugin.Emit) error) blitzplugin.Plugin {
	return blitzplugin.Plugin{Name: "producer", Producer: &blitzplugin.Producer{Produces: []string{stringType}, Produce: produce}}
}

func output(deliver func(context.Context, *blitzplugin.Batch) error) *blitzplugin.Output {
	return &blitzplugin.Output{Delivers: []string{stringType}, Deliver: deliver}
}

// running returns a host whose plugin is initialized.
func running(t *testing.T, plugin blitzplugin.Plugin) *plugintest.Host {
	t.Helper()
	host := plugintest.New(t, plugin)
	require.NoError(t, host.Initialize(nil))
	return host
}

func TestInitialize(t *testing.T) {
	plugin := complete()
	var got *blitzplugin.InitializeRequest
	plugin.Initialize = func(_ context.Context, req *blitzplugin.InitializeRequest) error {
		got = req
		return nil
	}
	host := plugintest.New(t, plugin)
	host.Seed = math.MinInt64
	host.Context.Revision, host.Context.Instance, host.Context.PeerInstances = 4, "a", []string{"b", "c"}
	known, err := anypb.New(wrapperspb.String("pump-7"))
	require.NoError(t, err)
	host.Context.ExtraIdentities = []*anypb.Any{{TypeUrl: pump, Value: []byte{0xff}}, known}
	require.NoError(t, host.Initialize(map[string]any{"site": "north"}))

	assert.Equal(t, int64(math.MinInt64), got.Seed)
	assert.Equal(t, map[string]any{"site": "north"}, got.Config.Map())
	snapshot := got.Snapshot
	assert.True(t, proto.Equal(host.Context.Environment, snapshot.Environment()))
	require.Len(t, snapshot.Systems(), 3)
	assert.Equal(t, "db-01", snapshot.Systems()[1].GetHostname())
	assert.Equal(t, "jsmith", snapshot.Users()[0].GetUsername())
	assert.Equal(t, "net-01", snapshot.Networks()[0].GetId())
	assert.Equal(t, uint64(4), snapshot.Revision())
	assert.Equal(t, "a", snapshot.Instance())
	assert.Equal(t, []string{"b", "c"}, snapshot.Peers())
	snapshot.Peers()[0] = "changed"
	assert.Equal(t, []string{"b", "c"}, snapshot.Peers())
	identities, err := blitzplugin.Identities[*wrapperspb.StringValue](snapshot)
	require.NoError(t, err)
	require.Len(t, identities, 1)
	assert.Equal(t, "pump-7", identities[0].GetValue())
	for range 2 { // Changing the slice does not change the snapshot.
		all := snapshot.ExtraIdentities()
		require.Len(t, all, 2)
		assert.True(t, proto.Equal(host.Context.ExtraIdentities[0], all[0]))
		assert.True(t, proto.Equal(known, all[1]))
		all[0] = nil
	}
	none, err := blitzplugin.Identities[*structpb.Struct](snapshot)
	require.NoError(t, err)
	assert.Empty(t, none)

	assertStatus(t, host.Initialize(nil), codes.FailedPrecondition, "already initialized")
}

func TestBrokenIdentity(t *testing.T) {
	plugin := complete()
	plugin.Initialize = func(_ context.Context, req *blitzplugin.InitializeRequest) error {
		_, err := blitzplugin.Identities[*wrapperspb.StringValue](req.Snapshot)
		return err
	}
	host := plugintest.New(t, plugin)
	host.Context.ExtraIdentities = []*anypb.Any{{TypeUrl: stringType, Value: []byte{0xff}}}
	assertStatus(t, host.Initialize(nil), codes.Internal, stringType)
}

func TestConfigDecode(t *testing.T) {
	type settings struct {
		Doors []string `json:"doors"`
		Count int64    `json:"count"`
		Ratio float64  `json:"ratio"`
		Site  string   `json:"site"`
	}
	var got settings
	plugin := producer(produceNothing)
	plugin.Initialize = func(_ context.Context, req *blitzplugin.InitializeRequest) error {
		got = settings{Site: "default"}
		return req.Config.Decode(&got)
	}
	host := plugintest.New(t, plugin)
	assertStatus(t, host.Initialize(map[string]any{"door": "x"}), codes.InvalidArgument, `the configuration is wrong: unknown field "door"`)
	assertStatus(t, host.Initialize(map[string]any{"doors": "x"}), codes.InvalidArgument, "doors")
	assertStatus(t, host.Initialize(map[string]any{"count": 0.5}), codes.InvalidArgument, "count")
	assertStatus(t, host.Initialize(map[string]any{"ratio": math.Inf(1)}), codes.InvalidArgument, "configuration")
	_, err := host.Produce(0)
	assertStatus(t, err, codes.FailedPrecondition, "not initialized")

	require.NoError(t, host.Initialize(map[string]any{"doors": []any{"a", "b"}, "count": float64(1 << 53), "ratio": 0.5}))
	assert.Equal(t, settings{Doors: []string{"a", "b"}, Count: 1 << 53, Ratio: 0.5, Site: "default"}, got)

	empty := settings{Site: "default"}
	require.NoError(t, blitzplugin.Config{}.Decode(&empty))
	assert.Equal(t, settings{Site: "default"}, empty)
	assert.Empty(t, blitzplugin.Config{}.Map())
}

func TestUnknownEnvironmentSchema(t *testing.T) {
	for _, version := range []uint32{0, 2} {
		host := plugintest.New(t, complete())
		host.Context.Environment.SchemaVersion = version
		assertStatus(t, host.Initialize(nil), codes.FailedPrecondition, fmt.Sprintf("schema version %d", version))

		host.Context.Environment.SchemaVersion = 1
		require.NoError(t, host.Initialize(nil))
		host.Context.Environment.SchemaVersion = version
		assertStatus(t, host.ChangeEnvironment(), codes.FailedPrecondition, "schema version")
	}
}

func TestEnvironmentChange(t *testing.T) {
	plugin := producer(func(_ context.Context, tick *blitzplugin.Tick, emit blitzplugin.Emit) error {
		return emit(stringRecord(tick.Snapshot.Systems()[0].GetHostname()), nil)
	})
	var changed []uint64
	var failure error
	plugin.EnvironmentChanged = func(_ context.Context, snapshot *blitzplugin.Snapshot) error {
		changed = append(changed, snapshot.Revision())
		return failure
	}
	host := plugintest.New(t, plugin)
	assertStatus(t, host.ChangeEnvironment(), codes.FailedPrecondition, "not initialized")
	require.NoError(t, host.Initialize(nil))
	host.Context.Environment.Systems[0].Hostname = "new-01"
	require.NoError(t, host.ChangeEnvironment())
	records, err := host.Produce(0)
	require.NoError(t, err)
	assert.Equal(t, []string{"new-01"}, values(t, records))
	failure = errors.New("no such host")
	assertStatus(t, host.ChangeEnvironment(), codes.Internal, "no such host")
	assert.Equal(t, []uint64{3, 4}, changed)
}

func TestEnvironmentChangeWithoutHandler(t *testing.T) {
	assert.NoError(t, running(t, complete()).ChangeEnvironment())
}

func TestTick(t *testing.T) {
	var got []blitzplugin.Tick
	plugin := producer(func(_ context.Context, tick *blitzplugin.Tick, emit blitzplugin.Emit) error {
		got = append(got, *tick)
		return errors.Join(emit(stringRecord(fmt.Sprint(tick.Random.Uint64())), nil), emit(stringRecord("b"), nil))
	})
	host := plugintest.New(t, plugin)
	host.Seed = -3
	require.NoError(t, host.Initialize(nil))
	records, err := host.Produce(5)
	require.NoError(t, err)
	assert.Equal(t, []string{fmt.Sprint(blitzplugin.DeriveRandom(-3, 5).Uint64()), "b"}, values(t, records))
	assert.Equal(t, uint64(5), got[0].Index)
	assert.Equal(t, plugintest.Epoch.Add(5*time.Second), got[0].Time)

	// A plugin that starts at this tick, as after a crash, gives the same.
	restarted := plugintest.New(t, plugin)
	restarted.Seed = -3
	require.NoError(t, restarted.Initialize(nil))
	again, err := restarted.Produce(5)
	require.NoError(t, err)
	assert.Equal(t, values(t, records), values(t, again))
	next, err := restarted.Produce(6)
	require.NoError(t, err)
	assert.NotEqual(t, values(t, records), values(t, next))
}

func tickRequest(index uint64) *pluginv1.GenerateRequest {
	return &pluginv1.GenerateRequest{Purpose: &pluginv1.GenerateRequest_Tick{
		Tick: &pluginv1.Tick{Index: index, Time: timestamppb.New(plugintest.Epoch)},
	}}
}

// generate returns the messages of one call to Generate.
func generate(t *testing.T, client pluginv1.PluginServiceClient, req *pluginv1.GenerateRequest) ([]*pluginv1.GenerateResponse, error) {
	t.Helper()
	stream, err := client.Generate(t.Context(), req)
	require.NoError(t, err)
	var parts []*pluginv1.GenerateResponse
	for {
		part, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return parts, nil
		}
		if err != nil {
			return parts, err
		}
		parts = append(parts, part)
	}
}

func TestTickWithoutRecords(t *testing.T) {
	parts, err := generate(t, running(t, producer(produceNothing)).Client, tickRequest(0))
	require.NoError(t, err)
	assert.Empty(t, parts)
}

func TestErrors(t *testing.T) {
	cause := errors.New("cause")
	for _, test := range []struct {
		err     error
		code    codes.Code
		message string
	}{
		{blitzplugin.ConfigErrorf("set %s", "site"), codes.InvalidArgument, "set site"},
		{blitzplugin.RetryableErrorf("later: %w", cause), codes.Unavailable, "later: cause"},
		{blitzplugin.Errorf(codes.PermissionDenied, "denied"), codes.PermissionDenied, "denied"},
		{fmt.Errorf("outside: %w", blitzplugin.RetryableErrorf("later")), codes.Unavailable, "outside: later"},
		{blitzplugin.Errorf(codes.OK, "not fine"), codes.Internal, "not fine"},
		{cause, codes.Internal, "cause"},
		// It says something about another service, not about a batch of Blitz.
		{status.Error(codes.Unavailable, "backend down"), codes.Internal, "backend down"},
		{context.DeadlineExceeded, codes.Internal, "deadline"},
	} {
		host := running(t, producer(func(_ context.Context, _ *blitzplugin.Tick, emit blitzplugin.Emit) error {
			_ = emit(stringRecord("before"), nil)
			return test.err
		}))
		records, err := host.Produce(0)
		assertStatus(t, err, test.code, test.message)
		assert.Equal(t, []string{"before"}, values(t, records), "records from before the error count")
	}
	assert.ErrorIs(t, blitzplugin.RetryableErrorf("later: %w", cause), cause)
}

func TestPanic(t *testing.T) {
	calls := 0
	host := running(t, producer(func(_ context.Context, _ *blitzplugin.Tick, emit blitzplugin.Emit) error {
		if calls++; calls > 1 {
			return emit(stringRecord("alive"), nil)
		}
		_ = emit(stringRecord("before"), nil)
		panic("no such door")
	}))
	records, err := host.Produce(0)
	assertStatus(t, err, codes.Internal, "panic: no such door")
	assert.Equal(t, []string{"before"}, values(t, records))
	records, err = host.Produce(1)
	require.NoError(t, err, "the plugin goes on")
	assert.Equal(t, []string{"alive"}, values(t, records))
}

func TestWrongEmits(t *testing.T) {
	other, err := blitzplugin.NewRecord(wrapperspb.Int64(1))
	require.NoError(t, err)
	for _, test := range []struct {
		record  *blitzplugin.Record
		err     error
		message string
	}{
		{other, nil, `undeclared type "` + int64Type},
		{nil, nil, `undeclared type ""`},
		{nil, errors.New("no body"), "no body"},
		{stringRecord(strings.Repeat("x", 4<<20)), nil, "below 4 MiB"},
	} {
		host := running(t, producer(func(_ context.Context, _ *blitzplugin.Tick, emit blitzplugin.Emit) error {
			_ = emit(stringRecord("before"), nil)
			first := emit(test.record, test.err)
			assert.Error(t, first)
			assert.Equal(t, first, emit(stringRecord("after"), nil), "the first error stays")
			return nil // An error of emit counts even if the plugin ignores it.
		}))
		records, err := host.Produce(0)
		assertStatus(t, err, codes.Internal, test.message)
		assert.Equal(t, []string{"before"}, values(t, records))
	}
}

func TestLateEmit(t *testing.T) {
	var kept blitzplugin.Emit
	host := running(t, producer(func(_ context.Context, _ *blitzplugin.Tick, emit blitzplugin.Emit) error {
		kept = emit
		return nil
	}))
	_, err := host.Produce(0)
	require.NoError(t, err)
	assert.ErrorContains(t, kept(stringRecord("late"), nil), "has returned")
}

func TestConcurrentEmit(t *testing.T) {
	host := running(t, producer(func(_ context.Context, _ *blitzplugin.Tick, emit blitzplugin.Emit) error {
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() {
				for range 50 {
					assert.NoError(t, emit(stringRecord("a"), nil))
				}
			})
		}
		wg.Wait()
		return nil
	}))
	records, err := host.Produce(0)
	require.NoError(t, err)
	assert.Len(t, records, 400)
}

func TestLargeTickIsSplit(t *testing.T) {
	var made []*blitzplugin.Record
	for i := range 14 {
		made = append(made, stringRecord(fmt.Sprint(i)+strings.Repeat("x", 700_000)))
	}
	host := running(t, producer(func(_ context.Context, _ *blitzplugin.Tick, emit blitzplugin.Emit) error {
		for _, record := range made {
			if err := emit(record, nil); err != nil {
				return err
			}
		}
		return nil
	}))
	parts, err := generate(t, host.Client, tickRequest(0))
	require.NoError(t, err)
	var records []*blitzplugin.Record
	for _, part := range parts {
		assert.Less(t, proto.Size(part), 4<<20)
		records = append(records, part.GetRecords()...)
	}
	assert.Len(t, parts, 3)
	assert.Equal(t, values(t, made), values(t, records))
}

func TestLargestRecord(t *testing.T) {
	message := func(record *blitzplugin.Record) *pluginv1.GenerateResponse {
		return &pluginv1.GenerateResponse{Records: []*pluginv1.Record{record}}
	}
	const guess = 4<<20 - 1000
	overhead := proto.Size(message(stringRecord(strings.Repeat("x", guess)))) - guess
	largest := stringRecord(strings.Repeat("x", 4<<20-1-overhead))
	require.Equal(t, 4<<20-1, proto.Size(message(largest)))
	host := running(t, producer(func(_ context.Context, _ *blitzplugin.Tick, emit blitzplugin.Emit) error {
		return errors.Join(emit(stringRecord("a"), nil), emit(largest, nil))
	}))
	parts, err := generate(t, host.Client, tickRequest(0))
	require.NoError(t, err)
	assert.Len(t, parts, 2)
}

func TestBlitzEndsTickEarly(t *testing.T) {
	ended := make(chan error, 1)
	host := running(t, producer(func(ctx context.Context, tick *blitzplugin.Tick, emit blitzplugin.Emit) error {
		if tick.Index > 0 {
			return emit(stringRecord("next"), nil)
		}
		for {
			if err := emit(stringRecord(strings.Repeat("x", 1<<20)), nil); err != nil {
				ended <- ctx.Err()
				return err
			}
		}
	}))
	ctx, cancel := context.WithCancel(t.Context())
	stream, err := host.Client.Generate(ctx, tickRequest(0))
	require.NoError(t, err)
	_, err = stream.Recv()
	require.NoError(t, err)
	cancel()
	select {
	case err := <-ended:
		assert.ErrorIs(t, err, context.Canceled)
	case <-time.After(patience):
		t.Fatal("emit goes on")
	}
	records, err := host.Produce(1)
	require.NoError(t, err)
	assert.Equal(t, []string{"next"}, values(t, records))
}

// Blitz keeps to the order of calls. But a call it has given up on may still be
// running when the next one comes.
func TestCallWaitsForOneThatWasGivenUpOn(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var ran []uint64
	host := running(t, producer(func(ctx context.Context, tick *blitzplugin.Tick, _ blitzplugin.Emit) error {
		ran = append(ran, tick.Index)
		if tick.Index == 0 {
			close(entered)
			<-ctx.Done()
			<-release
		}
		return nil
	}))
	ctx, cancel := context.WithCancel(t.Context())
	_, err := host.Client.Generate(ctx, tickRequest(0))
	require.NoError(t, err)
	<-entered
	cancel()

	short, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	stream, err := host.Client.Generate(short, tickRequest(1))
	require.NoError(t, err)
	_, err = stream.Recv()
	assertStatus(t, err, codes.DeadlineExceeded, "")
	_, err = host.Client.OnEnvironmentChange(short, &pluginv1.OnEnvironmentChangeRequest{EnvironmentContext: host.Context})
	assertStatus(t, err, codes.DeadlineExceeded, "")

	next := make(chan error, 1)
	go func() {
		_, err := host.Produce(2)
		next <- err
	}()
	assert.Never(t, func() bool { return len(next) > 0 }, 100*time.Millisecond, tick)
	close(release)
	require.NoError(t, <-next)
	assert.Equal(t, []uint64{0, 2}, ran, "a call that ended while it waited does not run")
}

func TestEnvironmentChangeRunsAlone(t *testing.T) {
	entered, release := make(chan struct{}, 2), make(chan struct{})
	var mu sync.Mutex
	var order []string
	note := func(what string) {
		mu.Lock()
		defer mu.Unlock()
		order = append(order, what)
	}
	plugin := producer(func(_ context.Context, tick *blitzplugin.Tick, _ blitzplugin.Emit) error {
		entered <- struct{}{}
		<-release
		note(fmt.Sprint("tick with revision ", tick.Snapshot.Revision()))
		return nil
	})
	plugin.EnvironmentChanged = func(context.Context, *blitzplugin.Snapshot) error {
		note("change")
		return nil
	}
	host := running(t, plugin)
	ticked, changed := make(chan error, 1), make(chan error, 1)
	go func() {
		_, err := host.Produce(0)
		ticked <- err
	}()
	<-entered
	go func() { changed <- host.ChangeEnvironment() }()
	assert.Never(t, func() bool { return len(changed) > 0 }, 100*time.Millisecond, tick)
	close(release)
	require.NoError(t, <-changed)
	require.NoError(t, <-ticked)
	_, err := host.Produce(1)
	require.NoError(t, err)
	assert.Equal(t, []string{"tick with revision 1", "change", "tick with revision 2"}, order)
}

func TestCapabilitiesDoNotWaitForEachOther(t *testing.T) {
	delivering, release := make(chan struct{}), make(chan struct{})
	plugin := producer(func(_ context.Context, _ *blitzplugin.Tick, emit blitzplugin.Emit) error {
		return emit(stringRecord("a"), nil)
	})
	plugin.Output = output(func(context.Context, *blitzplugin.Batch) error {
		close(delivering)
		<-release
		return nil
	})
	host := running(t, plugin)
	delivered := make(chan error, 1)
	go func() {
		_, err := host.Deliver(stringRecord("a"))
		delivered <- err
	}()
	<-delivering
	records, err := host.Produce(0)
	require.NoError(t, err)
	assert.Len(t, records, 1)
	close(release)
	assert.NoError(t, <-delivered)
}

func TestDeliver(t *testing.T) {
	var delivered []string
	host := plugintest.New(t, blitzplugin.Plugin{Name: "output", Output: output(func(_ context.Context, batch *blitzplugin.Batch) error {
		assert.Equal(t, uint64(1), batch.Snapshot.Revision())
		assert.Equal(t, blitzplugin.Translation{}, batch.Translation)
		var wg sync.WaitGroup
		for i, value := range values(t, batch.Records) {
			if value != "" {
				delivered = append(delivered, value)
				continue
			}
			wg.Go(func() { batch.Reject(i, "it is empty") })
		}
		wg.Wait()
		return nil
	})})
	batch := []*blitzplugin.Record{stringRecord("a"), stringRecord(""), stringRecord("b"), stringRecord("")}
	_, err := host.Deliver(batch...)
	assertStatus(t, err, codes.FailedPrecondition, "not initialized")
	require.NoError(t, host.Initialize(nil))
	rejected, err := host.Deliver(batch...)
	require.NoError(t, err)
	require.Len(t, rejected, 2)
	assert.True(t, proto.Equal(&pluginv1.RejectedRecord{Index: 1, Reason: "it is empty"}, rejected[0]))
	assert.Equal(t, uint32(3), rejected[1].GetIndex())
	assert.Equal(t, []string{"a", "b"}, delivered)
}

// TestTextThatIsNotUTF8 has a plugin quote bytes from the network. The batch is delivered,
// so the answer has to arrive.
func TestTextThatIsNotUTF8(t *testing.T) {
	var fails error
	host := running(t, blitzplugin.Plugin{Name: "output", Output: output(func(_ context.Context, batch *blitzplugin.Batch) error {
		batch.Reject(0, "the server says \"caf\xe9\"")
		return fails
	})})
	rejected, err := host.Deliver(stringRecord("a"))
	require.NoError(t, err)
	require.Len(t, rejected, 1)
	assert.Equal(t, "the server says \"caf\uFFFD\"", rejected[0].GetReason())

	fails = errors.New("the server says \"caf\xe9\"")
	_, err = host.Deliver(stringRecord("a"))
	assertStatus(t, err, codes.Internal, "the server says")
}

func TestRejectWithoutSuchARecord(t *testing.T) {
	for _, index := range []int{-1, 1} {
		host := running(t, blitzplugin.Plugin{Name: "output", Output: output(func(_ context.Context, batch *blitzplugin.Batch) error {
			batch.Reject(index, "")
			return nil
		})})
		_, err := host.Deliver(stringRecord("a"))
		assertStatus(t, err, codes.Internal, fmt.Sprintf("1 records and none at %d", index))
	}
}

func translation(pair blitzplugin.Translation) *pluginv1.Translation {
	return &pluginv1.Translation{FromTypeUrl: pair.From, ToTypeUrl: pair.To}
}

func TestTranslate(t *testing.T) {
	pair := blitzplugin.Translation{From: stringType, To: int64Type}
	other := blitzplugin.Translation{From: stringType, To: blitzplugin.Logs}
	// It gives as many results for a text as the text has letters.
	host := running(t, blitzplugin.Plugin{Name: "translator", Translator: &blitzplugin.Translator{
		Translates: []blitzplugin.Translation{pair, other},
		Translate: func(_ context.Context, batch *blitzplugin.Batch, emit blitzplugin.Emit) error {
			assert.Equal(t, pair, batch.Translation)
			for i, value := range values(t, batch.Records) {
				for range len(value) {
					if err := emit(blitzplugin.NewRecord(wrapperspb.Int64(int64(len(value))))); err != nil {
						return err
					}
				}
				switch value {
				case "wrong":
					_ = emit(batch.Records[i], nil)
				case "fail":
					return errors.New("cannot do it")
				case "reject":
					batch.Reject(i, "unknown")
				}
			}
			return nil
		},
	}})
	results, err := host.Translate(pair, stringRecord("a"), stringRecord(""), stringRecord("bb"))
	require.NoError(t, err)
	var got []int64
	for _, record := range results {
		number, err := blitzplugin.Unpack[*wrapperspb.Int64Value](record)
		require.NoError(t, err)
		got = append(got, number.GetValue())
	}
	assert.Equal(t, []int64{1, 2, 2}, got)

	assertNoResults := func(pair blitzplugin.Translation) {
		t.Helper()
		parts, err := generate(t, host.Client, &pluginv1.GenerateRequest{
			Purpose: &pluginv1.GenerateRequest_Translation{Translation: translation(pair)},
		})
		require.NoError(t, err)
		assert.Empty(t, parts)
	}
	assertNoResults(pair) // They are returned once.
	for _, bad := range []string{"fail", "wrong"} {
		_, err = host.Translate(pair, stringRecord("a"), stringRecord(bad))
		assertStatus(t, err, codes.Internal, "")
		assertNoResults(pair)
	}
	for _, text := range []string{"a", "fail"} { // Nor do results that nobody asked for stay.
		_, err = host.Client.Consume(t.Context(), &pluginv1.ConsumeRequest{
			Records: []*pluginv1.Record{stringRecord(text)}, Translation: translation(pair),
		})
	}
	assertStatus(t, err, codes.Internal, "cannot do it")
	assertNoResults(pair)
	consumed, err := host.Client.Consume(t.Context(), &pluginv1.ConsumeRequest{
		Records: []*pluginv1.Record{stringRecord("reject")}, Translation: translation(pair),
	})
	require.NoError(t, err)
	require.Len(t, consumed.GetRejected(), 1)
	assert.Equal(t, "unknown", consumed.GetRejected()[0].GetReason())
	assertNoResults(other) // Each pair has its own.

	unknown := blitzplugin.Translation{From: int64Type, To: stringType}
	_, err = host.Translate(unknown, stringRecord("a"))
	assertStatus(t, err, codes.InvalidArgument, "no translation")
	_, err = generate(t, host.Client, &pluginv1.GenerateRequest{
		Purpose: &pluginv1.GenerateRequest_Translation{Translation: translation(unknown)},
	})
	assertStatus(t, err, codes.InvalidArgument, "no translation")
}

func TestLargeTranslationIsSplit(t *testing.T) {
	pair := blitzplugin.Translation{From: stringType, To: int64Type}
	host := running(t, blitzplugin.Plugin{Name: "translator", Translator: &blitzplugin.Translator{
		Translates: []blitzplugin.Translation{pair},
		Translate: func(_ context.Context, _ *blitzplugin.Batch, emit blitzplugin.Emit) error {
			for range 9 {
				if err := emit(&blitzplugin.Record{Payload: &anypb.Any{TypeUrl: int64Type, Value: make([]byte, 1<<20)}}, nil); err != nil {
					return err
				}
			}
			return nil
		},
	}})
	_, err := host.Client.Consume(t.Context(), &pluginv1.ConsumeRequest{
		Records: []*pluginv1.Record{stringRecord("a")}, Translation: translation(pair),
	})
	require.NoError(t, err)
	parts, err := generate(t, host.Client, &pluginv1.GenerateRequest{
		Purpose: &pluginv1.GenerateRequest_Translation{Translation: translation(pair)},
	})
	require.NoError(t, err)
	assert.Len(t, parts, 3)
}

func effector(calls *[]string, failure *error) blitzplugin.Plugin {
	call := func(name string) func(context.Context) error {
		return func(context.Context) error {
			*calls = append(*calls, name)
			return *failure
		}
	}
	return blitzplugin.Plugin{Name: "effector", Effector: &blitzplugin.Effector{Start: call("start"), Stop: call("stop")}}
}

func TestStartAndStop(t *testing.T) {
	var calls []string
	var failure error
	host := plugintest.New(t, effector(&calls, &failure))
	assertStatus(t, host.Start(), codes.FailedPrecondition, "not initialized")
	require.NoError(t, host.Stop())
	require.NoError(t, host.Initialize(nil))
	require.NoError(t, host.Stop())
	assert.Empty(t, calls, "nothing was running")
	require.NoError(t, host.Start())
	assertStatus(t, host.Start(), codes.FailedPrecondition, "already started")
	require.NoError(t, host.Stop())
	require.NoError(t, host.Stop())
	assert.Equal(t, []string{"start", "stop"}, calls)
}

func TestStopAfterFailures(t *testing.T) {
	var calls []string
	failure := errors.New("address in use")
	host := running(t, effector(&calls, &failure))
	assertStatus(t, host.Start(), codes.Internal, "address in use")
	assertStatus(t, host.Stop(), codes.Internal, "address in use")
	failure = nil
	require.NoError(t, host.Stop(), "it may have done half of it")
	assert.Equal(t, []string{"start", "stop", "stop"}, calls)
}

// started returns the service of a plugin whose side effects are running.
func started(t *testing.T, plugin blitzplugin.Plugin) *blitzplugin.Service {
	t.Helper()
	service, err := blitzplugin.NewService(plugin)
	require.NoError(t, err)
	_, err = service.Initialize(t.Context(), &pluginv1.InitializeRequest{
		EnvironmentContext: &pluginv1.EnvironmentContext{Environment: plugintest.Environment()},
	})
	require.NoError(t, err)
	_, err = service.Start(t.Context(), &pluginv1.StartRequest{})
	require.NoError(t, err)
	return service
}

func TestClose(t *testing.T) {
	var calls []string
	var failure error
	unused, err := blitzplugin.NewService(effector(&calls, &failure))
	require.NoError(t, err)
	require.NoError(t, unused.Close(t.Context()))
	assert.Empty(t, calls)

	service := started(t, effector(&calls, &failure))
	failure = errors.New("still busy")
	assert.ErrorContains(t, service.Close(t.Context()), "still busy")
	failure = nil
	require.NoError(t, service.Close(t.Context()))
	require.NoError(t, service.Close(t.Context()))
	assert.Equal(t, []string{"start", "stop", "stop"}, calls)
}

// Side effects end even if a call to another capability does not.
func TestCloseWithACallThatDoesNotEnd(t *testing.T) {
	var calls []string
	var failure error
	plugin := effector(&calls, &failure)
	entered, release := make(chan struct{}), make(chan struct{})
	plugin.Output = output(func(context.Context, *blitzplugin.Batch) error {
		close(entered)
		<-release
		return nil
	})
	service := started(t, plugin)
	delivered := make(chan error, 1)
	go func() {
		_, err := service.Consume(t.Context(), &pluginv1.ConsumeRequest{Records: []*pluginv1.Record{stringRecord("a")}})
		delivered <- err
	}()
	<-entered
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	assert.ErrorIs(t, service.Close(ctx), context.DeadlineExceeded)
	assert.Equal(t, []string{"start", "stop"}, calls)
	close(release)
	require.NoError(t, <-delivered)
	assert.NoError(t, service.Close(t.Context()))
}

func TestCloseWithAStopThatDoesNotEnd(t *testing.T) {
	release := make(chan struct{})
	service := started(t, blitzplugin.Plugin{Name: "effector", Effector: &blitzplugin.Effector{
		Start: doNothing,
		Stop:  func(context.Context) error { <-release; return nil },
	}})
	for range 2 { // The second one finds the first still running.
		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
		assert.ErrorIs(t, service.Close(ctx), context.DeadlineExceeded)
		cancel()
	}
	close(release)
	assert.NoError(t, service.Close(t.Context()))
}

func TestUndeclaredCapabilities(t *testing.T) {
	var calls []string
	var failure error
	host := running(t, effector(&calls, &failure))
	_, err := host.Produce(0)
	assertStatus(t, err, codes.Unimplemented, "Producer")
	_, err = host.Deliver(stringRecord("a"))
	assertStatus(t, err, codes.Unimplemented, "Output")
	_, err = host.Translate(blitzplugin.Translation{From: stringType, To: int64Type}, stringRecord("a"))
	assertStatus(t, err, codes.Unimplemented, "Translator")
	_, err = generate(t, host.Client, &pluginv1.GenerateRequest{Purpose: &pluginv1.GenerateRequest_Translation{}})
	assertStatus(t, err, codes.Unimplemented, "Translator")
	_, err = host.Contribute(&pluginv1.ContributeRequest{})
	assertStatus(t, err, codes.Unimplemented, "DatagenProvider")

	host = running(t, producer(produceNothing))
	assertStatus(t, host.Start(), codes.Unimplemented, "Effector")
	assertStatus(t, host.Stop(), codes.Unimplemented, "Effector")
	_, err = generate(t, host.Client, &pluginv1.GenerateRequest{})
	assertStatus(t, err, codes.InvalidArgument, "purpose")
}

func TestMessageLimit(t *testing.T) {
	host := plugintest.New(t, complete())
	host.Context.Environment.Domain.Name = strings.Repeat("a", 5<<20)
	require.NoError(t, host.Initialize(nil), "gRPC alone stops at 4 MiB")
}

// brokenStream is a connection that ends while the plugin sends.
type brokenStream struct {
	grpc.ServerStreamingServer[pluginv1.GenerateResponse]
	ctx context.Context
}

func (b brokenStream) Context() context.Context { return b.ctx }

func (brokenStream) Send(*pluginv1.GenerateResponse) error { return errors.New("connection lost") }

func TestFailureToSend(t *testing.T) {
	pair := blitzplugin.Translation{From: stringType, To: int64Type}
	sent := 0
	service := started(t, blitzplugin.Plugin{
		Name:     "sender",
		Effector: &blitzplugin.Effector{Start: doNothing, Stop: doNothing},
		Producer: &blitzplugin.Producer{Produces: []string{stringType}, Produce: func(_ context.Context, _ *blitzplugin.Tick, emit blitzplugin.Emit) error {
			for range 100 {
				if err := emit(stringRecord(strings.Repeat("x", 1<<20)), nil); err != nil {
					return err
				}
				sent++
			}
			return nil
		}},
		Translator: &blitzplugin.Translator{Translates: []blitzplugin.Translation{pair}, Translate: func(_ context.Context, _ *blitzplugin.Batch, emit blitzplugin.Emit) error {
			return emit(blitzplugin.NewRecord(wrapperspb.Int64(1)))
		}},
	})
	stream := brokenStream{ctx: t.Context()}
	assertStatus(t, service.Generate(tickRequest(0), stream), codes.Internal, "connection lost")
	assert.Equal(t, 3, sent, "the plugin learns of it with the first message that is full")
	_, err := service.Consume(t.Context(), &pluginv1.ConsumeRequest{Translation: translation(pair)})
	require.NoError(t, err)
	assertStatus(t, service.Generate(&pluginv1.GenerateRequest{
		Purpose: &pluginv1.GenerateRequest_Translation{Translation: translation(pair)},
	}, stream), codes.Internal, "connection lost")
}

func TestTickThatEndsWhileTheEnvironmentChanges(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	plugin := producer(produceNothing)
	plugin.EnvironmentChanged = func(context.Context, *blitzplugin.Snapshot) error {
		close(entered)
		<-release
		return nil
	}
	host := running(t, plugin)
	changed := make(chan error, 1)
	go func() { changed <- host.ChangeEnvironment() }()
	<-entered
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	stream, err := host.Client.Generate(ctx, tickRequest(0))
	require.NoError(t, err)
	_, err = stream.Recv()
	assertStatus(t, err, codes.DeadlineExceeded, "")
	close(release)
	require.NoError(t, <-changed)
	_, err = host.Produce(1)
	assert.NoError(t, err, "it has given its turn back")
}
