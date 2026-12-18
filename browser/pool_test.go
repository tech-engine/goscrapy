package browser

import (
	"cmp"
	"context"
	"errors"
	"fmt"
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
	"github.com/tech-engine/goscrapy/pkg/builtin/middlewares"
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
	ended     []string
	active    int
	maxActive int
	// runs on every page call, to block or fail it
	hook func(ctx context.Context, call string) error
	// pages with only the PageDriver methods, like a driver older than InitScripter and URLBlocker
	basic bool
	// what Document fails with
	docErr error
	// what Cookies returns, the default ones when nil
	cookies []*http.Cookie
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

	if b.d.basic {
		return struct{ PageDriver }{p}, nil
	}
	return p, nil
}

func (b *fakeBackend) EndSession(ctx context.Context, session string) error {
	b.d.mu.Lock()
	b.d.ended = append(b.d.ended, session)
	b.d.mu.Unlock()
	return nil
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
	// the Cookie header, method and body of the last navigation
	cookie string
	method string
	body   []byte
	// the main document, clicking #pass navigates to another and #blank to one without a response
	doc *Document
}

func (p *fakePage) call(ctx context.Context, call string) error {
	p.calls = append(p.calls, call)
	if p.d.hook != nil {
		return p.d.hook(ctx, call)
	}
	return nil
}

func (p *fakePage) Navigate(ctx context.Context, method, u string, header http.Header, body []byte) (*Document, error) {
	// a redirect
	p.url = strings.Replace(u, "/start", "/final", 1)
	p.cookie = header.Get("Cookie")
	p.method = method
	p.body = body
	if err := p.call(ctx, "navigate "+u+" "+header.Get("User-Agent")); err != nil {
		return nil, err
	}

	status := http.StatusOK
	switch {
	case strings.HasSuffix(u, "/created"):
		status = http.StatusCreated
	case strings.HasSuffix(u, "/challenge"):
		status = http.StatusForbidden
	}

	p.doc = &Document{
		Status: status,
		Header: http.Header{
			"Content-Encoding": {"gzip"},
			"Content-Length":   {"42"},
			"Content-Type":     {"text/html"},
			"X-Server":         {"fake"},
		},
	}

	return p.doc, nil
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
	switch sel {
	case "#pass":
		p.doc = &Document{
			Status: http.StatusOK,
			Header: http.Header{
				"X-Server": {"passed"},
			},
		}
	case "#blank":
		p.doc = nil
	}

	return p.call(ctx, "click "+sel)
}

func (p *fakePage) Type(ctx context.Context, sel, text string) error {
	return p.call(ctx, "type "+sel+" "+text)
}

func (p *fakePage) Press(ctx context.Context, key string) error {
	return p.call(ctx, "press "+key)
}

// Eval returns the script as a JSON string
func (p *fakePage) Eval(ctx context.Context, js string) ([]byte, error) {
	return fmt.Appendf(nil, "%q", js), p.call(ctx, "eval "+js)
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

func (p *fakePage) Cookies(ctx context.Context) ([]*http.Cookie, error) {
	if p.d.cookies != nil {
		var cookies []*http.Cookie
		for _, c := range p.d.cookies {
			cc := *c
			cookies = append(cookies, &cc)
		}
		return cookies, nil
	}

	return []*http.Cookie{
		{Name: "token", Value: "x", Domain: "example.com", Path: "/"},
		{Name: "ad", Value: "1", Domain: "ads.example.net", Path: "/"},
	}, nil
}

func (p *fakePage) AddInitScript(ctx context.Context, js string) error {
	return p.call(ctx, "init "+js)
}

func (p *fakePage) BlockURLs(ctx context.Context, globs []string) error {
	return p.call(ctx, "block_url "+strings.Join(globs, " "))
}

func (p *fakePage) Document(ctx context.Context) (*Document, error) {
	if p.d.docErr != nil {
		return nil, p.d.docErr
	}

	return p.doc, nil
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
func send(ctx context.Context, rt http.RoundTripper, req *core.Request) (*http.Response, error) {
	if req.Hints_ != nil {
		ctx = core.InjectCtxValue(ctx, "GOSHints", req.Hints_)
	}

	if req.Proxy_ != "" {
		ctx = core.InjectCtxValue(ctx, "GOSProxy", req.Proxy_)
	}

	if req.CookieJarKey != "" {
		ctx = core.InjectCtxValue(ctx, "GOSCookieJarKey", req.CookieJarKey)
	}

	r, err := http.NewRequestWithContext(ctx, cmp.Or(req.Method_, http.MethodGet), req.URL.String(), nil)
	if err != nil {
		return nil, err
	}
	r.Header = req.Header_
	return rt.RoundTrip(r)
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
	assert.Equal(t, []string{"token=x; Path=/", "ad=1; Path=/; Domain=ads.example.net"}, resp.Header().Values("Set-Cookie"))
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

func TestRendered(t *testing.T) {
	p := New(&fakeDriver{}, nil)
	defer p.Close()

	// what a middleware gets from the downloader
	resp, err := send(t.Context(), p, Render(newRequest()))
	require.NoError(t, err)
	assert.True(t, Rendered(resp))

	plain := &http.Response{
		Request: httptest.NewRequest(http.MethodGet, "http://example.com", nil),
	}
	assert.False(t, Rendered(plain))
	assert.False(t, Rendered(&http.Response{}))
}

func TestUnsupported(t *testing.T) {
	d := &fakeDriver{}
	p := New(d, nil)
	defer p.Close()

	for name, req := range map[string]*core.Request{
		"step":  newRequest().Hint(specHint, `{"v":1,"steps":[{"do":"hover","sel":"a"}]}`),
		"block": Steps().Block("script").Render(newRequest()),
	} {
		_, err := send(t.Context(), p, req)
		assert.ErrorIs(t, err, ErrUnsupported, name)
		assert.True(t, core.IsPermanent(err), name)
	}
	assert.Empty(t, d.backends)
}

var (
	initA = NewInitScript("test.a", "window.a = 1")
	initB = NewInitScript("test.b", "window.b = 1")
)

func TestPrepare(t *testing.T) {
	d := &fakeDriver{}
	p := New(d, nil)
	defer p.Close()

	req := Steps().InitScript(initA).WaitFor(".x").InitScript(initB).BlockURL("*/ads/*", "*.js?v=*").Render(newRequest())
	_, err := send(t.Context(), p, req)
	require.NoError(t, err)

	require.Len(t, d.pages, 1)
	assert.Equal(t, []string{
		"init window.a = 1",
		"init window.b = 1",
		"block_url */ads/* *.js?v=*",
		"navigate http://example.com/start goscrapy",
		"wait_visible .x",
		"html",
	}, d.pages[0].calls)

	// a driver without them fails before it navigates
	d = &fakeDriver{basic: true}
	p = New(d, nil)
	defer p.Close()

	for name, req := range map[string]*core.Request{
		"init":      Steps().InitScript(initA).Render(newRequest()),
		"block_url": Steps().BlockURL("*/ads/*").Render(newRequest()),
	} {
		_, err := send(t.Context(), p, req)
		assert.ErrorIs(t, err, ErrUnsupported, name)
		assert.True(t, core.IsPermanent(err), name)
	}

	require.Len(t, d.pages, 2)
	for _, page := range d.pages {
		assert.Empty(t, page.calls)
		assert.True(t, page.closed)
	}
}

func TestMethods(t *testing.T) {
	// the first navigation fails, so the retry has to send the body again
	var failed atomic.Bool
	d := &fakeDriver{hook: func(ctx context.Context, call string) error {
		if strings.HasPrefix(call, "navigate") && !failed.Swap(true) {
			return errors.New("connection reset")
		}
		return nil
	}}
	p := New(d, nil)
	defer p.Close()

	rt := middlewares.Retry(middlewares.RetryOpts{MaxRetries: 1, BaseDelay: time.Millisecond})(p)
	adapter, err := httpnative.NewAdapter(&httpnative.Config{Client: &http.Client{Transport: rt}})
	require.NoError(t, err)
	exec, err := executor.New(&executor.Config{Adapter: adapter})
	require.NoError(t, err)

	req := Render(newRequest().Context(t.Context()).Method("POST").Body("q=go"))
	require.NoError(t, exec.Execute(req, worker.NewResponse()))

	require.Len(t, d.pages, 2)
	for _, page := range d.pages {
		assert.Equal(t, http.MethodPost, page.method)
		assert.Equal(t, "q=go", string(page.body))
	}
	assert.Equal(t, Stats{Rendered: 1, Failed: 1}, p.Snapshot())

	// a GET has no body
	_, err = send(t.Context(), p, Render(newRequest()))
	require.NoError(t, err)
	assert.Equal(t, http.MethodGet, d.pages[2].method)
	assert.Nil(t, d.pages[2].body)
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
	p, err := Open("fake://local?max_pages=2&page_timeout=10s&retire_after=50&block=image,font&max_sessions=3&session_idle=1m&token=abc")
	require.NoError(t, err)
	assert.Equal(t, Options{
		MaxPages:    2,
		PageTimeout: 10 * time.Second,
		RetireAfter: 50,
		Block:       []string{"image", "font"},
		MaxSessions: 3,
		SessionIdle: time.Minute,
	}, p.opts)
	assert.Equal(t, "fake://local?token=abc", fakeDSN.Load().String())
	assert.Equal(t, 2, p.MaxConcurrency())

	p, err = Open("fake://local")
	require.NoError(t, err)
	assert.Equal(t, Options{MaxPages: 4, PageTimeout: 45 * time.Second, MaxSessions: 16, SessionIdle: 5 * time.Minute}, p.opts)
	assert.Equal(t, 4, p.MaxConcurrency())

	for dsn, msg := range map[string]string{
		"fake://local?max_pages=0":     "browser: invalid max_pages: must be at least 1",
		"fake://local?max_pages=x":     `browser: invalid max_pages: strconv.Atoi: parsing "x"`,
		"fake://local?page_timeout=10": "browser: invalid page_timeout: time: missing unit",
		"fake://local?retire_after=-1": "browser: invalid retire_after: can't be negative",
		"fake://local?max_sessions=0":  "browser: invalid max_sessions: must be at least 1",
		"fake://local?session_idle=0s": "browser: invalid session_idle: must be positive",
		"fake://local?block=script":    `browser: unsupported block type "script"`,
		"fake://local?token=a%zz":      "invalid URL escape",
		"plain://":                     `browser: "plain" isn't a browser driver`,
	} {
		_, err := Open(dsn)
		assert.ErrorContains(t, err, msg, dsn)
	}
}

// named, so Run takes it
func fakeScript(ctx context.Context, p *Page) error {
	var title string
	if err := p.Eval("document.title", &title); err != nil {
		return err
	}
	p.Set("title", title)

	if ok, err := p.Visible("#shown"); err != nil || !ok {
		return core.Permanent(errors.New("not shown"))
	}
	return p.Navigate("http://example.com/created")
}

func failingScript(ctx context.Context, p *Page) error {
	return errors.New("not yet")
}

func TestRunScript(t *testing.T) {
	d := &fakeDriver{}
	p := New(d, nil)
	defer p.Close()

	resp, err := send(t.Context(), p, Steps().WaitFor(".a").Run(fakeScript).Screenshot().Render(newRequest()))
	require.NoError(t, err)
	assert.Equal(t, []string{
		"navigate http://example.com/start goscrapy",
		"wait_visible .a",
		"eval document.title",
		"visible #shown",
		"navigate http://example.com/created ",
		"screenshot",
		"html",
	}, d.pages[0].calls)

	// the status of the page the script went to
	assert.Equal(t, http.StatusCreated, resp.StatusCode)
	assert.Equal(t, "http://example.com/created", resp.Request.URL.String())

	res := resp.Request.Context().Value(resultKey{}).(*Result)
	assert.Equal(t, map[string]any{"title": "document.title"}, res.Values)
	assert.Len(t, res.Screenshots, 1)

	// retried unless the script says otherwise
	_, err = send(t.Context(), p, Steps().Run(failingScript).Render(newRequest()))
	assert.ErrorContains(t, err, "browser: step 1 run: not yet")
	assert.False(t, core.IsPermanent(err))
}

func TestDocument(t *testing.T) {
	d := &fakeDriver{}
	p := New(d, nil)
	defer p.Close()

	challenge := func(spec Spec) *core.Request {
		return spec.Render(newRequest().Url("http://example.com/challenge"))
	}

	// the challenge passed and the page went on by itself
	resp, err := send(t.Context(), p, challenge(Steps().Click("#pass")))
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, "passed", resp.Header.Get("X-Server"))

	// a document without a response has the last Navigate's
	resp, err = send(t.Context(), p, challenge(Steps().Click("#pass").Click("#blank")))
	require.NoError(t, err)
	assert.Equal(t, http.StatusForbidden, resp.StatusCode)

	d.docErr = errors.New("page closed")
	_, err = send(t.Context(), p, challenge(Steps()))
	assert.ErrorContains(t, err, "browser: document: page closed")

	// a driver that doesn't follow it has the last Navigate's
	d = &fakeDriver{basic: true}
	p = New(d, nil)
	defer p.Close()

	resp, err = send(t.Context(), p, challenge(Steps().Click("#pass")))
	require.NoError(t, err)
	assert.Equal(t, http.StatusForbidden, resp.StatusCode)
	assert.Equal(t, "fake", resp.Header.Get("X-Server"))
}

func snapshotScript(ctx context.Context, p *Page) error {
	snap, err := p.Snapshot()
	if err != nil {
		return err
	}
	p.Set("snap", snap)
	return nil
}

func TestSnapshot(t *testing.T) {
	d := &fakeDriver{}
	p := New(d, nil)
	defer p.Close()

	resp, err := send(t.Context(), p, Steps().Run(snapshotScript).Render(newRequest()))
	require.NoError(t, err)
	assert.Equal(t, []string{"navigate http://example.com/start goscrapy", "html", "html"}, d.pages[0].calls)

	res := resp.Request.Context().Value(resultKey{}).(*Result)
	snap, ok := res.Values["snap"].(core.IResponseReader)
	require.True(t, ok)

	// the same as the response the render returns
	assert.Equal(t, resp.StatusCode, snap.StatusCode())
	assert.Equal(t, resp.Header, snap.Header())
	assert.Len(t, snap.Cookies(), 2)
	assert.Equal(t, "http://example.com/final", snap.Request().URL.String())
	assert.Equal(t, []string{"rendered"}, snap.Css("p.x").Text())
}

func TestSessions(t *testing.T) {
	d := &fakeDriver{}
	p := New(d, &Options{MaxSessions: 2})
	defer p.Close()

	render := func(jar, proxy string) string {
		t.Helper()
		req := Render(newRequest()).CookieJar(jar).Proxy(proxy)
		_, err := send(t.Context(), p, req)
		require.NoError(t, err)
		return d.pages[len(d.pages)-1].opts.Session
	}

	a := render("a", "")
	assert.NotEmpty(t, a)
	assert.Equal(t, a, render("a", ""))

	// no jar, a context of its own
	assert.Empty(t, render("", ""))

	// a session keeps the proxy it was opened with
	b := render("a", "http://127.0.0.1:8080")
	assert.NotEqual(t, a, b)
	assert.Empty(t, d.ended)

	// a third one ends the least recently used
	c := render("c", "")
	assert.Equal(t, []string{a}, d.ended)

	// a jar that comes back gets a new session, not the one being ended
	assert.NotContains(t, []string{a, b, c}, render("a", ""))
	assert.Equal(t, []string{a, b}, d.ended)
}

func TestSessionIdle(t *testing.T) {
	d := &fakeDriver{}
	p := New(d, &Options{SessionIdle: time.Millisecond})
	defer p.Close()

	_, err := send(t.Context(), p, Render(newRequest()).CookieJar("a"))
	require.NoError(t, err)
	time.Sleep(10 * time.Millisecond)

	_, err = send(t.Context(), p, Render(newRequest()).CookieJar("b"))
	require.NoError(t, err)
	assert.Equal(t, []string{d.pages[0].opts.Session}, d.ended)
}

func TestBusySessionStays(t *testing.T) {
	started, unblock := make(chan struct{}), make(chan struct{})
	d := &fakeDriver{hook: func(ctx context.Context, call string) error {
		if call == "wait_visible .busy" {
			close(started)
			<-unblock
		}
		return nil
	}}
	p := New(d, &Options{MaxSessions: 1})
	defer p.Close()

	done := make(chan error)
	go func() {
		_, err := send(t.Context(), p, Steps().WaitFor(".busy").Render(newRequest().CookieJar("a")))
		done <- err
	}()
	<-started

	// over the limit while a renders
	_, err := send(t.Context(), p, Render(newRequest()).CookieJar("b"))
	require.NoError(t, err)

	close(unblock)
	require.NoError(t, <-done)
	assert.Empty(t, d.ended)
}

func TestCookieBridge(t *testing.T) {
	d := &fakeDriver{}
	p := New(d, nil)
	defer p.Close()

	// the jar wraps the downloader, as it wraps every downloader
	rt := middlewares.MultiCookieJar(p)

	resp, err := send(t.Context(), rt, Render(newRequest()))
	require.NoError(t, err)
	assert.Equal(t, []string{"token=x; Path=/", "ad=1; Path=/; Domain=ads.example.net"}, resp.Header.Values("Set-Cookie"))

	// the next request carries it, rendered or not, and the jar dropped the other site's
	_, err = send(t.Context(), rt, Render(newRequest()))
	require.NoError(t, err)
	assert.Equal(t, "token=x", d.pages[1].cookie)
}

func TestCookieBridgeAttributes(t *testing.T) {
	expires := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	sid := &http.Cookie{
		Name:     "sid",
		Value:    "1",
		Domain:   ".example.com",
		Path:     "/",
		Expires:  expires,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	}
	host := &http.Cookie{
		Name:   "host",
		Value:  "2",
		Domain: "example.com",
		Path:   "/",
		Secure: true,
	}

	d := &fakeDriver{
		cookies: []*http.Cookie{
			sid,
			host,
		},
	}
	p := New(d, nil)
	defer p.Close()

	rt := middlewares.MultiCookieJar(p)

	_, err := send(t.Context(), rt, Render(newRequest().Url("https://example.com/start")))
	require.NoError(t, err)
	assert.Empty(t, d.pages[0].opts.Cookies)

	// the page gets the jar's cookies as the browser set them, the host only one without Domain
	_, err = send(t.Context(), rt, Render(newRequest().Url("https://example.com/start")))
	require.NoError(t, err)
	assert.Equal(t, "sid=1; host=2", d.pages[1].cookie)

	want := *host
	want.Domain = ""
	assert.Equal(t, []*http.Cookie{sid, &want}, d.pages[1].opts.Cookies)
}
