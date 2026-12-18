package gos

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tech-engine/goscrapy/pkg/builtin/pipelines/testutils"
	"github.com/tech-engine/goscrapy/pkg/core"
	"github.com/tech-engine/goscrapy/pkg/downloader"
	"github.com/tech-engine/goscrapy/pkg/engine"
	"github.com/tech-engine/goscrapy/pkg/logger"
	"github.com/tech-engine/goscrapy/pkg/middlewaremanager"
	"github.com/tech-engine/goscrapy/pkg/scheduler"
	ts "github.com/tech-engine/goscrapy/pkg/telemetry/stats"
	"github.com/tech-engine/goscrapy/pkg/worker"
)

type collectPipeline struct {
	mu      sync.Mutex
	items   []*testutils.DummyRecord
	done    chan struct{}
	openErr error
}

func (p *collectPipeline) Open(context.Context) error { return p.openErr }
func (p *collectPipeline) Close()                     {}

func (p *collectPipeline) ProcessItem(_ engine.IPipelineItem, out core.IOutput[*testutils.DummyRecord]) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.items = append(p.items, out.Record())
	if p.done != nil {
		close(p.done)
	}
	return nil
}

type testSpider struct {
	ICoreSpider[*testutils.DummyRecord]
	url        string
	downloader string
}

func (s *testSpider) Open(ctx context.Context) {
	s.Parse(s.Request(ctx).Url(s.url).Downloader(s.downloader), s.parse)
}

func (s *testSpider) parse(ctx context.Context, resp core.IResponseReader) {
	s.Yield(&testutils.DummyRecord{Id: "1", Name: string(resp.Bytes())})
}

func newTestApp(t *testing.T, pipeline *collectPipeline) *App[*testutils.DummyRecord] {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "rick")
	}))
	t.Cleanup(srv.Close)

	app, err := New[*testutils.DummyRecord](&Config{Logger: logger.NewNoopLogger()})
	require.NoError(t, err)

	if pipeline != nil {
		app.WithPipelines(pipeline)
	}
	app.RegisterSpider(&testSpider{ICoreSpider: app, url: srv.URL})
	return app
}

func TestAppWaitAutoExit(t *testing.T) {
	pipeline := &collectPipeline{}
	app := newTestApp(t, pipeline)

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	go app.Start(ctx)
	require.NoError(t, app.Wait(true))
	require.NoError(t, ctx.Err(), "Wait(true) should return once idle")

	require.Len(t, pipeline.items, 1)
	assert.Equal(t, "rick", pipeline.items[0].Name)
}

func TestAppWaitAutoExitNoPipelines(t *testing.T) {
	app := newTestApp(t, nil)

	var items []*testutils.DummyRecord
	app.OnItemScraped(func(_ context.Context, item *testutils.DummyRecord) {
		items = append(items, item)
	})

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	go app.Start(ctx)
	require.NoError(t, app.Wait(true))
	require.NoError(t, ctx.Err(), "Wait(true) should return once idle")

	require.Len(t, items, 1)
	assert.Equal(t, "rick", items[0].Name)
}

func TestAppWaitAfterIdle(t *testing.T) {
	pipeline := &collectPipeline{}
	app := newTestApp(t, pipeline)

	idle := make(chan struct{})
	closeIdle := sync.OnceFunc(func() { close(idle) })
	app.OnSpiderIdle(func(context.Context) { closeIdle() })

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	go app.Start(ctx)
	<-idle
	require.NoError(t, app.Wait(true))
	require.NoError(t, ctx.Err(), "Wait(true) should return when already idle")

	require.Len(t, pipeline.items, 1)
}

// idleSpider schedules one more request the first time it goes idle
type idleSpider struct {
	testSpider
	more atomic.Bool
}

func (s *idleSpider) Idle(ctx context.Context) {
	if !s.more.Swap(true) {
		s.Parse(s.Request(ctx).Url(s.url), s.parse)
	}
}

func TestAppWaitIdleSchedules(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "rick")
	}))
	t.Cleanup(srv.Close)

	app, err := New[*testutils.DummyRecord](&Config{Logger: logger.NewNoopLogger()})
	require.NoError(t, err)

	pipeline := &collectPipeline{}
	app.WithPipelines(pipeline)
	app.RegisterSpider(&idleSpider{testSpider: testSpider{ICoreSpider: app, url: srv.URL}})

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	go app.Start(ctx)
	require.NoError(t, app.Wait(true))
	require.NoError(t, ctx.Err(), "Wait(true) should return once idle")

	assert.Len(t, pipeline.items, 2, "Wait(true) must not exit when Idle schedules more")
}

// sharedQueue stands in for a queue shared by processes, e.g. Redis, its tasks by lane
type sharedQueue struct {
	mu       sync.Mutex
	tasks    map[string][]scheduler.QueuedTask
	inflight int64
}

func (q *sharedQueue) Pending(context.Context) (int64, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	n := q.inflight
	for _, tasks := range q.tasks {
		n += int64(len(tasks))
	}
	return n, nil
}

// queueView is one process's view of a sharedQueue's lane, it only pushes when pull is false
type queueView struct {
	*sharedQueue
	pull bool
	lane string
}

func (v *queueView) Lane(name string) scheduler.ITaskQueue {
	return &queueView{sharedQueue: v.sharedQueue, pull: v.pull, lane: name}
}

func (v *queueView) Push(_ context.Context, task scheduler.QueuedTask) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.tasks == nil {
		v.tasks = make(map[string][]scheduler.QueuedTask)
	}
	v.tasks[v.lane] = append(v.tasks[v.lane], task)
	return nil
}

func (v *queueView) Pull(ctx context.Context) (scheduler.QueuedTask, core.TaskHandle, error) {
	for {
		if v.pull {
			v.mu.Lock()
			if tasks := v.tasks[v.lane]; len(tasks) > 0 {
				task := tasks[0]
				v.tasks[v.lane] = tasks[1:]
				v.inflight++
				v.mu.Unlock()
				return task, task, nil
			}
			v.mu.Unlock()
		}

		select {
		case <-ctx.Done():
			return scheduler.QueuedTask{}, nil, ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func (v *queueView) Ack(context.Context, core.TaskHandle) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.inflight--
	return nil
}

func (v *queueView) Nack(_ context.Context, handle core.TaskHandle) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.inflight--
	v.tasks[v.lane] = append(v.tasks[v.lane], handle.(scheduler.QueuedTask))
	return nil
}

func TestAppWaitSharedQueue(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "rick")
	}))
	t.Cleanup(srv.Close)

	queue := &sharedQueue{}
	newApp := func(pull bool) (*App[*testutils.DummyRecord], *collectPipeline) {
		app, err := New[*testutils.DummyRecord](&Config{
			Logger:    logger.NewNoopLogger(),
			TaskQueue: &queueView{sharedQueue: queue, pull: pull},
		})
		require.NoError(t, err)

		pipeline := &collectPipeline{}
		app.WithPipelines(pipeline)
		app.RegisterSpider(&testSpider{ICoreSpider: app, url: srv.URL})
		return app, pipeline
	}

	// the seeder never pulls, so the worker runs its request too
	seeder, seeded := newApp(false)
	worker, worked := newApp(true)

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	go seeder.Start(ctx)
	require.Eventually(t, func() bool {
		n, _ := queue.Pending(ctx)
		return n == 1
	}, 5*time.Second, 10*time.Millisecond)
	go worker.Start(ctx)

	seederErr := make(chan error, 1)
	go func() { seederErr <- seeder.Wait(true) }()
	require.NoError(t, worker.Wait(true))
	require.NoError(t, <-seederErr)
	require.NoError(t, ctx.Err(), "both should exit once the shared queue is done")

	assert.Empty(t, seeded.items)
	assert.Len(t, worked.items, 2, "the worker must not exit before the seeder's request is done")
}

// itemSpider only seeds when seed is set, a worker then knows ParseItem only by its name
type itemSpider struct {
	testSpider
	seed bool
}

func (s *itemSpider) Open(ctx context.Context) {
	if s.seed {
		s.Parse(s.Request(ctx).Url(s.url), s.ParseItem)
	}
}

func (s *itemSpider) ParseItem(ctx context.Context, resp core.IResponseReader) {
	s.Yield(&testutils.DummyRecord{Id: "1", Name: string(resp.Bytes())})
}

func TestAppSharedQueueCallback(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "rick")
	}))
	t.Cleanup(srv.Close)

	queue := &sharedQueue{}
	newApp := func(pull, seed bool) (*App[*testutils.DummyRecord], *collectPipeline) {
		app, err := New[*testutils.DummyRecord](&Config{
			Logger:    logger.NewNoopLogger(),
			TaskQueue: &queueView{sharedQueue: queue, pull: pull},
		})
		require.NoError(t, err)

		pipeline := &collectPipeline{}
		app.WithPipelines(pipeline)
		app.RegisterSpider(&itemSpider{testSpider: testSpider{ICoreSpider: app, url: srv.URL}, seed: seed})
		return app, pipeline
	}

	seeder, seeded := newApp(false, true)
	worker, worked := newApp(true, false)

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	go seeder.Start(ctx)
	require.Eventually(t, func() bool {
		n, _ := queue.Pending(ctx)
		return n == 1
	}, 5*time.Second, 10*time.Millisecond)
	go worker.Start(ctx)

	seederErr := make(chan error, 1)
	go func() { seederErr <- seeder.Wait(true) }()
	require.NoError(t, worker.Wait(true))
	require.NoError(t, <-seederErr)

	assert.Empty(t, seeded.items)
	require.Len(t, worked.items, 1, "the worker runs a callback it never scheduled")
	assert.Equal(t, "rick", worked.items[0].Name)
}

// laneItemSpider seeds requests for the slow downloader and plain ones
type laneItemSpider struct {
	itemSpider
	errors atomic.Int32
}

func (s *laneItemSpider) Open(ctx context.Context) {
	if !s.seed {
		return
	}
	for range 2 {
		s.Parse(s.Request(ctx).Url(s.url).Downloader("slow"), s.ParseItem)
		s.Parse(s.Request(ctx).Url(s.url), s.ParseItem)
	}
}

func (s *laneItemSpider) Error(ctx context.Context, err error) { s.errors.Add(1) }

func TestAppSharedQueueLanes(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "rick")
	}))
	t.Cleanup(srv.Close)

	queue := &sharedQueue{}
	newApp := func(seed bool, downloaders map[string]http.RoundTripper) (*App[*testutils.DummyRecord], *collectPipeline, *laneItemSpider) {
		app, err := New[*testutils.DummyRecord](&Config{
			Logger:      logger.NewNoopLogger(),
			TaskQueue:   &queueView{sharedQueue: queue, pull: true},
			Downloaders: downloaders,
		})
		require.NoError(t, err)

		pipeline := &collectPipeline{}
		app.WithPipelines(pipeline)
		spider := &laneItemSpider{itemSpider: itemSpider{testSpider: testSpider{ICoreSpider: app, url: srv.URL}, seed: seed}}
		app.RegisterSpider(spider)
		return app, pipeline, spider
	}

	// the seeder has no slow downloader, so it leaves those requests to the other
	slow := &slowDownloader{release: make(chan struct{})}
	close(slow.release)
	seeder, seeded, seederSpider := newApp(true, nil)
	other, rendered, _ := newApp(false, map[string]http.RoundTripper{"slow": slow})

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	go seeder.Start(ctx)
	require.Eventually(t, func() bool {
		seeded.mu.Lock()
		defer seeded.mu.Unlock()
		n, _ := queue.Pending(ctx)
		return len(seeded.items) == 2 && n == 2
	}, 5*time.Second, 10*time.Millisecond)
	go other.Start(ctx)

	seederErr := make(chan error, 1)
	go func() { seederErr <- seeder.Wait(true) }()
	require.NoError(t, other.Wait(true))
	require.NoError(t, <-seederErr)

	assert.Zero(t, seederSpider.errors.Load(), "a process doesn't pull requests of a downloader it doesn't have")
	require.Len(t, rendered.items, 2)
	for _, item := range rendered.items {
		assert.Equal(t, "slow", item.Name)
	}
}

// slowDownloader holds its requests until release is closed, two at a time
type slowDownloader struct {
	release chan struct{}
}

func (d *slowDownloader) MaxConcurrency() int { return 2 }

func (d *slowDownloader) RoundTrip(req *http.Request) (*http.Response, error) {
	select {
	case <-d.release:
	case <-req.Context().Done():
		return nil, req.Context().Err()
	}
	return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("slow")), Request: req}, nil
}

// laneSpider schedules slow requests first, more than the shared workers, then plain ones
type laneSpider struct {
	testSpider
	slow  *slowDownloader
	plain atomic.Int32
}

func (s *laneSpider) Open(ctx context.Context) {
	for range 4 {
		s.Parse(s.Request(ctx).Url(s.url).Downloader("slow"), s.parse)
	}
	for range 4 {
		s.Parse(s.Request(ctx).Url(s.url), s.parsePlain)
	}
}

func (s *laneSpider) parsePlain(ctx context.Context, resp core.IResponseReader) {
	if s.plain.Add(1) == 4 {
		close(s.slow.release)
	}
	s.parse(ctx, resp)
}

func TestAppLanes(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "rick")
	}))
	t.Cleanup(srv.Close)

	slow := &slowDownloader{release: make(chan struct{})}
	app, err := New[*testutils.DummyRecord](&Config{
		Logger:      logger.NewNoopLogger(),
		Downloaders: map[string]http.RoundTripper{"slow": slow},
		Autoscaler:  &worker.AutoscalerConfig{MinWorkers: 2, MaxWorkers: 2},
	})
	require.NoError(t, err)

	pipeline := &collectPipeline{}
	app.WithPipelines(pipeline)
	app.RegisterSpider(&laneSpider{testSpider: testSpider{ICoreSpider: app, url: srv.URL}, slow: slow})

	hub := ts.NewTelemetryHub(nil)
	app.WithTelemetry(hub, nil)

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	go app.Start(ctx)
	require.NoError(t, app.Wait(true))
	require.NoError(t, ctx.Err(), "plain requests must not wait behind slow ones")
	assert.Len(t, pipeline.items, 8)
	assert.Equal(t, worker.LaneSnapshot{Workers: 2}, hub.Snapshot().Components["Lane/slow"])
}

// dupeSpider schedules one page five times
type dupeSpider struct {
	testSpider
	errors atomic.Int32
}

func (s *dupeSpider) Open(ctx context.Context) {
	for range 5 {
		s.Parse(s.Request(ctx).Url(s.url), s.parse)
	}
}

func (s *dupeSpider) Error(ctx context.Context, err error) { s.errors.Add(1) }

func TestAppDupeStore(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		fmt.Fprint(w, "rick")
	}))
	t.Cleanup(srv.Close)

	app, err := New[*testutils.DummyRecord](&Config{
		Logger:    logger.NewNoopLogger(),
		DupeStore: engine.NewDupeStore(0),
	})
	require.NoError(t, err)

	pipeline := &collectPipeline{}
	app.WithPipelines(pipeline)

	var mu sync.Mutex
	var dropped []error
	app.OnRequestDropped(func(_ context.Context, _ *core.Request, err error) {
		mu.Lock()
		defer mu.Unlock()
		dropped = append(dropped, err)
	})

	spider := &dupeSpider{testSpider: testSpider{ICoreSpider: app, url: srv.URL}}
	app.RegisterSpider(spider)

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	go app.Start(ctx)
	require.NoError(t, app.Wait(true))
	require.NoError(t, ctx.Err(), "duplicates must not keep the engine busy")

	assert.Equal(t, int32(1), hits.Load())
	assert.Len(t, pipeline.items, 1)
	assert.Equal(t, []error{engine.ErrDuplicateRequest, engine.ErrDuplicateRequest, engine.ErrDuplicateRequest, engine.ErrDuplicateRequest}, dropped)
	assert.Zero(t, spider.errors.Load(), "a duplicate isn't an error")
}

func TestAppWaitCancel(t *testing.T) {
	pipeline := &collectPipeline{done: make(chan struct{})}
	app := newTestApp(t, pipeline)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	go app.Start(ctx)
	go func() {
		<-pipeline.done
		cancel()
	}()
	require.NoError(t, app.Wait())

	require.Len(t, pipeline.items, 1)
	assert.Equal(t, "rick", pipeline.items[0].Name)
}

func TestAppWaitStartError(t *testing.T) {
	errOpen := errors.New("open failed")
	app := newTestApp(t, &collectPipeline{openErr: errOpen})

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	go app.Start(ctx)
	require.ErrorIs(t, app.Wait(), errOpen)
	require.NoError(t, ctx.Err(), "Wait() should return once the engine stops")
}

func TestAppDownloader(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, r.Header.Get("X-Downloader"))
	}))
	t.Cleanup(srv.Close)

	stealth := middlewaremanager.MiddlewareFunc(func(req *http.Request) (*http.Response, error) {
		req = req.Clone(req.Context())
		req.Header.Set("X-Downloader", "stealth")
		return http.DefaultTransport.RoundTrip(req)
	})

	app, err := New[*testutils.DummyRecord](&Config{
		Logger:      logger.NewNoopLogger(),
		Downloaders: map[string]http.RoundTripper{"stealth": stealth},
	})
	require.NoError(t, err)

	var wrapped atomic.Bool
	app.WithMiddlewares(func(next http.RoundTripper) http.RoundTripper {
		return middlewaremanager.MiddlewareFunc(func(req *http.Request) (*http.Response, error) {
			wrapped.Store(true)
			return next.RoundTrip(req)
		})
	})

	pipeline := &collectPipeline{}
	app.WithPipelines(pipeline)
	app.RegisterSpider(&testSpider{ICoreSpider: app, url: srv.URL, downloader: "stealth"})

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	go app.Start(ctx)
	require.NoError(t, app.Wait(true))

	require.Len(t, pipeline.items, 1)
	assert.Equal(t, "stealth", pipeline.items[0].Name)
	assert.True(t, wrapped.Load(), "middlewares wrap named downloaders")
}

func TestNewDownloaderEnvError(t *testing.T) {
	t.Setenv("DOWNLOADER_STEALTH", "nope://")
	_, err := New[*testutils.DummyRecord](&Config{Logger: logger.NewNoopLogger()})
	assert.ErrorContains(t, err, "DOWNLOADER_STEALTH")
}

// statsDownloader reports stats and records its close
type statsDownloader struct {
	http.RoundTripper
	closed atomic.Bool
}

func (d *statsDownloader) Name() string                   { return "TestDownloader" }
func (d *statsDownloader) Snapshot() ts.ComponentSnapshot { return "ok" }

func (d *statsDownloader) Close() error {
	d.closed.Store(true)
	return nil
}

func TestAppDownloaderLifecycle(t *testing.T) {
	d := &statsDownloader{RoundTripper: http.DefaultTransport}
	downloader.Register("test-app-lifecycle", func(*url.URL) (http.RoundTripper, error) { return d, nil })
	t.Setenv("DOWNLOADER_STEALTH", "test-app-lifecycle://")

	app := newTestApp(t, &collectPipeline{})
	hub := ts.NewTelemetryHub(nil)
	app.WithTelemetry(hub, nil)

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	go app.Start(ctx)
	require.NoError(t, app.Wait(true))

	assert.Equal(t, "ok", hub.Snapshot().Components["TestDownloader"])
	assert.True(t, d.closed.Load(), "closed once the engine stops")
}

// closeRecorder records its close
type closeRecorder struct {
	http.RoundTripper
	name   string
	closed *[]string
}

func (c *closeRecorder) Close() error {
	*c.closed = append(*c.closed, c.name)
	return nil
}

func TestAppMiddlewareLifecycle(t *testing.T) {
	var closed []string

	downloader.Register("test-app-middleware", func(*url.URL) (http.RoundTripper, error) {
		return &closeRecorder{
			RoundTripper: http.DefaultTransport,
			name:         "downloader",
			closed:       &closed,
		}, nil
	})
	t.Setenv("DOWNLOADER_STEALTH", "test-app-middleware://")

	app := newTestApp(t, &collectPipeline{})
	app.WithMiddlewares(func(next http.RoundTripper) http.RoundTripper {
		return &closeRecorder{
			RoundTripper: next,
			name:         "middleware",
			closed:       &closed,
		}
	})

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	go app.Start(ctx)
	require.NoError(t, app.Wait(true))

	assert.Equal(t, []string{"middleware", "downloader"}, closed, "middlewares close before the downloaders")
}
