package blitzplugin

import (
	"context"
	"errors"
	"maps"
	"math"
	"slices"
	"strings"
	"sync"

	environmentv1 "github.com/observiq/blitz/proto/blitz/environment/v1"
	pluginv1 "github.com/observiq/blitz/proto/blitz/plugin/v1"
	pushv1 "github.com/observiq/blitz/proto/blitz/push/v1"
	"golang.org/x/sync/semaphore"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// schemaVersion is the newest version of blitz.environment.v1.Environment that
// the SDK reads.
const schemaVersion = 1

// Service serves blitz.plugin.v1 for one plugin. Serve makes one, so only code
// that runs a plugin in another way needs it.
type Service struct {
	pluginv1.UnimplementedPluginServiceServer

	plugin      Plugin
	description *pluginv1.DescribeResponse
	turns       *turns

	// A call reads these in its turn, and only one that runs alone changes them.
	initialized bool
	seed        int64
	snapshot    *Snapshot

	translated map[Translation][]*pluginv1.GenerateResponse // in the turn of the Translator
	started    bool                                         // in the turn of the Effector

	// The calls of a PushAdapter overlap with all others, so they take no turn. Each holds
	// a place here instead, so that Close can wait for them.
	pushing *semaphore.Weighted
	mu      sync.Mutex
	unheard error // why the PushAdapter did not stop, when Blitz had gone
}

// NewService checks what the plugin declares, and returns the service for it.
func NewService(p Plugin) (*Service, error) {
	if p.PushAdapter != nil && p.Effector == nil {
		// Its server is a side effect, although it has calls of its own to start and stop.
		nothing := func(context.Context) error { return nil }
		p.Effector = &Effector{Start: nothing, Stop: nothing}
	}
	description, err := describe(p)
	if err != nil {
		return nil, err
	}
	// The caller may still change what the pointers lead to.
	p.Producer, p.Output, p.Translator = clone(p.Producer), clone(p.Output), clone(p.Translator)
	p.Effector, p.DatagenProvider = clone(p.Effector), clone(p.DatagenProvider)
	p.PushAdapter = clone(p.PushAdapter)
	return &Service{
		plugin:      p,
		description: description,
		turns:       newTurns(),
		translated:  map[Translation][]*pluginv1.GenerateResponse{},
		pushing:     semaphore.NewWeighted(math.MaxInt64),
	}, nil
}

func clone[T any](p *T) *T {
	if p == nil {
		return nil
	}
	c := *p
	return &c
}

// Register adds what the plugin serves to a gRPC server.
func (s *Service) Register(server grpc.ServiceRegistrar) {
	pluginv1.RegisterPluginServiceServer(server, s)
	if s.plugin.PushAdapter != nil {
		pushv1.RegisterPushAdapterServiceServer(server, &pushService{service: s, adapter: s.plugin.PushAdapter})
	}
}

// Describe reports what the plugin is and can do.
func (s *Service) Describe(context.Context, *pluginv1.DescribeRequest) (*pluginv1.DescribeResponse, error) {
	return s.description, nil
}

// Contribute returns the plugin's part of the environment.
func (s *Service) Contribute(ctx context.Context, req *pluginv1.ContributeRequest) (*pluginv1.ContributeResponse, error) {
	if s.plugin.DatagenProvider == nil {
		return nil, undeclared("DatagenProvider")
	}
	var resp *pluginv1.ContributeResponse
	err := s.call(ctx, alone, func() error {
		request, err := newContributeRequest(req, s.description.GetDatagenProvider().GetClaims())
		if err != nil {
			return err
		}
		contribution, err := s.plugin.DatagenProvider.Contribute(ctx, request)
		if err != nil {
			return err
		}
		resp, err = request.response(contribution)
		return err
	})
	return resp, err
}

// Initialize hands the configuration, seed and first environment to the plugin.
func (s *Service) Initialize(ctx context.Context, req *pluginv1.InitializeRequest) (*pluginv1.InitializeResponse, error) {
	return &pluginv1.InitializeResponse{}, s.call(ctx, alone, func() error {
		if s.initialized {
			return Errorf(codes.FailedPrecondition, "the plugin is already initialized")
		}
		if err := checkSchema(req.GetEnvironmentContext().GetEnvironment()); err != nil {
			return err
		}
		snapshot := &Snapshot{req.GetEnvironmentContext()}
		if s.plugin.Initialize != nil {
			request := &InitializeRequest{Config: Config{req.GetConfig()}, Seed: req.GetSeed(), Snapshot: snapshot}
			if err := s.plugin.Initialize(ctx, request); err != nil {
				return err
			}
		}
		s.initialized, s.seed, s.snapshot = true, req.GetSeed(), snapshot
		return nil
	})
}

// OnEnvironmentChange replaces the environment.
func (s *Service) OnEnvironmentChange(ctx context.Context, req *pluginv1.OnEnvironmentChangeRequest) (*pluginv1.OnEnvironmentChangeResponse, error) {
	return &pluginv1.OnEnvironmentChangeResponse{}, s.callInitialized(ctx, alone, func() error {
		if err := checkSchema(req.GetEnvironmentContext().GetEnvironment()); err != nil {
			return err
		}
		s.snapshot = &Snapshot{req.GetEnvironmentContext()}
		if s.plugin.EnvironmentChanged == nil {
			return nil
		}
		return s.plugin.EnvironmentChanged(ctx, s.snapshot)
	})
}

// Generate sends the records of a tick, or the results of a translation.
func (s *Service) Generate(req *pluginv1.GenerateRequest, stream grpc.ServerStreamingServer[pluginv1.GenerateResponse]) error {
	ctx := stream.Context()
	switch purpose := req.GetPurpose().(type) {
	case *pluginv1.GenerateRequest_Tick:
		if s.plugin.Producer == nil {
			return undeclared("Producer")
		}
		return s.callInitialized(ctx, producing, func() error {
			tick := &Tick{
				Index:    purpose.Tick.GetIndex(),
				Time:     purpose.Tick.GetTime().AsTime(),
				Random:   DeriveRandom(s.seed, purpose.Tick.GetIndex()),
				Snapshot: s.snapshot,
			}
			e := newEmitter(ctx, s.description.GetProducer().GetTypeUrls(), stream.Send)
			return e.run(func(emit Emit) error { return s.plugin.Producer.Produce(ctx, tick, emit) })
		})
	case *pluginv1.GenerateRequest_Translation:
		if s.plugin.Translator == nil {
			return undeclared("Translator")
		}
		return s.callInitialized(ctx, translating, func() error {
			pair, err := s.pair(purpose.Translation)
			if err != nil {
				return err
			}
			parts := s.translated[pair]
			delete(s.translated, pair)
			for _, part := range parts {
				if err := stream.Send(part); err != nil {
					return err
				}
			}
			return nil
		})
	}
	return status.Error(codes.InvalidArgument, "the request has no purpose that this version of the interface knows")
}

// Consume delivers a batch, or translates it and keeps the results for Generate.
func (s *Service) Consume(ctx context.Context, req *pluginv1.ConsumeRequest) (*pluginv1.ConsumeResponse, error) {
	batch := &Batch{Records: req.GetRecords()}
	var err error
	switch {
	case req.GetTranslation() == nil && s.plugin.Output == nil:
		err = undeclared("Output")
	case req.GetTranslation() == nil:
		err = s.callInitialized(ctx, delivering, func() error {
			batch.Snapshot = s.snapshot
			return s.plugin.Output.Deliver(ctx, batch)
		})
	case s.plugin.Translator == nil:
		err = undeclared("Translator")
	default:
		err = s.callInitialized(ctx, translating, func() error { return s.translate(ctx, batch, req.GetTranslation()) })
	}
	if err != nil {
		return nil, err
	}
	batch.mu.Lock()
	defer batch.mu.Unlock()
	resp := &pluginv1.ConsumeResponse{}
	for _, index := range slices.Sorted(maps.Keys(batch.rejected)) {
		resp.Rejected = append(resp.Rejected, &pluginv1.RejectedRecord{
			Index: uint32(index), // #nosec G115 -- Reject checks the index
			// The reason may quote anything, and text that is not UTF-8 would fail the answer.
			Reason: strings.ToValidUTF8(batch.rejected[index], "\uFFFD"),
		})
	}
	return resp, nil
}

func (s *Service) translate(ctx context.Context, batch *Batch, translation *pluginv1.Translation) error {
	pair, err := s.pair(translation)
	if err != nil {
		return err
	}
	delete(s.translated, pair)
	batch.Translation, batch.Snapshot = pair, s.snapshot
	var parts []*pluginv1.GenerateResponse
	e := newEmitter(ctx, []string{pair.To}, func(part *pluginv1.GenerateResponse) error {
		parts = append(parts, part)
		return nil
	})
	if err := e.run(func(emit Emit) error { return s.plugin.Translator.Translate(ctx, batch, emit) }); err != nil {
		return err
	}
	s.translated[pair] = parts
	return nil
}

func (s *Service) pair(translation *pluginv1.Translation) (Translation, error) {
	pair := Translation{From: translation.GetFromTypeUrl(), To: translation.GetToTypeUrl()}
	for _, declared := range s.description.GetTranslator().GetTranslations() {
		if declared.GetFromTypeUrl() == pair.From && declared.GetToTypeUrl() == pair.To {
			return pair, nil
		}
	}
	return pair, Errorf(codes.InvalidArgument, "the plugin has no translation from %q to %q", pair.From, pair.To)
}

// Start begins the plugin's side effects.
func (s *Service) Start(ctx context.Context, _ *pluginv1.StartRequest) (*pluginv1.StartResponse, error) {
	if s.plugin.Effector == nil {
		return nil, undeclared("Effector")
	}
	return &pluginv1.StartResponse{}, s.callInitialized(ctx, effecting, func() error {
		if s.started {
			return Errorf(codes.FailedPrecondition, "the plugin is already started")
		}
		s.started = true // Even if it fails, because it may have done half of it.
		return s.plugin.Effector.Start(ctx)
	})
}

// Stop ends the plugin's side effects.
func (s *Service) Stop(ctx context.Context, _ *pluginv1.StopRequest) (*pluginv1.StopResponse, error) {
	if s.plugin.Effector == nil {
		return nil, undeclared("Effector")
	}
	return &pluginv1.StopResponse{}, s.stop(ctx)
}

func (s *Service) stop(ctx context.Context) error {
	return s.call(ctx, effecting, func() error {
		if !s.started {
			return nil
		}
		if err := s.plugin.Effector.Stop(ctx); err != nil {
			return err
		}
		s.started = false
		return nil
	})
}

// Close ends side effects that Blitz did not stop, and waits until no call is
// running. The last thing that Listen does is to stop a PushAdapter, so that is over
// too. Call it once nothing can arrive anymore. It returns an error when ctx ends first
// or when the plugin fails to stop.
func (s *Service) Close(ctx context.Context) error {
	stopped := make(chan error, 1)
	go func() { stopped <- s.stop(ctx) }() // The plugin may ignore the end of ctx.
	select {
	case err := <-stopped:
		return errors.Join(err, s.waitIdle(ctx))
	case <-ctx.Done():
		return ctx.Err()
	}
}

// waitIdle waits until no call is running, and returns an error of the PushAdapter that
// nobody has heard of.
func (s *Service) waitIdle(ctx context.Context) error {
	if err := s.pushing.Acquire(ctx, math.MaxInt64); err != nil {
		return err
	}
	s.pushing.Release(math.MaxInt64)
	s.mu.Lock()
	unheard := s.unheard
	s.unheard = nil
	s.mu.Unlock()
	leave, err := s.turns.enter(ctx, alone)
	if err == nil {
		leave()
	}
	return errors.Join(unheard, err)
}

// push lets in a call of a PushAdapter, but none that Blitz has given up on, since Close
// may be over by then. The caller runs leave when the call is over.
func (s *Service) push(ctx context.Context) (leave func(), err error) {
	if err := s.pushing.Acquire(ctx, 1); err != nil {
		return nil, status.FromContextError(err).Err()
	}
	return func() { s.pushing.Release(1) }, nil
}

// call runs a call in its turn, and turns its error or panic into a gRPC error.
func (s *Service) call(ctx context.Context, t turn, run func() error) error {
	leave, err := s.turns.enter(ctx, t)
	if err != nil {
		return status.FromContextError(err).Err()
	}
	defer leave()
	return toStatus(ctx, guard(run))
}

func (s *Service) callInitialized(ctx context.Context, t turn, run func() error) error {
	return s.call(ctx, t, func() error {
		if !s.initialized {
			return Errorf(codes.FailedPrecondition, "the plugin is not initialized")
		}
		return run()
	})
}

func undeclared(capability string) error {
	return status.Errorf(codes.Unimplemented, "the plugin does not declare the capability %s", capability)
}

func checkSchema(environment *environmentv1.Environment) error {
	if version := environment.GetSchemaVersion(); version == 0 || version > schemaVersion {
		return Errorf(codes.FailedPrecondition,
			"the environment has schema version %d, but this plugin reads only up to version %d", version, schemaVersion)
	}
	return nil
}

// turn is what a call may overlap with: the calls with another turn, except for
// alone.
type turn int

const (
	producing turn = iota
	delivering
	translating
	effecting
	alone
)

// turns lets in one call per capability at a time, and some calls only alone. The
// host keeps to that too. But a call it has given up on may still be running here
// when the next one arrives, so the next one waits.
type turns struct {
	each [alone]*semaphore.Weighted
	all  *semaphore.Weighted // has a place for each of the turns
}

func newTurns() *turns {
	t := &turns{all: semaphore.NewWeighted(int64(alone))}
	for i := range t.each {
		t.each[i] = semaphore.NewWeighted(1)
	}
	return t
}

// enter waits for a turn. The caller runs leave when the call is over.
func (t *turns) enter(ctx context.Context, which turn) (leave func(), err error) {
	if which == alone {
		if err := t.all.Acquire(ctx, int64(alone)); err != nil {
			return nil, err
		}
		return func() { t.all.Release(int64(alone)) }, nil
	}
	if err := t.each[which].Acquire(ctx, 1); err != nil {
		return nil, err
	}
	if err := t.all.Acquire(ctx, 1); err != nil {
		t.each[which].Release(1)
		return nil, err
	}
	return func() {
		t.all.Release(1)
		t.each[which].Release(1)
	}, nil
}
