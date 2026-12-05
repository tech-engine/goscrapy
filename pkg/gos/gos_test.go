package gos

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tech-engine/goscrapy/pkg/builtin/pipelines/testutils"
	"github.com/tech-engine/goscrapy/pkg/core"
	"github.com/tech-engine/goscrapy/pkg/engine"
	"github.com/tech-engine/goscrapy/pkg/logger"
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
	url string
}

func (s *testSpider) Open(ctx context.Context) {
	s.Parse(s.Request(ctx).Url(s.url), s.parse)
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
