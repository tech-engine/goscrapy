package engine

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tech-engine/goscrapy/pkg/core"
	"github.com/tech-engine/goscrapy/pkg/logger"
	"github.com/tech-engine/goscrapy/pkg/signal"
)

type engineTestScheduler struct {
	started  bool
	isActive atomic.Bool
}

func newEngineTestScheduler() *engineTestScheduler {
	s := &engineTestScheduler{}
	s.isActive.Store(true)
	return s
}

func (s *engineTestScheduler) Start(ctx context.Context) error {
	s.started = true
	<-ctx.Done()
	s.stop()
	return nil
}
func (s *engineTestScheduler) IsActive() bool {
	return s.isActive.Load()
}
func (s *engineTestScheduler) stop() error {
	s.isActive.Store(false)
	return nil
}
func (s *engineTestScheduler) Schedule(req *core.Request, cbName string) error { return nil }
func (s *engineTestScheduler) NextRequest(ctx context.Context) (*core.Request, string, core.TaskHandle, error) {
	<-ctx.Done()
	return nil, "", nil, ctx.Err()
}
func (s *engineTestScheduler) Ack(handle core.TaskHandle) error  { return nil }
func (s *engineTestScheduler) Nack(handle core.TaskHandle) error { return nil }

type engineTestWorkerPool struct {
	started bool
	results chan IResult
}

// mock worker pool
func newEngineTestWorkerPool() *engineTestWorkerPool {
	return &engineTestWorkerPool{
		results: make(chan IResult),
	}
}

func (wp *engineTestWorkerPool) Start(ctx context.Context) error {
	wp.started = true
	<-ctx.Done()
	wp.Stop()
	return nil
}

func (wp *engineTestWorkerPool) Stop() {
	close(wp.results)
}

func (wp *engineTestWorkerPool) ReleaseResult(res IResult) {}
func (wp *engineTestWorkerPool) Submit(ctx context.Context, req *core.Request, cbName string, handle core.TaskHandle) error {
	return nil
}
func (wp *engineTestWorkerPool) Results() <-chan IResult {
	return wp.results
}

type engineTestPipelineManager struct {
	started bool
}

func (pm *engineTestPipelineManager) Start(ctx context.Context) error {
	pm.started = true
	<-ctx.Done()
	return nil
}
func (pm *engineTestPipelineManager) Push(out core.IOutput[any])      {}
func (pm *engineTestPipelineManager) Add(pipelines ...IPipeline[any]) {}
func (pm *engineTestPipelineManager) Stop()                           {}

func TestEngine_Lifecycle(t *testing.T) {
	s := newEngineTestScheduler()
	wp := newEngineTestWorkerPool()
	pm := &engineTestPipelineManager{}

	eng, err := New(&Config[any]{
		Scheduler:       s,
		WorkerPool:      wp,
		PipelineManager: pm,
	})
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	err = eng.Start(ctx)
	assert.NoError(t, err)

	assert.True(t, s.started)
	assert.True(t, wp.started)
	assert.True(t, pm.started)
}

type mySpider struct{}

func (s *mySpider) Parse(ctx context.Context, r core.IResponseReader) {}

type badSpider struct{}

func TestEngine_RegisterSpider(t *testing.T) {
	eng, err := New(&Config[any]{
		Scheduler:       newEngineTestScheduler(),
		WorkerPool:      newEngineTestWorkerPool(),
		PipelineManager: &engineTestPipelineManager{},
	})
	require.NoError(t, err)

	err = eng.RegisterSpider(&mySpider{})
	assert.NoError(t, err)

	// Test invalid spider (no parse method)
	err = eng.RegisterSpider(&badSpider{})
	assert.Error(t, err)
}
func TestEngine_GracefulShutdownWithResults(t *testing.T) {
	s := newEngineTestScheduler()
	wp := newEngineTestWorkerPool()
	pm := &engineTestPipelineManager{}
	cbRegistry := NewCallbackRegistry()

	var callbackCalled atomic.Bool
	cbRegistry.Register("test_cb", func(ctx context.Context, r core.IResponseReader) {
		callbackCalled.Store(true)
	})

	eng, err := New(&Config[any]{
		Scheduler:        s,
		WorkerPool:       wp,
		PipelineManager:  pm,
		CallbackRegistry: cbRegistry,
	})
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(context.Background())

	// start engine
	done := make(chan error, 1)
	go func() {
		done <- eng.Start(ctx)
	}()

	// give it a moment to start
	time.Sleep(50 * time.Millisecond)

	// inject a result into the pool's results channel
	res := &engineTestResult{
		callbackName: "test_cb",
	}

	// we use a goroutine to send because the results channel in mock might be unbuffered
	go func() {
		wp.results <- res
		// trigger shutdown after sending result
		// cancel would cancel the context and this would then stop the engine
		// and we would recieve on done channel below.
		time.Sleep(10 * time.Millisecond)
		cancel()
	}()

	// wait for engine to stop
	select {
	case err := <-done:
		assert.NoError(t, err)
	case <-time.After(1 * time.Second):
		t.Fatal("Engine did not shut down gracefully")
	}

	// verify the callback was called (meaning the result was drained and handled)
	assert.True(t, callbackCalled.Load(), "Callback should have been executed before engine stopped")
}

// keeps what's scheduled, like a task queue
type engineTestQueue struct {
	*engineTestScheduler
	reqs  []*core.Request
	names []string
	// returned by Schedule when set, e.g. a full queue
	err error
}

func (q *engineTestQueue) Schedule(req *core.Request, cbName string) error {
	if q.err != nil {
		return q.err
	}
	q.reqs = append(q.reqs, req)
	q.names = append(q.names, cbName)
	return nil
}

func newTestEngine(t *testing.T, s IScheduler) *Engine[any] {
	eng, err := New(&Config[any]{
		Scheduler:       s,
		WorkerPool:      newEngineTestWorkerPool(),
		PipelineManager: &engineTestPipelineManager{},
	})
	require.NoError(t, err)
	return eng
}

type callbackSpider struct{ called string }

func (s *callbackSpider) ParseItem(ctx context.Context, r core.IResponseReader) {
	s.called = "ParseItem"
}

func (s *callbackSpider) parseList(ctx context.Context, r core.IResponseReader) {
	s.called = "parseList"
}

func TestEngine_CallbackScheduledElsewhere(t *testing.T) {
	q := &engineTestQueue{engineTestScheduler: newEngineTestScheduler()}
	a := newTestEngine(t, q)
	sa := &callbackSpider{}
	a.Schedule(&core.Request{}, sa.ParseItem)
	a.Schedule(&core.Request{}, sa.parseList)

	// another process, with its own spider, pulls them from the shared queue
	b := newTestEngine(t, newEngineTestScheduler())
	sb := &callbackSpider{}
	require.NoError(t, b.RegisterSpider(sb))

	cb, ok := b.resolve(&engineTestResult{request: q.reqs[0], callbackName: q.names[0]})
	require.True(t, ok)
	cb(t.Context(), nil)
	assert.Equal(t, "ParseItem", sb.called)
	assert.Empty(t, sa.called)

	// unexported methods can't be found
	_, ok = b.resolve(&engineTestResult{callbackName: q.names[1]})
	assert.False(t, ok)

	// the process that scheduled them runs both
	cb, ok = a.resolve(&engineTestResult{callbackName: q.names[1]})
	require.True(t, ok)
	cb(t.Context(), nil)
	assert.Equal(t, "parseList", sa.called)
}

func TestEngine_ClosuresOfOneLiteral(t *testing.T) {
	q := &engineTestQueue{engineTestScheduler: newEngineTestScheduler()}
	eng := newTestEngine(t, q)

	var got []int
	for i := range 3 {
		eng.Schedule(&core.Request{}, func(ctx context.Context, r core.IResponseReader) {
			got = append(got, i)
		})
	}

	for i, req := range q.reqs {
		cb, ok := eng.resolve(&engineTestResult{request: req, callbackName: q.names[i]})
		require.True(t, ok)
		cb(t.Context(), nil)
	}
	assert.Equal(t, []int{0, 1, 2}, got)
}

func TestEngine_DropsDuplicates(t *testing.T) {
	q := &engineTestQueue{engineTestScheduler: newEngineTestScheduler()}
	signals := signal.New[any]()
	eng, err := New(&Config[any]{
		Scheduler:       q,
		WorkerPool:      newEngineTestWorkerPool(),
		PipelineManager: &engineTestPipelineManager{},
		Signals:         signals,
		DupeStore:       NewDupeStore(0),
	})
	require.NoError(t, err)

	var dropped []error
	signals.OnRequestDropped(func(_ context.Context, _ *core.Request, err error) {
		dropped = append(dropped, err)
	})

	cb := func(context.Context, core.IResponseReader) {}
	newRequest := func() *core.Request { return (&core.Request{}).Url("http://example.com/a") }
	eng.Schedule(newRequest(), cb)
	eng.Schedule(newRequest(), cb)
	eng.Schedule(newRequest().DontFilter(), cb)
	eng.Schedule(newRequest().CookieJar("account1"), cb)

	assert.Len(t, q.reqs, 3, "the duplicate isn't queued")
	assert.Equal(t, []error{ErrDuplicateRequest}, dropped)
	assert.Equal(t, int64(3), eng.ActiveCount(), "the duplicate isn't counted")
}

// counts warnings
type warnLogger struct {
	core.ILogger
	warns atomic.Int32
}

func (l *warnLogger) Warnf(string, ...any) { l.warns.Add(1) }

func TestEngine_RejectedRequestDropped(t *testing.T) {
	q := &engineTestQueue{engineTestScheduler: newEngineTestScheduler(), err: errors.New("queue full")}
	signals := signal.New[any]()
	log := &warnLogger{ILogger: logger.NewNoopLogger()}
	eng, err := New(&Config[any]{
		Scheduler:       q,
		WorkerPool:      newEngineTestWorkerPool(),
		PipelineManager: &engineTestPipelineManager{},
		Signals:         signals,
		Logger:          log,
	})
	require.NoError(t, err)

	var dropped []error
	signals.OnRequestDropped(func(_ context.Context, _ *core.Request, err error) {
		dropped = append(dropped, err)
	})

	for range 3 {
		eng.Schedule((&core.Request{}).Url("http://example.com/a"), func(context.Context, core.IResponseReader) {})
	}
	assert.Equal(t, []error{q.err, q.err, q.err}, dropped)
	assert.Equal(t, int32(1), log.warns.Load(), "further errors suppressed, as the warning says")
	assert.Zero(t, eng.ActiveCount())
}

func TestEngine_NoDupeStoreKeepsDuplicates(t *testing.T) {
	q := &engineTestQueue{engineTestScheduler: newEngineTestScheduler()}
	eng := newTestEngine(t, q)

	cb := func(context.Context, core.IResponseReader) {}
	eng.Schedule((&core.Request{}).Url("http://example.com/a"), cb)
	eng.Schedule((&core.Request{}).Url("http://example.com/a"), cb)
	assert.Len(t, q.reqs, 2)
}

type engineTestResult struct {
	request      *core.Request
	callbackName string
}

func (r *engineTestResult) Request() *core.Request         { return r.request }
func (r *engineTestResult) Response() core.IResponseReader { return nil }
func (r *engineTestResult) CallbackName() string           { return r.callbackName }
func (r *engineTestResult) TaskHandle() core.TaskHandle    { return nil }
func (r *engineTestResult) Error() error                   { return nil }
func (r *engineTestResult) Release()                       {}

// laneTestScheduler gives plain requests from NextRequest and slow ones from its lane
type laneTestScheduler struct {
	*engineTestScheduler
	plain, slow chan *core.Request
}

func (s *laneTestScheduler) NextRequest(ctx context.Context) (*core.Request, string, core.TaskHandle, error) {
	return s.pull(ctx, s.plain)
}

func (s *laneTestScheduler) Lanes() []string { return []string{"slow"} }

func (s *laneTestScheduler) NextRequestFor(ctx context.Context, lane string) (*core.Request, string, core.TaskHandle, error) {
	return s.pull(ctx, s.slow)
}

func (s *laneTestScheduler) pull(ctx context.Context, reqs chan *core.Request) (*core.Request, string, core.TaskHandle, error) {
	select {
	case req := <-reqs:
		return req, "cb", nil, nil
	case <-ctx.Done():
		return nil, "", nil, ctx.Err()
	}
}

// laneTestWorkerPool holds slow requests in Submit, as a full lane does
type laneTestWorkerPool struct {
	*engineTestWorkerPool
	plain, slow atomic.Int32
}

func (wp *laneTestWorkerPool) Submit(ctx context.Context, req *core.Request, cbName string, handle core.TaskHandle) error {
	if req.Downloader_ == "slow" {
		wp.slow.Add(1)
		<-ctx.Done()
		return ctx.Err()
	}
	wp.plain.Add(1)
	return nil
}

func TestEngine_LanesPulledApart(t *testing.T) {
	s := &laneTestScheduler{
		engineTestScheduler: newEngineTestScheduler(),
		plain:               make(chan *core.Request, 3),
		slow:                make(chan *core.Request, 2),
	}
	wp := &laneTestWorkerPool{engineTestWorkerPool: newEngineTestWorkerPool()}

	eng, err := New(&Config[any]{
		Scheduler:       s,
		WorkerPool:      wp,
		PipelineManager: &engineTestPipelineManager{},
	})
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- eng.Start(ctx) }()

	// a slow request holds up its lane's pulls only
	for range 2 {
		s.slow <- (&core.Request{}).Downloader("slow")
	}
	for range 3 {
		s.plain <- &core.Request{}
	}
	assert.Eventually(t, func() bool {
		return wp.plain.Load() == 3 && wp.slow.Load() == 1
	}, time.Second, 10*time.Millisecond)

	cancel()
	require.NoError(t, <-done)
	assert.Equal(t, int32(1), wp.slow.Load())
}
