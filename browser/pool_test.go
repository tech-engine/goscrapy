package browser

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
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
	"github.com/tech-engine/goscrapy/pkg/middlewaremanager"
	"github.com/tech-engine/goscrapy/pkg/worker"
	"golang.org/x/net/idna"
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
	// pages are CookieSyncers that keep their context's cookies like a browser
	sync bool
	// sync pages list each cookie twice
	repeat bool
	// the sessions' contexts
	contexts map[string]*fakeContext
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

	if b.d.sync {
		b.d.mu.Lock()
		defer b.d.mu.Unlock()

		fc := b.d.contexts[opts.Session]
		if fc == nil {
			fc = &fakeContext{}
		}
		if opts.Session != "" {
			if b.d.contexts == nil {
				b.d.contexts = make(map[string]*fakeContext)
			}
			b.d.contexts[opts.Session] = fc
		}

		return &syncPage{
			fakePage: p,
			context:  fc,
		}, nil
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
	// what SetCookies got
	setCookies []*http.Cookie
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

// syncPage is a fakePage that keeps its context's cookies like a browser. Clicking "set <Set-Cookie>"
// sets one for the page's URL like a script, "del <name>" deletes it.
type syncPage struct {
	*fakePage
	context *fakeContext
}

func (p *syncPage) SetCookies(ctx context.Context, u string, cookies []*http.Cookie) error {
	pu, err := url.Parse(u)
	if err != nil {
		return err
	}

	for _, c := range cookies {
		p.setCookies = append(p.setCookies, c)
		p.context.set(pu, c, true)
	}
	return p.call(ctx, "set_cookies")
}

func (p *syncPage) CookiesFor(ctx context.Context, urls []string) ([]*http.Cookie, error) {
	var cookies, partitioned []*http.Cookie
	for _, u := range urls {
		pu, err := url.Parse(u)
		if err != nil {
			return nil, err
		}

		for _, c := range p.context.sent(pu) {
			same := func(o *http.Cookie) bool {
				return o.Domain == c.Domain && o.Path == c.Path && o.Name == c.Name && o.Partitioned == c.Partitioned
			}
			switch {
			case slices.ContainsFunc(cookies, same) || slices.ContainsFunc(partitioned, same):
			case c.Partitioned:
				partitioned = append(partitioned, c)
			default:
				cookies = append(cookies, c)
			}
		}
	}
	// like cdp, the unpartitioned ones first
	cookies = append(cookies, partitioned...)
	if p.d.repeat {
		cookies = append(cookies, cookies...)
	}
	return cookies, p.call(ctx, "cookies_for "+strings.Join(urls, " "))
}

func (p *syncPage) Cookies(ctx context.Context) ([]*http.Cookie, error) {
	pu, err := url.Parse(p.url)
	if err != nil {
		return nil, err
	}

	cookies := p.context.sent(pu)
	if p.d.repeat {
		cookies = append(cookies, cookies...)
	}
	return cookies, p.call(ctx, "cookies")
}

func (p *syncPage) Captured(ctx context.Context) ([]Captured, error) {
	if err := p.call(ctx, "captured"); err != nil {
		return nil, err
	}
	return p.fakePage.Captured(ctx)
}

func (p *syncPage) Click(ctx context.Context, sel string) error {
	pu, err := url.Parse(p.url)
	if err != nil {
		return err
	}

	switch op, arg, _ := strings.Cut(sel, " "); op {
	case "set":
		c, err := http.ParseSetCookie(arg)
		if err != nil {
			return err
		}
		p.context.set(pu, c, false)
	case "del":
		p.context.del(arg)
	}
	return p.fakePage.Click(ctx, sel)
}

// fakeContext is a browser context's cookies
type fakeContext struct {
	mu      sync.Mutex
	cookies []*http.Cookie
}

// set sets c for u like Chrome: host only without Domain, a leading dot with it, Secure over https, the
// expiry in seconds and at most 400 days away. One with the value "refused" isn't set. A partitioned one
// is another copy than an unpartitioned one, sync replaces both like a driver's SetCookies.
func (fc *fakeContext) set(u *url.URL, c *http.Cookie, sync bool) {
	if c.Value == "refused" {
		return
	}

	sc := *c
	sc.Domain = fakeHost(u)
	if c.Domain != "" {
		sc.Domain = "." + strings.TrimPrefix(c.Domain, ".")
	}
	sc.Path = cmp.Or(sc.Path, "/")
	sc.Secure = sc.Secure || u.Scheme == "https"
	sc.MaxAge = 0
	if !sc.Expires.IsZero() {
		latest := time.Now().Add(400 * 24 * time.Hour)
		if sc.Expires.After(latest) {
			sc.Expires = latest
		}
		sc.Expires = sc.Expires.Truncate(time.Second)
	}

	fc.mu.Lock()
	defer fc.mu.Unlock()

	fc.cookies = slices.DeleteFunc(fc.cookies, func(o *http.Cookie) bool {
		return o.Domain == sc.Domain && o.Path == sc.Path && o.Name == sc.Name && (sync || o.Partitioned == sc.Partitioned)
	})
	if c.MaxAge >= 0 {
		fc.cookies = append(fc.cookies, &sc)
	}
}

func (fc *fakeContext) del(name string) {
	fc.mu.Lock()
	defer fc.mu.Unlock()

	fc.cookies = slices.DeleteFunc(fc.cookies, func(c *http.Cookie) bool {
		return c.Name == name
	})
}

// sent returns copies of the cookies sent to u
func (fc *fakeContext) sent(u *url.URL) []*http.Cookie {
	host := fakeHost(u)
	path := cmp.Or(u.Path, "/")

	fc.mu.Lock()
	defer fc.mu.Unlock()

	var cookies, partitioned []*http.Cookie
	for _, c := range fc.cookies {
		domain := c.Domain == host || (strings.HasPrefix(c.Domain, ".") && (host == c.Domain[1:] || strings.HasSuffix(host, c.Domain)))
		if !domain || !strings.HasPrefix(path, c.Path) || (c.Secure && u.Scheme != "https") {
			continue
		}

		cc := *c
		if cc.Partitioned {
			partitioned = append(partitioned, &cc)
			continue
		}
		cookies = append(cookies, &cc)
	}
	// a browser's order isn't the one they were set in
	return append(partitioned, cookies...)
}

// fakeHost is u's host in punycode, as Chrome has it
func fakeHost(u *url.URL) string {
	host, err := idna.Lookup.ToASCII(u.Hostname())
	if err != nil {
		panic(err)
	}
	return host
}

// value returns the value of the context's cookie named name, "" without one
func (fc *fakeContext) value(name string) string {
	fc.mu.Lock()
	defer fc.mu.Unlock()

	for _, c := range fc.cookies {
		if c.Name == name {
			return c.Value
		}
	}
	return ""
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

// newSyncPool returns a pool whose pages keep cookies like a browser, behind a cookie jar and mw. A
// request with plain in its query goes to a site that sets the cookies in its query's set instead.
func newSyncPool(t *testing.T, opts *Options, mw middlewaremanager.Middleware) (*fakeDriver, http.RoundTripper) {
	t.Helper()

	d := &fakeDriver{sync: true}
	p := New(d, opts)
	t.Cleanup(func() {
		p.Close()
	})

	var pool http.RoundTripper = p
	if mw != nil {
		pool = mw(p)
	}

	rt := middlewares.MultiCookieJar(middlewaremanager.MiddlewareFunc(func(req *http.Request) (*http.Response, error) {
		if !req.URL.Query().Has("plain") {
			return pool.RoundTrip(req)
		}

		resp := &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{},
			Body:       http.NoBody,
			Request:    req,
		}
		for _, c := range req.URL.Query()["set"] {
			resp.Header.Add("Set-Cookie", c)
		}
		resp.Header.Set("X-Cookie", req.Header.Get("Cookie"))
		return resp, nil
	}))
	return d, rt
}

// plain gets u without rendering, setting the cookies in set, and returns the Cookie header the jar sent
func plain(t *testing.T, rt http.RoundTripper, jar, u string, set ...string) string {
	t.Helper()

	q := url.Values{
		"plain": {"1"},
		"set":   set,
	}
	req := (&core.Request{}).Url(u+"?"+q.Encode()).SetHeader("User-Agent", "goscrapy").CookieJar(jar)

	resp, err := send(t.Context(), rt, req)
	require.NoError(t, err)
	return resp.Header.Get("X-Cookie")
}

func TestCookieSync(t *testing.T) {
	d, rt := newSyncPool(t, nil, nil)

	plain(t, rt, "", "http://example.com/", "sid=1; Domain=example.com; Path=/; HttpOnly")

	// the page gets the jar's cookies with their attributes, not with the Cookie header
	resp, err := send(t.Context(), rt, Render(newRequest()))
	require.NoError(t, err)
	assert.Empty(t, d.pages[0].cookie)
	assert.Equal(t, []*http.Cookie{
		{
			Name:     "sid",
			Value:    "1",
			Domain:   ".example.com",
			Path:     "/",
			HttpOnly: true,
		},
	}, d.pages[0].setCookies)
	assert.Empty(t, resp.Header.Values("Set-Cookie"), "nothing changed")

	// the response has what the page changed, then the jar and the session agree on it
	resp, err = send(t.Context(), rt, Steps().Click("set pref=a; Path=/").Render(newRequest().CookieJar("a")))
	require.NoError(t, err)
	assert.Equal(t, []string{"pref=a; Path=/"}, resp.Header.Values("Set-Cookie"))
	assert.Equal(t, "pref=a", plain(t, rt, "a", "http://example.com/"))

	_, err = send(t.Context(), rt, Render(newRequest().CookieJar("a")))
	require.NoError(t, err)
	assert.Empty(t, d.pages[2].setCookies)
}

func TestCookieSyncStalePush(t *testing.T) {
	started, unblock := make(chan struct{}), make(chan struct{})
	waiting, navigated := make(chan struct{}), make(chan struct{})
	d, rt := newSyncPool(t, &Options{MaxPages: 1}, func(next http.RoundTripper) http.RoundTripper {
		return middlewaremanager.MiddlewareFunc(func(req *http.Request) (*http.Response, error) {
			if req.URL.Path == "/second" {
				close(waiting)
				return next.RoundTrip(req)
			}

			// the first's response gets back to the jar once the second page opened
			resp, err := next.RoundTrip(req)
			<-navigated
			return resp, err
		})
	})
	d.hook = func(ctx context.Context, call string) error {
		switch {
		case call == "wait_visible .busy":
			close(started)
			<-unblock
		case strings.HasPrefix(call, "navigate http://example.com/second"):
			close(navigated)
		}
		return nil
	}

	plain(t, rt, "a", "http://example.com/", "sid=1; Path=/")

	// a script of the first page rotates sid once it goes on
	first := make(chan error)
	go func() {
		_, err := send(t.Context(), rt, Steps().WaitFor(".busy").Click("set sid=2; Path=/").Render(newRequest().CookieJar("a")))
		first <- err
	}()
	<-started

	// the second was sent with sid=1 and waits for a page meanwhile
	second := make(chan error)
	go func() {
		_, err := send(t.Context(), rt, Render(newRequest().Url("http://example.com/second").CookieJar("a")))
		second <- err
	}()
	<-waiting

	close(unblock)
	require.NoError(t, <-first)
	require.NoError(t, <-second)

	assert.Empty(t, d.pages[1].setCookies, "the context has the newer sid")
	assert.Equal(t, "2", d.contexts[d.pages[1].opts.Session].value("sid"))
	assert.Equal(t, "sid=2", plain(t, rt, "a", "http://example.com/"))
}

func TestCookieSyncPlainChange(t *testing.T) {
	d, rt := newSyncPool(t, nil, nil)
	d.hook = func(ctx context.Context, call string) error {
		if call == "wait_visible .busy" {
			// a plain request changes sid while the page renders
			plain(t, rt, "a", "http://example.com/", "sid=3; Path=/")
		}
		return nil
	}

	plain(t, rt, "a", "http://example.com/", "sid=1; Path=/")

	resp, err := send(t.Context(), rt, Steps().WaitFor(".busy").Render(newRequest().CookieJar("a")))
	require.NoError(t, err)
	assert.Empty(t, resp.Header.Values("Set-Cookie"), "the page didn't change sid")
	assert.Equal(t, "sid=3", plain(t, rt, "a", "http://example.com/"), "the newer sid stays")

	_, err = send(t.Context(), rt, Render(newRequest().CookieJar("a")))
	require.NoError(t, err)
	assert.Equal(t, "3", d.contexts[d.pages[1].opts.Session].value("sid"), "the next page gets it")
}

func TestCookieSyncDeleted(t *testing.T) {
	d, rt := newSyncPool(t, nil, nil)

	plain(t, rt, "a", "https://example.com/", "sid=1; Path=/", "pref=1; Path=/prefs; Secure", "big=refused; Path=/")

	// the context gets pref on its path and refuses big
	_, err := send(t.Context(), rt, Render(newRequest().Url("https://example.com/prefs/start").CookieJar("a")))
	require.NoError(t, err)

	// a logout deletes sid, pref of another path and big the context never had aren't deleted
	resp, err := send(t.Context(), rt, Steps().Click("del sid").Render(newRequest().Url("https://example.com/start").CookieJar("a")))
	require.NoError(t, err)
	assert.Equal(t, []string{"sid=; Path=/; Max-Age=0"}, resp.Header.Values("Set-Cookie"))
	assert.Contains(t, d.pages[1].calls, "cookies_for https://example.com/ https://example.com/prefs")
	assert.Equal(t, "pref=1; big=refused", plain(t, rt, "a", "https://example.com/prefs/x"))
}

func TestCookieSyncBrowserChanges(t *testing.T) {
	d, rt := newSyncPool(t, nil, nil)

	plain(t, rt, "a", "http://example.com/", "sid=1; Path=/; Max-Age=43200000")

	// the browser keeps it Secure over https and caps the expiry at 400 days, neither is a change
	for range 2 {
		resp, err := send(t.Context(), rt, Render(newRequest().Url("https://example.com/start").CookieJar("a")))
		require.NoError(t, err)
		assert.Empty(t, resp.Header.Values("Set-Cookie"))
	}
	assert.Len(t, d.pages[0].setCookies, 1)
	assert.Empty(t, d.pages[1].setCookies, "the jar didn't change")
	assert.Equal(t, "sid=1", plain(t, rt, "a", "http://example.com/"), "still sent over http")
}

func TestCookieSyncOwnCookies(t *testing.T) {
	// a middleware after the jar replaces cf, like Clearance, and takes t out
	d, rt := newSyncPool(t, nil, func(next http.RoundTripper) http.RoundTripper {
		return middlewaremanager.MiddlewareFunc(func(req *http.Request) (*http.Response, error) {
			cookie := strings.Replace(req.Header.Get("Cookie"), "cf=old", "cf=new", 1)
			req.Header.Set("Cookie", strings.Replace(cookie, "; t=1", "", 1))
			return next.RoundTrip(req)
		})
	})

	plain(t, rt, "a", "http://example.com/", "cf=old; Domain=example.com; Path=/", "sid=1; Path=/", "t=1; Path=/")

	resp, err := send(t.Context(), rt, Render(newRequest().CookieJar("a")))
	require.NoError(t, err)
	assert.Equal(t, []*http.Cookie{
		{
			Name:  "cf",
			Value: "new",
			Path:  "/",
		},
		{
			Name:  "sid",
			Value: "1",
			Path:  "/",
		},
	}, d.pages[0].setCookies, "the header's own host only, the jar's cf and t aren't set")
	assert.Empty(t, resp.Header.Values("Set-Cookie"), "the request's own cookie isn't the page's")
	assert.Equal(t, "cf=old; sid=1; t=1", plain(t, rt, "a", "http://example.com/"))
}

func TestCookieSyncSnapshot(t *testing.T) {
	_, rt := newSyncPool(t, nil, nil)

	resp, err := send(t.Context(), rt, Steps().Click("set pref=a; Path=/").Run(snapshotScript).Render(newRequest()))
	require.NoError(t, err)

	res := resp.Request.Context().Value(resultKey{}).(*Result)
	snap, ok := res.Values["snap"].(core.IResponseReader)
	require.True(t, ok)
	assert.Len(t, snap.Cookies(), 1, "the snapshot has the page's change")
	assert.Equal(t, []string{"pref=a; Path=/"}, resp.Header.Values("Set-Cookie"), "the response too")
}

func TestCookieSyncConcurrent(t *testing.T) {
	d, rt := newSyncPool(t, nil, nil)

	// the pages of a session read their cookies back at once
	var arrived sync.WaitGroup
	arrived.Add(defaultMaxPages)
	d.hook = func(ctx context.Context, call string) error {
		if strings.HasPrefix(call, "click set") {
			arrived.Done()
			arrived.Wait()
		}
		return nil
	}

	// they sync one at a time, each one's cookie reaches the jar
	var wg sync.WaitGroup
	for i := range defaultMaxPages {
		wg.Go(func() {
			set := fmt.Sprintf("set c%d=1; Path=/", i)
			_, err := send(t.Context(), rt, Steps().Click(set).Render(newRequest().CookieJar("a")))
			assert.NoError(t, err)
		})
	}
	wg.Wait()

	sent := plain(t, rt, "a", "http://example.com/")
	for i := range defaultMaxPages {
		assert.Contains(t, sent, fmt.Sprintf("c%d=1", i))
	}
}

// navigateParent goes on to example.com
func navigateParent(ctx context.Context, p *Page) error {
	return p.Navigate("http://example.com/x")
}

func TestCookieSyncOtherHost(t *testing.T) {
	d, rt := newSyncPool(t, nil, nil)
	www := newRequest().Url("http://www.example.com/start").CookieJar("a")

	// a host only cookie of example.com can't be set from www, it'd be a domain cookie
	resp, err := send(t.Context(), rt, Steps().Run(navigateParent).Click("set sid=1; Path=/").Render(www))
	require.NoError(t, err)
	assert.Empty(t, resp.Header.Values("Set-Cookie"))
	assert.Empty(t, plain(t, rt, "a", "http://www.example.com/"))

	_, err = send(t.Context(), rt, Render(www))
	require.NoError(t, err)
	assert.Empty(t, d.pages[1].setCookies, "no second copy")

	// a render on that host gives it to the jar
	resp, err = send(t.Context(), rt, Render(newRequest().CookieJar("a")))
	require.NoError(t, err)
	assert.Equal(t, []string{"sid=1; Path=/"}, resp.Header.Values("Set-Cookie"))
	assert.Equal(t, "sid=1", plain(t, rt, "a", "http://example.com/"))
	assert.Empty(t, plain(t, rt, "a", "http://www.example.com/"))

	// a change there waits for a render on that host too
	_, err = send(t.Context(), rt, Steps().Run(navigateParent).Click("set sid=2; Path=/").Render(www))
	require.NoError(t, err)
	assert.Equal(t, "sid=1", plain(t, rt, "a", "http://example.com/"))

	_, err = send(t.Context(), rt, Render(newRequest().CookieJar("a")))
	require.NoError(t, err)
	assert.Equal(t, "sid=2", plain(t, rt, "a", "http://example.com/"))

	// and so does a deletion, the jar's sid doesn't come back meanwhile
	resp, err = send(t.Context(), rt, Steps().Run(navigateParent).Click("del sid").Render(www))
	require.NoError(t, err)
	assert.Empty(t, resp.Header.Values("Set-Cookie"), "it'd delete www's own")

	resp, err = send(t.Context(), rt, Render(newRequest().CookieJar("a")))
	require.NoError(t, err)
	assert.Equal(t, []string{"sid=; Path=/; Max-Age=0"}, resp.Header.Values("Set-Cookie"))
	assert.Empty(t, plain(t, rt, "a", "http://example.com/"))
}

// navigateOther goes on to www.other.org
func navigateOther(ctx context.Context, p *Page) error {
	return p.Navigate("http://www.other.org/x")
}

func TestCookieSyncOtherSite(t *testing.T) {
	_, rt := newSyncPool(t, nil, nil)
	other := newRequest().Url("http://www.other.org/start").CookieJar("a")

	resp, err := send(t.Context(), rt, Steps().Run(navigateOther).Click("set sid=1; Domain=.other.org; Path=/").Render(newRequest().CookieJar("a")))
	require.NoError(t, err)
	assert.Equal(t, []string{"sid=1; Path=/; Domain=other.org"}, resp.Header.Values("Set-Cookie"), "the jar drops it, it's another site's")
	assert.Empty(t, plain(t, rt, "a", "http://www.other.org/"))

	// a render there gives it to the jar
	_, err = send(t.Context(), rt, Render(other))
	require.NoError(t, err)
	assert.Equal(t, "sid=1", plain(t, rt, "a", "http://www.other.org/"))

	// a change waits for a render there too
	_, err = send(t.Context(), rt, Steps().Run(navigateOther).Click("set sid=2; Domain=.other.org; Path=/").Render(newRequest().CookieJar("a")))
	require.NoError(t, err)
	assert.Equal(t, "sid=1", plain(t, rt, "a", "http://www.other.org/"))

	_, err = send(t.Context(), rt, Render(other))
	require.NoError(t, err)
	assert.Equal(t, "sid=2", plain(t, rt, "a", "http://www.other.org/"))

	// and so does a deletion, the jar's sid doesn't come back meanwhile
	_, err = send(t.Context(), rt, Steps().Run(navigateOther).Click("del sid").Render(newRequest().CookieJar("a")))
	require.NoError(t, err)

	resp, err = send(t.Context(), rt, Render(other))
	require.NoError(t, err)
	assert.Equal(t, []string{"sid=; Path=/; Domain=other.org; Max-Age=0"}, resp.Header.Values("Set-Cookie"))
	assert.Empty(t, plain(t, rt, "a", "http://www.other.org/"))
}

func TestCookieSyncJarDeleted(t *testing.T) {
	d, rt := newSyncPool(t, nil, nil)

	plain(t, rt, "a", "http://example.com/", "sid=1; Domain=example.com; Path=/", "pref=1; Path=/")

	_, err := send(t.Context(), rt, Render(newRequest().SetHeader("Cookie", "own=1").CookieJar("a")))
	require.NoError(t, err)

	// a plain logout deletes sid in the session too, the request's own cookie isn't the jar's
	plain(t, rt, "a", "http://example.com/", "sid=; Domain=example.com; Path=/; Max-Age=0")

	_, err = send(t.Context(), rt, Render(newRequest().CookieJar("a")))
	require.NoError(t, err)
	assert.Equal(t, []*http.Cookie{
		{
			Name:   "sid",
			Domain: ".example.com",
			Path:   "/",
			Secure: true,
			MaxAge: -1,
		},
	}, d.pages[1].setCookies)

	fc := d.contexts[d.pages[1].opts.Session]
	assert.Empty(t, fc.value("sid"))
	assert.Equal(t, "1", fc.value("pref"))
	assert.Equal(t, "1", fc.value("own"))
}

// a page's second copy of a cookie goes to the jar and the context keeps just it
func TestCookieSyncSecondCopy(t *testing.T) {
	tests := []struct {
		name string
		url  string
		jar  string
		page string
	}{
		{
			name: "partitioned next to the jar's",
			url:  "https://example.com/start",
			jar:  "sid=1; Path=/",
			page: "sid=2; Path=/; Secure; SameSite=None; Partitioned",
		},
		{
			name: "unpartitioned next to the jar's partitioned",
			url:  "https://example.com/start",
			jar:  "sid=1; Path=/; Secure; SameSite=None; Partitioned",
			page: "sid=2; Path=/; Secure",
		},
		{
			name: "a domain one from a subdomain",
			url:  "https://www.example.com/start",
			jar:  "sid=1; Path=/; Domain=example.com",
			page: "sid=2; Path=/; Domain=example.com; Secure; SameSite=None; Partitioned",
		},
		{
			name: "partitioned with the jar's value",
			url:  "https://example.com/start",
			jar:  "sid=1; Path=/",
			page: "sid=1; Path=/; Secure; SameSite=None; Partitioned",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d, rt := newSyncPool(t, nil, nil)

			plain(t, rt, "a", tt.url, tt.jar)

			page, err := http.ParseSetCookie(tt.page)
			require.NoError(t, err)

			resp, err := send(t.Context(), rt, Steps().Click("set "+tt.page).Render(newRequest().Url(tt.url).CookieJar("a")))
			require.NoError(t, err)
			assert.Equal(t, []string{tt.page}, resp.Header.Values("Set-Cookie"))
			assert.Equal(t, "sid="+page.Value, plain(t, rt, "a", "https://example.com/"))

			u, err := url.Parse("https://example.com/")
			require.NoError(t, err)

			fc := d.contexts[d.pages[0].opts.Session]
			sent := fc.sent(u)
			require.Len(t, sent, 1)
			assert.Equal(t, page.Value, sent[0].Value)
			assert.Equal(t, page.Partitioned, sent[0].Partitioned)

			// agreed on, the next page doesn't set it again
			resp, err = send(t.Context(), rt, Render(newRequest().Url(tt.url).CookieJar("a")))
			require.NoError(t, err)
			assert.Empty(t, resp.Header.Values("Set-Cookie"))
			assert.Empty(t, d.pages[1].setCookies)
			assert.Len(t, fc.sent(u), 1)
		})
	}
}

// a page whose second copy can't be set again fails, so the jar doesn't get it
func TestCookieSyncSecondCopyFails(t *testing.T) {
	for _, failing := range []string{"set_cookies", "cookies_for"} {
		t.Run(failing, func(t *testing.T) {
			d, rt := newSyncPool(t, nil, nil)

			plain(t, rt, "a", "https://example.com/", "sid=1; Path=/")
			_, err := send(t.Context(), rt, Render(newRequest().Url("https://example.com/start").CookieJar("a")))
			require.NoError(t, err)

			d.hook = func(ctx context.Context, call string) error {
				if strings.HasPrefix(call, failing) {
					return errors.New("page closed")
				}
				return nil
			}
			_, err = send(t.Context(), rt, Steps().Click("set sid=2; Path=/; Secure; SameSite=None; Partitioned").Render(newRequest().Url("https://example.com/start").CookieJar("a")))
			require.Error(t, err)
			d.hook = nil

			assert.Equal(t, "sid=1", plain(t, rt, "a", "https://example.com/"))
		})
	}
}

// a second copy the context can't drop isn't agreed on, so the jar keeps the page's whichever copy a
// browser gives first
func TestCookieSyncSecondCopyKept(t *testing.T) {
	tests := []struct {
		name string
		jar  string
		// the page's copy, one the context can't set
		page *http.Cookie
		next string
	}{
		{
			name: "looked up",
			jar:  "sid=1; Path=/a; Secure",
			page: &http.Cookie{
				Name:        "sid",
				Value:       "refused",
				Domain:      "example.com",
				Path:        "/a",
				Secure:      true,
				Partitioned: true,
			},
			next: "https://example.com/b",
		},
		{
			name: "pushed",
			jar:  "sid=1; Path=/a; Secure; SameSite=None; Partitioned",
			page: &http.Cookie{
				Name:   "sid",
				Value:  "refused",
				Domain: "example.com",
				Path:   "/a",
				Secure: true,
			},
			next: "https://example.com/a/start",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d, rt := newSyncPool(t, nil, nil)

			plain(t, rt, "a", "https://example.com/a/", tt.jar)

			_, err := send(t.Context(), rt, Render(newRequest().Url("https://example.com/a/start").CookieJar("a")))
			require.NoError(t, err)

			fc := d.contexts[d.pages[0].opts.Session]
			fc.mu.Lock()
			fc.cookies = append(fc.cookies, tt.page)
			fc.mu.Unlock()

			for _, u := range []string{"https://example.com/a/start", tt.next} {
				_, err = send(t.Context(), rt, Render(newRequest().Url(u).CookieJar("a")))
				require.NoError(t, err)
				assert.Equal(t, "sid=refused", plain(t, rt, "a", "https://example.com/a/"))
			}
		})
	}
}

func TestCookieSyncSecondCopyKeptNoJar(t *testing.T) {
	// without a jar of ours, the response gives the page's to the one around
	d := &fakeDriver{sync: true}
	p := New(d, nil)
	t.Cleanup(func() {
		p.Close()
	})

	_, err := send(t.Context(), p, Steps().Click("set sid=1; Path=/a; Secure").Render(newRequest().Url("https://example.com/a/start").CookieJar("a")))
	require.NoError(t, err)

	fc := d.contexts[d.pages[0].opts.Session]
	fc.mu.Lock()
	fc.cookies = append(fc.cookies, &http.Cookie{
		Name:        "sid",
		Value:       "refused",
		Domain:      "example.com",
		Path:        "/a",
		Secure:      true,
		Partitioned: true,
	})
	fc.mu.Unlock()

	for _, u := range []string{"https://example.com/a/start", "https://example.com/b"} {
		resp, err := send(t.Context(), p, Render(newRequest().Url(u).CookieJar("a")))
		require.NoError(t, err)
		assert.Equal(t, []string{"sid=refused; Path=/a; Secure; Partitioned"}, resp.Header.Values("Set-Cookie"))
	}
}

// a cookie the lookup of another path gives again isn't a second copy
func TestCookieSyncLookedUpAgain(t *testing.T) {
	d, rt := newSyncPool(t, nil, nil)

	plain(t, rt, "a", "https://example.com/b/", "sid=1; Path=/", "pref=1; Path=/b")
	_, err := send(t.Context(), rt, Render(newRequest().Url("https://example.com/b/x").CookieJar("a")))
	require.NoError(t, err)

	resp, err := send(t.Context(), rt, Steps().Click("set sid=2; Path=/").Render(newRequest().Url("https://example.com/a").CookieJar("a")))
	require.NoError(t, err)
	assert.Contains(t, d.pages[1].calls, "cookies_for https://example.com/b")
	assert.Len(t, resp.Header.Values("Set-Cookie"), 1)
	assert.Empty(t, d.pages[1].setCookies)
	assert.Equal(t, "sid=2", plain(t, rt, "a", "https://example.com/a"))
}

// a driver that lists a cookie twice doesn't make it two copies
func TestCookieSyncListedTwice(t *testing.T) {
	d, rt := newSyncPool(t, nil, nil)
	d.repeat = true

	plain(t, rt, "a", "https://example.com/", "sid=1; Path=/")
	resp, err := send(t.Context(), rt, Render(newRequest().Url("https://example.com/").CookieJar("a")))
	require.NoError(t, err)
	assert.Empty(t, resp.Header.Values("Set-Cookie"))

	// agreed on, the next page doesn't set it again
	_, err = send(t.Context(), rt, Render(newRequest().Url("https://example.com/").CookieJar("a")))
	require.NoError(t, err)
	assert.Empty(t, d.pages[1].setCookies)

	resp, err = send(t.Context(), rt, Steps().Click("set sid=2; Path=/").Render(newRequest().Url("https://example.com/").CookieJar("a")))
	require.NoError(t, err)
	assert.Len(t, resp.Header.Values("Set-Cookie"), 1)
	assert.Empty(t, d.pages[2].setCookies)
	assert.Equal(t, "sid=2", plain(t, rt, "a", "https://example.com/"))
}

// a cookie the page changes again while the pool reads them isn't another copy, its newer value stays
func TestCookieSyncChangedWhileRead(t *testing.T) {
	d, rt := newSyncPool(t, nil, nil)

	plain(t, rt, "a", "https://example.com/b/", "sid=1; Path=/", "pref=1; Path=/b")
	_, err := send(t.Context(), rt, Render(newRequest().Url("https://example.com/b/x").CookieJar("a")))
	require.NoError(t, err)

	fc := d.contexts[d.pages[0].opts.Session]
	u, err := url.Parse("https://example.com/a")
	require.NoError(t, err)

	// the page sets sid=3 right after its cookies are read
	var once sync.Once
	d.hook = func(ctx context.Context, call string) error {
		if call == "cookies" {
			once.Do(func() {
				fc.set(u, &http.Cookie{
					Name:  "sid",
					Value: "3",
					Path:  "/",
				}, false)
			})
		}
		return nil
	}
	_, err = send(t.Context(), rt, Steps().Click("set sid=2; Path=/").Render(newRequest().Url("https://example.com/a").CookieJar("a")))
	require.NoError(t, err)
	d.hook = nil

	assert.Contains(t, d.pages[1].calls, "cookies_for https://example.com/b")
	assert.Empty(t, d.pages[1].setCookies)
	assert.Equal(t, "3", fc.value("sid"))
}

// a second copy only the lookup gives, a Secure one an http page doesn't get, counts too
func TestCookieSyncSecondCopyLookedUp(t *testing.T) {
	d, rt := newSyncPool(t, nil, nil)

	plain(t, rt, "a", "http://example.com/b/", "sid=1; Path=/", "pref=1; Path=/b")
	_, err := send(t.Context(), rt, Render(newRequest().Url("http://example.com/b/x").CookieJar("a")))
	require.NoError(t, err)

	fc := d.contexts[d.pages[0].opts.Session]
	fc.mu.Lock()
	fc.cookies = append(fc.cookies, &http.Cookie{
		Name:        "sid",
		Value:       "2",
		Domain:      "example.com",
		Path:        "/",
		Secure:      true,
		Partitioned: true,
	})
	fc.mu.Unlock()

	resp, err := send(t.Context(), rt, Render(newRequest().Url("http://example.com/a").CookieJar("a")))
	require.NoError(t, err)
	assert.Equal(t, []string{"sid=2; Path=/; Secure; Partitioned"}, resp.Header.Values("Set-Cookie"))
	assert.Equal(t, "sid=2", plain(t, rt, "a", "https://example.com/"))

	u, err := url.Parse("https://example.com/")
	require.NoError(t, err)

	sent := fc.sent(u)
	require.Len(t, sent, 1)
	assert.Equal(t, "2", sent[0].Value)
}

// another host's copies stay as they are, a page here can't set them
func TestCookieSyncSecondCopyOtherHost(t *testing.T) {
	d, rt := newSyncPool(t, nil, nil)

	plain(t, rt, "a", "https://shop.example.com/", "sid=1; Domain=shop.example.com; Path=/")
	_, err := send(t.Context(), rt, Render(newRequest().Url("https://shop.example.com/").CookieJar("a")))
	require.NoError(t, err)

	fc := d.contexts[d.pages[0].opts.Session]
	fc.mu.Lock()
	fc.cookies = append(fc.cookies, &http.Cookie{
		Name:        "sid",
		Value:       "2",
		Domain:      ".shop.example.com",
		Path:        "/",
		Secure:      true,
		Partitioned: true,
	})
	fc.mu.Unlock()

	resp, err := send(t.Context(), rt, Render(newRequest().Url("https://www.example.com/").CookieJar("a")))
	require.NoError(t, err)
	assert.Contains(t, d.pages[1].calls, "cookies_for https://shop.example.com/")
	assert.Empty(t, resp.Header.Values("Set-Cookie"))
	assert.Empty(t, d.pages[1].setCookies)

	u, err := url.Parse("https://shop.example.com/")
	require.NoError(t, err)
	assert.Len(t, fc.sent(u), 2)
}

func TestCookieSyncRefused(t *testing.T) {
	d, rt := newSyncPool(t, nil, nil)

	plain(t, rt, "a", "http://example.com/", "sid=1; Path=/")
	_, err := send(t.Context(), rt, Render(newRequest().CookieJar("a")))
	require.NoError(t, err)

	// the browser refuses the jar's new sid and keeps its old one, which isn't the page's
	plain(t, rt, "a", "http://example.com/", "sid=refused; Path=/")
	resp, err := send(t.Context(), rt, Render(newRequest().CookieJar("a")))
	require.NoError(t, err)
	assert.Empty(t, resp.Header.Values("Set-Cookie"))
	assert.Equal(t, "sid=refused", plain(t, rt, "a", "http://example.com/"))

	// not agreed on, the next page sets it again
	_, err = send(t.Context(), rt, Render(newRequest().CookieJar("a")))
	require.NoError(t, err)
	assert.Len(t, d.pages[2].setCookies, 1)
}

func TestCookieSyncIDN(t *testing.T) {
	d, rt := newSyncPool(t, nil, nil)

	plain(t, rt, "a", "http://bücher.example/", "sid=1; Path=/")

	// the browser has the host in punycode, its host only cookies stay host only
	resp, err := send(t.Context(), rt, Steps().Click("set p=1; Path=/").Render(newRequest().Url("http://bücher.example/start").CookieJar("a")))
	require.NoError(t, err)
	assert.Len(t, d.pages[0].setCookies, 1)
	assert.Equal(t, []string{"p=1; Path=/"}, resp.Header.Values("Set-Cookie"))
	assert.Empty(t, plain(t, rt, "a", "http://sub.bücher.example/"))

	resp, err = send(t.Context(), rt, Render(newRequest().Url("http://bücher.example/start").CookieJar("a")))
	require.NoError(t, err)
	assert.Empty(t, d.pages[1].setCookies, "agreed on")
	assert.Empty(t, resp.Header.Values("Set-Cookie"))
}

func TestCookieSyncOwnOverDropped(t *testing.T) {
	d, rt := newSyncPool(t, nil, nil)

	plain(t, rt, "a", "http://example.com/", "sid=1; Path=/")
	_, err := send(t.Context(), rt, Render(newRequest().CookieJar("a")))
	require.NoError(t, err)

	// the jar drops sid, the request sends its own
	plain(t, rt, "a", "http://example.com/", "sid=; Path=/; Max-Age=0")
	_, err = send(t.Context(), rt, Render(newRequest().SetHeader("Cookie", "sid=abc").CookieJar("a")))
	require.NoError(t, err)
	assert.Equal(t, "abc", d.contexts[d.pages[1].opts.Session].value("sid"))
}

func TestCookieSyncOwnName(t *testing.T) {
	d, rt := newSyncPool(t, nil, nil)

	plain(t, rt, "a", "http://example.com/", "sid=1; Path=/")

	// the header has both, the request's own goes
	_, err := send(t.Context(), rt, Render(newRequest().SetHeader("Cookie", "sid=abc").CookieJar("a")))
	require.NoError(t, err)
	assert.Len(t, d.pages[0].setCookies, 1)
	assert.Equal(t, "abc", d.contexts[d.pages[0].opts.Session].value("sid"))
}

func TestCookieSyncWaitGivesUp(t *testing.T) {
	d, rt := newSyncPool(t, nil, nil)

	var once sync.Once
	started, unblock := make(chan struct{}), make(chan struct{})
	d.hook = func(ctx context.Context, call string) error {
		if call == "set_cookies" {
			once.Do(func() {
				close(started)
			})
			<-unblock
		}
		return nil
	}
	defer close(unblock)

	plain(t, rt, "a", "http://example.com/", "sid=1; Path=/")

	// the first page of the session hangs while it sets its cookies
	go send(t.Context(), rt, Render(newRequest().CookieJar("a")))
	<-started

	// the second waits for its turn until its deadline
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()

	second := make(chan error)
	go func() {
		_, err := send(ctx, rt, Render(newRequest().CookieJar("a")))
		second <- err
	}()

	select {
	case err := <-second:
		assert.ErrorIs(t, err, context.DeadlineExceeded)
	case <-time.After(5 * time.Second):
		t.Fatal("the second page waited past its deadline")
	}
}

// watchedJar is a request's jar that tells when its cookies are read
type watchedJar struct {
	http.CookieJar
	read func()
}

func (j watchedJar) Cookies(u *url.URL) []*http.Cookie {
	j.read()
	return j.CookieJar.Cookies(u)
}

func TestCookieSyncJarReadInTurn(t *testing.T) {
	var readOnce sync.Once
	read := make(chan struct{})
	d, rt := newSyncPool(t, nil, func(next http.RoundTripper) http.RoundTripper {
		return middlewaremanager.MiddlewareFunc(func(req *http.Request) (*http.Response, error) {
			if req.URL.Path == "/second" {
				jar := core.ExtractCtxValue(req.Context(), "GOSCookieJar").(http.CookieJar)
				ctx := core.InjectCtxValue(req.Context(), "GOSCookieJar", watchedJar{
					CookieJar: jar,
					read: func() {
						readOnce.Do(func() {
							close(read)
						})
					},
				})
				req = req.WithContext(ctx)
			}
			return next.RoundTrip(req)
		})
	})

	plain(t, rt, "a", "http://example.com/", "sid=1; Path=/")
	_, err := send(t.Context(), rt, Render(newRequest().CookieJar("a")))
	require.NoError(t, err)
	plain(t, rt, "a", "http://example.com/", "sid=2; Path=/")

	// the first page rotates sid and hangs while it reads its cookies back
	var once sync.Once
	pulling, unblock := make(chan struct{}), make(chan struct{})
	d.hook = func(ctx context.Context, call string) error {
		if call == "cookies" {
			once.Do(func() {
				close(pulling)
				<-unblock
			})
		}
		return nil
	}

	first := make(chan error)
	go func() {
		_, err := send(t.Context(), rt, Steps().Click("set sid=3; Path=/").Render(newRequest().CookieJar("a")))
		first <- err
	}()
	<-pulling

	// the second reads the jar in its turn, after the first gave it sid=3
	second := make(chan error)
	go func() {
		_, err := send(t.Context(), rt, Render(newRequest().Url("http://example.com/second").CookieJar("a")))
		second <- err
	}()

	select {
	case <-read:
	case <-time.After(300 * time.Millisecond):
	}
	close(unblock)
	require.NoError(t, <-first)
	require.NoError(t, <-second)

	fc := d.contexts[d.pages[2].opts.Session]
	assert.Equal(t, "3", fc.value("sid"))
	assert.Empty(t, d.pages[2].setCookies)
}

func TestCookieSyncFailedRender(t *testing.T) {
	// without a jar of ours, the response gives the changes to the one around
	d := &fakeDriver{sync: true}
	p := New(d, nil)
	t.Cleanup(func() {
		p.Close()
	})

	d.docErr = errors.New("page closed")
	_, err := send(t.Context(), p, Steps().Click("set sid=1; Path=/").Render(newRequest().CookieJar("a")))
	require.Error(t, err)
	d.docErr = nil

	d.hook = func(ctx context.Context, call string) error {
		if call == "captured" {
			return errors.New("page closed")
		}
		return nil
	}
	_, err = send(t.Context(), p, Render(newRequest().CookieJar("a")))
	require.Error(t, err)
	d.hook = nil

	// both failed, so sid=1 is still a change
	resp, err := send(t.Context(), p, Render(newRequest().CookieJar("a")))
	require.NoError(t, err)
	assert.Equal(t, []string{"sid=1; Path=/"}, resp.Header.Values("Set-Cookie"))
}

func TestCookieSyncPick(t *testing.T) {
	now := time.Now()
	later := now.Add(time.Hour)

	tests := []struct {
		name string
		// the agreed copy, nil for none
		base *http.Cookie
		a    *http.Cookie
		b    *http.Cookie
		want string
	}{
		{
			name: "the page changed b",
			base: &http.Cookie{
				Value: "1",
			},
			a: &http.Cookie{
				Value: "1",
			},
			b: &http.Cookie{
				Value: "2",
			},
			want: "2",
		},
		{
			name: "the page changed a",
			base: &http.Cookie{
				Value: "2",
			},
			a: &http.Cookie{
				Value: "1",
			},
			b: &http.Cookie{
				Value: "2",
			},
			want: "1",
		},
		{
			name: "the page changed both, b expires later",
			base: &http.Cookie{
				Value: "0",
			},
			a: &http.Cookie{
				Value:   "1",
				Expires: now,
			},
			b: &http.Cookie{
				Value:   "2",
				Expires: later,
			},
			want: "2",
		},
		{
			name: "a expires later",
			a: &http.Cookie{
				Value:   "1",
				Expires: later,
			},
			b: &http.Cookie{
				Value:       "2",
				Expires:     now,
				Partitioned: true,
			},
			want: "1",
		},
		{
			name: "a session one, the partitioned",
			a: &http.Cookie{
				Value: "1",
			},
			b: &http.Cookie{
				Value:       "2",
				Expires:     later,
				Partitioned: true,
			},
			want: "2",
		},
		{
			name: "a partitioned session one and a persistent one, the partitioned",
			a: &http.Cookie{
				Value:       "1",
				Partitioned: true,
			},
			b: &http.Cookie{
				Value:   "2",
				Expires: later,
			},
			want: "1",
		},
		{
			name: "the same expiry, the partitioned",
			a: &http.Cookie{
				Value:       "1",
				Expires:     now,
				Partitioned: true,
			},
			b: &http.Cookie{
				Value:   "2",
				Expires: now,
			},
			want: "1",
		},
		{
			name: "alike, the first",
			a: &http.Cookie{
				Value: "1",
			},
			b: &http.Cookie{
				Value: "2",
			},
			want: "1",
		},
	}
	for _, tt := range tests {
		k := cookieKey{
			domain: "example.com",
			path:   "/",
			name:   "sid",
		}

		s := newCookieSync()
		if tt.base != nil {
			s.cookies[k] = synced{
				browser: stampOf(tt.base),
			}
		}
		assert.Equal(t, tt.want, s.pick(k, tt.a, tt.b).Value, tt.name)
	}
}
