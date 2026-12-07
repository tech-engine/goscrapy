package browser

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tech-engine/goscrapy/pkg/core"
	"github.com/tech-engine/goscrapy/pkg/downloader"
	"github.com/tech-engine/goscrapy/pkg/executor"
	httpnative "github.com/tech-engine/goscrapy/pkg/executor_adapters/http_native"
	"github.com/tech-engine/goscrapy/pkg/worker"
)

// the DSN the fake driver got last
var fakeDSN atomic.Pointer[url.URL]

func init() {
	Register("fake", func(dsn *url.URL) (Driver, error) {
		fakeDSN.Store(dsn)
		return &fakeDriver{}, nil
	})

	downloader.Register("plain", func(*url.URL) (http.RoundTripper, error) {
		return http.DefaultTransport, nil
	})
}

// fakeDriver records the calls the pool makes
type fakeDriver struct {
	mu        sync.Mutex
	openErr   error
	backends  []*fakeBackend
	pages     []*fakePage
	active    int
	maxActive int
	// runs on every page call, to block or fail it
	hook func(ctx context.Context, call string) error
}

func (d *fakeDriver) Open(ctx context.Context) (Backend, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	if err := d.openErr; err != nil {
		d.openErr = nil
		return nil, err
	}

	b := &fakeBackend{d: d}
	d.backends = append(d.backends, b)
	return b, nil
}

type fakeBackend struct {
	d      *fakeDriver
	closed atomic.Bool
}

func (b *fakeBackend) NewPage(ctx context.Context, opts PageOptions) (PageDriver, error) {
	p := &fakePage{d: b.d, opts: opts}

	b.d.mu.Lock()
	b.d.pages = append(b.d.pages, p)
	b.d.active++
	b.d.maxActive = max(b.d.maxActive, b.d.active)
	b.d.mu.Unlock()
	return p, nil
}

func (b *fakeBackend) Close() error {
	b.closed.Store(true)
	return nil
}

var fakeResponses = []Captured{
	{URL: "http://example.com/api/items", Status: http.StatusOK},
	{URL: "http://example.com/app.js", Status: http.StatusOK},
}

type fakePage struct {
	d      *fakeDriver
	opts   PageOptions
	url    string
	calls  []string
	shots  int
	closed bool
}

func (p *fakePage) call(ctx context.Context, call string) error {
	p.calls = append(p.calls, call)
	if p.d.hook != nil {
		return p.d.hook(ctx, call)
	}
	return nil
}

func (p *fakePage) Navigate(ctx context.Context, u string, header http.Header) (*Document, error) {
	// a redirect
	p.url = strings.Replace(u, "/start", "/final", 1)
	if err := p.call(ctx, "navigate "+u+" "+header.Get("User-Agent")); err != nil {
		return nil, err
	}

	return &Document{
		Status: http.StatusOK,
		Header: http.Header{
			"Content-Encoding": {"gzip"},
			"Content-Length":   {"42"},
			"Content-Type":     {"text/html"},
			"X-Server":         {"fake"},
		},
	}, nil
}

func (p *fakePage) WaitVisible(ctx context.Context, sel string) error {
	return p.call(ctx, "wait_visible "+sel)
}

func (p *fakePage) WaitReady(ctx context.Context, sel string) error {
	return p.call(ctx, "wait_ready "+sel)
}

func (p *fakePage) WaitIdle(ctx context.Context, d time.Duration) error {
	return p.call(ctx, "wait_idle "+d.String())
}

func (p *fakePage) Visible(ctx context.Context, sel string) (bool, error) {
	return sel == "#shown", p.call(ctx, "visible "+sel)
}

func (p *fakePage) Click(ctx context.Context, sel string) error {
	return p.call(ctx, "click "+sel)
}

func (p *fakePage) Type(ctx context.Context, sel, text string) error {
	return p.call(ctx, "type "+sel+" "+text)
}

func (p *fakePage) Press(ctx context.Context, key string) error {
	return p.call(ctx, "press "+key)
}

func (p *fakePage) Eval(ctx context.Context, js string) error {
	return p.call(ctx, "eval "+js)
}

func (p *fakePage) HTML(ctx context.Context) ([]byte, error) {
	return []byte(`<html><body><p class="x">rendered</p></body></html>`), p.call(ctx, "html")
}

func (p *fakePage) Screenshot(ctx context.Context) ([]byte, error) {
	p.shots++
	return fmt.Appendf(nil, "png%d", p.shots), p.call(ctx, "screenshot")
}

func (p *fakePage) URL(ctx context.Context) (string, error) {
	return p.url, nil
}

func (p *fakePage) Captured(ctx context.Context) ([]Captured, error) {
	var kept []Captured
	for _, c := range fakeResponses {
		if p.opts.Capture != nil && p.opts.Capture(c.URL) {
			kept = append(kept, c)
		}
	}
	return kept, nil
}

func (p *fakePage) Close() error {
	p.closed = true
	p.d.mu.Lock()
	p.d.active--
	p.d.mu.Unlock()
	return nil
}

func newRequest() *core.Request {
	return (&core.Request{}).Url("http://example.com/start").SetHeader("User-Agent", "goscrapy")
}

// send passes the request like the executor does
func send(ctx context.Context, p *Pool, req *core.Request) (*http.Response, error) {
	if req.Hints_ != nil {
		ctx = core.InjectCtxValue(ctx, "GOSHints", req.Hints_)
	}

	if req.Proxy_ != "" {
		ctx = core.InjectCtxValue(ctx, "GOSProxy", req.Proxy_)
	}

	r, err := http.NewRequestWithContext(ctx, cmp.Or(req.Method_, http.MethodGet), req.URL.String(), nil)
	if err != nil {
		return nil, err
	}
	r.Header = req.Header_
	return p.RoundTrip(r)
}

func TestRender(t *testing.T) {
	d := &fakeDriver{}
	p := New(d, &Options{Block: []string{"image"}})
	defer p.Close()

	adapter, err := httpnative.NewAdapter(&httpnative.Config{Client: &http.Client{Transport: p}})
	require.NoError(t, err)
	exec, err := executor.New(&executor.Config{Adapter: adapter})
	require.NoError(t, err)

	req := Steps().
		WaitFor(".quote").
		ClickIfVisible("#hidden").
		ClickIfVisible("#shown").
		Type("#q", "go").
		Press("Enter").
		ScrollDown(2).
		Screenshot().
		Eval("1").
		Screenshot().
		Block("font").
		Capture("*/api/*").
		Render(newRequest().Context(t.Context()).Proxy("http://user:pass@127.0.0.1:8080"))

	resp := worker.NewResponse()
	require.NoError(t, exec.Execute(req, resp))

	require.Len(t, d.pages, 1)
	page := d.pages[0]
	assert.Equal(t, []string{
		"navigate http://example.com/start goscrapy",
		"wait_visible .quote",
		"visible #hidden",
		"visible #shown",
		"click #shown",
		"type #q go",
		"press Enter",
		"eval " + scrollJS,
		"wait_idle 500ms",
		"eval " + scrollJS,
		"wait_idle 500ms",
		"screenshot",
		"eval 1",
		"screenshot",
		"html",
	}, page.calls)
	assert.Equal(t, "http://user:pass@127.0.0.1:8080", page.opts.Proxy)
	assert.Equal(t, []string{"image", "font"}, page.opts.Block)
	assert.Contains(t, page.opts.Hints, specHint)
	assert.True(t, page.closed)

	assert.Equal(t, http.StatusOK, resp.StatusCode())
	assert.Equal(t, "text/html; charset=utf-8", resp.Header().Get("Content-Type"))
	assert.Equal(t, "fake", resp.Header().Get("X-Server"))
	assert.Empty(t, resp.Header().Get("Content-Encoding"))
	assert.Empty(t, resp.Header().Get("Content-Length"))
	assert.Equal(t, []string{"rendered"}, resp.Css("p.x").Text())
	assert.Equal(t, "http://example.com/final", resp.Request().URL.String())

	res, ok := ResultFrom(resp)
	require.True(t, ok)
	assert.Equal(t, [][]byte{[]byte("png1"), []byte("png2")}, res.Screenshots)
	assert.Equal(t, fakeResponses[:1], res.Captured)

	_, ok = ResultFrom(resp.Detach())
	assert.True(t, ok)

	_, ok = ResultFrom(worker.NewResponse())
	assert.False(t, ok)
}

func TestRenderNoSpec(t *testing.T) {
	d := &fakeDriver{}
	p := New(d, nil)
	defer p.Close()

	resp, err := send(t.Context(), p, newRequest())
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, resp.StatusCode)

	require.Len(t, d.pages, 1)
	assert.Equal(t, []string{"navigate http://example.com/start goscrapy", "html"}, d.pages[0].calls)
	assert.Nil(t, d.pages[0].opts.Capture)
}

func TestUnsupported(t *testing.T) {
	d := &fakeDriver{}
	p := New(d, nil)
	defer p.Close()

	for name, req := range map[string]*core.Request{
		"method": Render(newRequest().Method("POST")),
		"step":   newRequest().Hint(specHint, `{"v":1,"steps":[{"do":"hover","sel":"a"}]}`),
		"block":  Steps().Block("script").Render(newRequest()),
	} {
		_, err := send(t.Context(), p, req)
		assert.ErrorIs(t, err, ErrUnsupported, name)
		assert.True(t, core.IsPermanent(err), name)
	}
	assert.Empty(t, d.backends)
}

func TestOpenNotKept(t *testing.T) {
	d := &fakeDriver{openErr: errors.New("no browser found")}
	p := New(d, nil)
	defer p.Close()

	_, err := send(t.Context(), p, Render(newRequest()))
	assert.ErrorContains(t, err, "browser: failed to open: no browser found")
	assert.False(t, core.IsPermanent(err))

	_, err = send(t.Context(), p, Render(newRequest()))
	require.NoError(t, err)
	assert.Len(t, d.backends, 1)
	assert.Equal(t, Stats{Rendered: 1, Failed: 1}, p.Snapshot())
}

func TestTimeout(t *testing.T) {
	d := &fakeDriver{hook: func(ctx context.Context, call string) error {
		if strings.HasPrefix(call, "wait_visible") {
			<-ctx.Done()
			return ctx.Err()
		}
		return nil
	}}
	p := New(d, nil)
	defer p.Close()

	_, err := send(t.Context(), p, Steps().WaitFor(".never").Timeout(50*time.Millisecond).Render(newRequest()))
	assert.ErrorIs(t, err, context.DeadlineExceeded)
	assert.ErrorContains(t, err, "browser: step 1 wait_for")
	assert.False(t, core.IsPermanent(err))
	assert.True(t, d.pages[0].closed)
}

func TestMaxPages(t *testing.T) {
	d := &fakeDriver{hook: func(ctx context.Context, call string) error {
		if call == "html" {
			time.Sleep(10 * time.Millisecond)
		}
		return nil
	}}
	p := New(d, &Options{MaxPages: 2})
	defer p.Close()

	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			_, err := send(t.Context(), p, Render(newRequest()))
			assert.NoError(t, err)
		})
	}
	wg.Wait()

	assert.LessOrEqual(t, d.maxActive, 2)
	assert.Len(t, d.backends, 1)
	assert.Equal(t, Stats{Rendered: 8}, p.Snapshot())
}

func TestRetireAfter(t *testing.T) {
	d := &fakeDriver{}
	p := New(d, &Options{RetireAfter: 2})

	for range 3 {
		_, err := send(t.Context(), p, Render(newRequest()))
		require.NoError(t, err)
	}

	require.Len(t, d.backends, 2)
	assert.True(t, d.backends[0].closed.Load())
	assert.False(t, d.backends[1].closed.Load())

	require.NoError(t, p.Close())
	assert.True(t, d.backends[1].closed.Load())

	_, err := send(t.Context(), p, Render(newRequest()))
	assert.ErrorIs(t, err, errClosed)
	assert.True(t, core.IsPermanent(err))
}

func TestCloseWhileRendering(t *testing.T) {
	started, unblock := make(chan struct{}), make(chan struct{})
	d := &fakeDriver{hook: func(ctx context.Context, call string) error {
		if call == "html" {
			close(started)
			<-unblock
		}
		return nil
	}}
	p := New(d, nil)

	done := make(chan error)
	go func() {
		_, err := send(t.Context(), p, Render(newRequest()))
		done <- err
	}()

	<-started
	require.NoError(t, p.Close())
	assert.False(t, d.backends[0].closed.Load())

	close(unblock)
	require.NoError(t, <-done)
	assert.True(t, d.backends[0].closed.Load())
}

func TestDSN(t *testing.T) {
	p, err := Open("fake://local?max_pages=2&page_timeout=10s&retire_after=50&block=image,font&token=abc")
	require.NoError(t, err)
	assert.Equal(t, Options{MaxPages: 2, PageTimeout: 10 * time.Second, RetireAfter: 50, Block: []string{"image", "font"}}, p.opts)
	assert.Equal(t, "fake://local?token=abc", fakeDSN.Load().String())

	p, err = Open("fake://local")
	require.NoError(t, err)
	assert.Equal(t, Options{MaxPages: 4, PageTimeout: 45 * time.Second}, p.opts)

	for dsn, msg := range map[string]string{
		"fake://local?max_pages=0":     "browser: invalid max_pages: must be at least 1",
		"fake://local?max_pages=x":     `browser: invalid max_pages: strconv.Atoi: parsing "x"`,
		"fake://local?page_timeout=10": "browser: invalid page_timeout: time: missing unit",
		"fake://local?retire_after=-1": "browser: invalid retire_after: can't be negative",
		"fake://local?block=script":    `browser: unsupported block type "script"`,
		"fake://local?token=a%zz":      "invalid URL escape",
		"plain://":                     `browser: "plain" isn't a browser driver`,
	} {
		_, err := Open(dsn)
		assert.ErrorContains(t, err, msg, dsn)
	}
}
