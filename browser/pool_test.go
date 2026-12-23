package browser

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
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
	// runs when a backend closes, to block it
	onClose func()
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
	// backends are shared, sync pages all use profile, kept between opens like a profile's dir
	shared  bool
	profile *fakeContext
	// an open came while an earlier backend wasn't closed
	overlap bool
	// Close fails with it, the browser didn't close cleanly
	closeErr error
}

func (d *fakeDriver) Open(ctx context.Context) (Backend, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	if err := d.openErr; err != nil {
		d.openErr = nil
		return nil, err
	}

	for _, b := range d.backends {
		if !b.closed.Load() {
			d.overlap = true
		}
	}

	// a browser that opens again has dropped its session cookies
	if d.profile != nil {
		d.profile.restart()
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
		if b.d.shared {
			if b.d.profile == nil {
				b.d.profile = &fakeContext{}
			}
			fc = b.d.profile
		}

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
	if b.d.onClose != nil {
		b.d.onClose()
	}

	// read it before closed is set, a test changes it right after
	err := b.d.closeErr
	b.closed.Store(true)
	return err
}

func (b *fakeBackend) Shared() bool {
	return b.d.shared
}

// waitClosed waits until all the browsers are closed, retired ones close in the background
func (d *fakeDriver) waitClosed(t *testing.T) {
	t.Helper()

	require.Eventually(t, func() bool {
		d.mu.Lock()
		defer d.mu.Unlock()

		for _, b := range d.backends {
			if !b.closed.Load() {
				return false
			}
		}
		return true
	}, time.Second, time.Millisecond)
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
	return p.call(ctx, "set_cookies "+u)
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

// restart drops the session cookies, like a browser that closes
func (fc *fakeContext) restart() {
	fc.mu.Lock()
	defer fc.mu.Unlock()

	fc.cookies = slices.DeleteFunc(fc.cookies, func(c *http.Cookie) bool {
		return c.Expires.IsZero()
	})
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

// fakeHost is u's host as Chrome has it for the tests' hosts, in punycode, an IPv6 one in brackets
func fakeHost(u *url.URL) string {
	if strings.HasPrefix(u.Host, "[") {
		return strings.TrimSuffix(u.Host, ":"+u.Port())
	}

	host, err := idna.Punycode.ToASCII(strings.ToLower(u.Hostname()))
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
	require.Eventually(t, d.backends[0].closed.Load, time.Second, time.Millisecond)
	assert.False(t, d.backends[1].closed.Load())

	require.NoError(t, p.Close())
	assert.True(t, d.backends[1].closed.Load())

	_, err := send(t.Context(), p, Render(newRequest()))
	assert.ErrorIs(t, err, errClosed)
	assert.True(t, core.IsPermanent(err))
}

// a retired browser closes in the background, Close waits for it
func TestRetireClosesInBackground(t *testing.T) {
	closing, unblock := make(chan struct{}), make(chan struct{})
	d := &fakeDriver{
		onClose: func() {
			close(closing)
			<-unblock
		},
	}
	p := New(d, &Options{RetireAfter: 1})

	sent := make(chan error)
	go func() {
		_, err := send(t.Context(), p, Render(newRequest()))
		sent <- err
	}()
	<-closing

	select {
	case err := <-sent:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("the render waited for its browser to close")
	}

	closed := make(chan error)
	go func() {
		closed <- p.Close()
	}()

	select {
	case <-closed:
		t.Fatal("Close returned before the retired browser closed")
	case <-time.After(50 * time.Millisecond):
	}

	close(unblock)
	require.NoError(t, <-closed)
	assert.True(t, d.backends[0].closed.Load())
}

// only one browser closes in the background, the next retired one closes in its render
func TestRetireClosesOneInBackground(t *testing.T) {
	closing, unblock := make(chan struct{}), make(chan struct{})
	var closes atomic.Int32
	d := &fakeDriver{
		onClose: func() {
			if closes.Add(1) == 1 {
				close(closing)
				<-unblock
			}
		},
	}
	p := New(d, &Options{RetireAfter: 1})

	sent := make(chan error)
	go func() {
		_, err := send(t.Context(), p, Render(newRequest()))
		sent <- err
	}()

	select {
	case err := <-sent:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("the render waited for its browser to close")
	}
	<-closing

	_, err := send(t.Context(), p, Render(newRequest()))
	require.NoError(t, err)
	assert.False(t, d.backends[0].closed.Load())
	assert.True(t, d.backends[1].closed.Load())

	close(unblock)
	require.NoError(t, p.Close())
	assert.True(t, d.backends[0].closed.Load())
}

// a browser that isn't shared opens while the retired one renders
func TestRetireAfterOverlaps(t *testing.T) {
	started, unblock := make(chan struct{}), make(chan struct{})
	d := &fakeDriver{
		hook: func(ctx context.Context, call string) error {
			if call == "wait_visible .busy" {
				close(started)
				<-unblock
			}
			return nil
		},
	}
	p := New(d, &Options{RetireAfter: 1})
	defer p.Close()

	first := make(chan error)
	go func() {
		_, err := send(t.Context(), p, Steps().WaitFor(".busy").Render(newRequest()))
		first <- err
	}()
	<-started

	_, err := send(t.Context(), p, Render(newRequest()))
	require.NoError(t, err)
	assert.True(t, d.overlap)

	close(unblock)
	require.NoError(t, <-first)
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

// after Close returned, the last page closes the browser before it returns
func TestCloseWhileRenderingCloses(t *testing.T) {
	started, unblock, shut := make(chan struct{}), make(chan struct{}), make(chan struct{})
	d := &fakeDriver{
		hook: func(ctx context.Context, call string) error {
			if call == "html" {
				close(started)
				<-unblock
			}
			return nil
		},
		onClose: func() {
			<-shut
		},
	}
	p := New(d, nil)

	done := make(chan error)
	go func() {
		_, err := send(t.Context(), p, Render(newRequest()))
		done <- err
	}()

	<-started
	require.NoError(t, p.Close())
	close(unblock)

	select {
	case <-done:
		t.Fatal("the page returned before its browser closed")
	case <-time.After(50 * time.Millisecond):
	}

	close(shut)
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

func TestShared(t *testing.T) {
	tests := []struct {
		name  string
		jar   string
		other string
	}{
		{
			name:  "a named jar",
			jar:   "a",
			other: "",
		},
		{
			name:  "the default jar",
			jar:   "",
			other: "a",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := &fakeDriver{shared: true}
			p := New(d, &Options{RetireAfter: 2})
			defer p.Close()

			render := func(jar string) error {
				_, err := send(t.Context(), p, Render(newRequest()).CookieJar(jar))
				return err
			}

			// no sessions, every page in the browser's own context
			require.NoError(t, render(tt.jar))
			require.NoError(t, render(tt.jar))
			for _, page := range d.pages {
				assert.Empty(t, page.opts.Session)
			}

			// the first render's jar binds it, also once it's reopened
			err := render(tt.other)
			assert.ErrorContains(t, err, fmt.Sprintf("renders for cookie jar %q", tt.jar))
			assert.True(t, core.IsPermanent(err))
			assert.Len(t, d.pages, 2)
			assert.Len(t, d.backends, 1)

			require.NoError(t, render(tt.jar))
			assert.Len(t, d.backends, 2)
			assert.Empty(t, d.ended)
		})
	}
}

func TestSharedRetireWaits(t *testing.T) {
	started, unblock := make(chan struct{}), make(chan struct{})
	d := &fakeDriver{
		shared: true,
		hook: func(ctx context.Context, call string) error {
			if call == "wait_visible .busy" {
				close(started)
				<-unblock
			}
			return nil
		},
	}
	p := New(d, &Options{RetireAfter: 1})
	defer p.Close()

	first := make(chan error)
	go func() {
		_, err := send(t.Context(), p, Steps().WaitFor(".busy").Render(newRequest()))
		first <- err
	}()
	<-started

	// the next one waits for the retired browser to close, they can't both hold the profile
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()

	_, err := send(ctx, p, Render(newRequest()))
	assert.ErrorIs(t, err, context.DeadlineExceeded)
	assert.Len(t, d.backends, 1)

	// another jar doesn't wait to be refused
	ctx, cancel = context.WithTimeout(t.Context(), time.Second)
	defer cancel()

	_, err = send(ctx, p, Render(newRequest()).CookieJar("a"))
	assert.ErrorContains(t, err, "renders for cookie jar")

	second := make(chan error)
	go func() {
		_, err := send(t.Context(), p, Render(newRequest()))
		second <- err
	}()

	close(unblock)
	require.NoError(t, <-first)
	require.NoError(t, <-second)
	assert.Len(t, d.backends, 2)
	assert.False(t, d.overlap)
}

// the page budget starts once the retired browser closed
func TestSharedWaitBudget(t *testing.T) {
	started, unblock := make(chan struct{}), make(chan struct{})
	d := &fakeDriver{
		shared: true,
		hook: func(ctx context.Context, call string) error {
			if call == "wait_visible .busy" {
				close(started)
				<-unblock
			}
			return nil
		},
	}
	p := New(d, &Options{
		RetireAfter: 1,
		PageTimeout: 100 * time.Millisecond,
	})
	defer p.Close()

	first := make(chan error)
	go func() {
		_, err := send(t.Context(), p, Steps().WaitFor(".busy").Render(newRequest()))
		first <- err
	}()
	<-started

	second := make(chan error)
	go func() {
		_, err := send(t.Context(), p, Render(newRequest()))
		second <- err
	}()

	time.Sleep(200 * time.Millisecond)
	close(unblock)
	<-first
	require.NoError(t, <-second)
}

func TestSharedCloseWhileWaiting(t *testing.T) {
	started, unblock := make(chan struct{}), make(chan struct{})
	d := &fakeDriver{
		shared: true,
		hook: func(ctx context.Context, call string) error {
			if call == "wait_visible .busy" {
				close(started)
				<-unblock
			}
			return nil
		},
	}
	p := New(d, &Options{RetireAfter: 1})

	first := make(chan error)
	go func() {
		_, err := send(t.Context(), p, Steps().WaitFor(".busy").Render(newRequest()))
		first <- err
	}()
	<-started

	second := make(chan error)
	go func() {
		_, err := send(t.Context(), p, Render(newRequest()))
		second <- err
	}()

	closed := make(chan error)
	go func() {
		closed <- p.Close()
	}()

	require.Eventually(t, func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()

		return p.closed
	}, time.Second, time.Millisecond)

	// a new one is refused at once, it doesn't wait for the retired browser
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()

	_, err := send(ctx, p, Render(newRequest()))
	assert.ErrorIs(t, err, errClosed)

	close(unblock)
	require.NoError(t, <-first)
	require.NoError(t, <-closed)

	err = <-second
	assert.ErrorIs(t, err, errClosed)
	assert.True(t, core.IsPermanent(err))
	assert.Len(t, d.backends, 1)
}

// Close returns once the browser a page still renders in closed, with its error
func TestSharedCloseWaits(t *testing.T) {
	for _, tt := range []struct {
		name        string
		retireAfter int
	}{
		{
			name: "open",
		},
		{
			name:        "retired",
			retireAfter: 1,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			started, unblock := make(chan struct{}), make(chan struct{})
			d := &fakeDriver{
				shared:   true,
				closeErr: errors.New("killed"),
				hook: func(ctx context.Context, call string) error {
					if call == "wait_visible .busy" {
						close(started)
						<-unblock
					}
					return nil
				},
			}
			p := New(d, &Options{RetireAfter: tt.retireAfter})

			first := make(chan error)
			go func() {
				_, err := send(t.Context(), p, Steps().WaitFor(".busy").Render(newRequest()))
				first <- err
			}()
			<-started

			closed := make(chan error)
			go func() {
				closed <- p.Close()
			}()

			select {
			case err := <-closed:
				t.Fatalf("Close returned %v while a page renders", err)
			case <-time.After(50 * time.Millisecond):
			}

			close(unblock)
			require.NoError(t, <-first)
			assert.ErrorContains(t, <-closed, "killed")
		})
	}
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

func TestCookieBridgeHosts(t *testing.T) {
	// a host only cookie's domain as Chrome has it, then as another browser might
	for _, tt := range []struct {
		url    string
		domain string
	}{
		{
			url:    "http://bücher.example/",
			domain: "xn--bcher-kva.example",
		},
		{
			url:    "http://[::1]:8080/",
			domain: "[::1]",
		},
		{
			url:    "http://www.example.com/",
			domain: "WWW.Example.com",
		},
	} {
		t.Run(tt.url+" "+tt.domain, func(t *testing.T) {
			d := &fakeDriver{
				cookies: []*http.Cookie{
					{
						Name:   "sid",
						Value:  "1",
						Domain: tt.domain,
						Path:   "/",
					},
				},
			}
			p := New(d, nil)
			defer p.Close()

			resp, err := send(t.Context(), middlewares.MultiCookieJar(p), Render(newRequest().Url(tt.url+"start")))
			require.NoError(t, err)
			assert.Equal(t, []string{"sid=1; Path=/"}, resp.Header.Values("Set-Cookie"))
		})
	}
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
	return d, middlewares.MultiCookieJar(syncSite(pool))
}

// newSharedPool is newSyncPool on a shared browser, behind a PersistentCookieJar that loads the cookies
// in saved, set on example.com in the run before
func newSharedPool(t *testing.T, opts *Options, saved ...string) (*fakeDriver, http.RoundTripper) {
	t.Helper()

	d := &fakeDriver{
		sync:   true,
		shared: true,
	}
	p := New(d, opts)
	t.Cleanup(func() {
		p.Close()
	})

	store := middlewares.NewFileCookieStore(t.TempDir())
	before := middlewares.PersistentCookieJar(store)(syncSite(nil))
	plain(t, before, "", "http://example.com/", saved...)
	require.NoError(t, before.(io.Closer).Close())

	rt := middlewares.PersistentCookieJar(store)(syncSite(p))
	t.Cleanup(func() {
		rt.(io.Closer).Close()
	})
	return d, rt
}

// syncSite sends a request to pool, one with plain in its query to a site that sets the cookies in its
// query's set
func syncSite(pool http.RoundTripper) http.RoundTripper {
	return middlewaremanager.MiddlewareFunc(func(req *http.Request) (*http.Response, error) {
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
	})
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

// navigateFar goes on to example.com/far
func navigateFar(ctx context.Context, p *Page) error {
	return p.Navigate("http://example.com/far")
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

func TestCookieSyncHosts(t *testing.T) {
	for _, u := range []string{
		"http://my_host.bücher.example/",
		"http://ab--cd.bücher.example/",
		"http://[::1]:8080/",
		"http://[::ffff:7f00:1]/",
	} {
		t.Run(u, func(t *testing.T) {
			d, rt := newSyncPool(t, nil, nil)

			plain(t, rt, "a", u, "sid=1; Path=/")

			resp, err := send(t.Context(), rt, Steps().Click("set p=1; Path=/").Render(newRequest().Url(u+"start").CookieJar("a")))
			require.NoError(t, err)
			assert.Len(t, d.pages[0].setCookies, 1)
			assert.Equal(t, []string{"p=1; Path=/"}, resp.Header.Values("Set-Cookie"))

			resp, err = send(t.Context(), rt, Render(newRequest().Url(u+"start").CookieJar("a")))
			require.NoError(t, err)
			assert.Empty(t, d.pages[1].setCookies, "agreed on")
			assert.Empty(t, resp.Header.Values("Set-Cookie"))
		})
	}
}

func TestKeyHost(t *testing.T) {
	// as Chrome 159 has them in a cookie's domain
	for raw, want := range map[string]string{
		"https://WWW.Example.COM:8443/x": "www.example.com",
		"http://bücher.example/":         "xn--bcher-kva.example",
		"http://ｂücher.example/":         "xn--bcher-kva.example",
		"http://faß.example/":            "xn--fa-hia.example",
		"http://My_Host.example/":        "my_host.example",
		"http://my_host.bücher.example/": "my_host.xn--bcher-kva.example",
		"http://ab--cd.bücher.example/":  "ab--cd.xn--bcher-kva.example",
		"http://-a.bücher.example/":      "-a.xn--bcher-kva.example",
		"http://127.0.0.1/":              "127.0.0.1",
		"http://[::1]:8080/":             "[::1]",
		"http://[0:0:0:0:0:0:0:1]/":      "[::1]",
		"http://[::FFFF:127.0.0.1]/":     "[::ffff:7f00:1]",
	} {
		u, err := url.Parse(raw)
		require.NoError(t, err)
		assert.Equal(t, want, keyHost(u), raw)
	}
}

func TestKeyOf(t *testing.T) {
	// another browser's forms of a cookie's domain key as Chrome's
	for domain, want := range map[string]string{
		".Example.COM":       ".example.com",
		".Bücher.example":    ".xn--bcher-kva.example",
		"Bücher.example":     "xn--bcher-kva.example",
		"::1":                "[::1]",
		"[0:0:0:0:0:0:0:1]":  "[::1]",
		"::ffff:127.0.0.1":   "[::ffff:7f00:1]",
		"[::ffff:127.0.0.1]": "[::ffff:7f00:1]",
	} {
		k := keyOf("example.com", &http.Cookie{
			Name:   "sid",
			Domain: domain,
		})
		assert.Equal(t, want, k.domain, domain)

		_, err := url.Parse(k.url())
		assert.NoError(t, err, domain)
	}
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
		if strings.HasPrefix(call, "set_cookies") {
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

func TestSharedContextWins(t *testing.T) {
	// the run before saved sid, dom, pref and lang
	expires := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	d, rt := newSharedPool(t, nil,
		"sid=jar; Path=/",
		"dom=jar; Domain=example.com; Path=/",
		"pref=a; Path=/",
		"lang=en; Path=/; Expires="+expires.Format(http.TimeFormat),
	)
	d.profile = &fakeContext{}

	u, err := url.Parse("http://example.com/")
	require.NoError(t, err)

	// logged in by hand in the profile since, it has a newer sid and dom, no pref, lang with the jar's value
	// and a token. A profile keeps only persistent cookies, a browser drops the others when it closes.
	for _, c := range []*http.Cookie{
		{
			Name:    "sid",
			Value:   "profile",
			Path:    "/",
			Expires: expires,
		},
		{
			Name:    "dom",
			Value:   "profile",
			Domain:  "example.com",
			Path:    "/",
			Expires: expires,
		},
		{
			Name:    "lang",
			Value:   "en",
			Path:    "/",
			Expires: expires.Add(time.Hour),
		},
		{
			Name:    "token",
			Value:   "profile",
			Path:    "/",
			Expires: expires,
		},
	} {
		d.profile.set(u, c, false)
	}

	// the jar got token in this run, it's newer
	plain(t, rt, "", "http://example.com/", "token=run; Path=/")

	// pref and token go in, the page gives the jar the profile's sid and dom, lang is agreed on as it is
	resp, err := send(t.Context(), rt, Render(newRequest()))
	require.NoError(t, err)

	var set []string
	for _, c := range d.pages[0].setCookies {
		set = append(set, c.Name)
	}
	assert.ElementsMatch(t, []string{"pref", "token"}, set)
	assert.Equal(t, "run", d.profile.value("token"))

	var got []string
	for _, c := range resp.Cookies() {
		got = append(got, c.Name+"="+c.Value)
	}
	assert.ElementsMatch(t, []string{"sid=profile", "dom=profile"}, got)
	assert.ElementsMatch(t, []string{"sid=profile", "dom=profile", "pref=a", "lang=en", "token=run"}, strings.Split(plain(t, rt, "", "http://example.com/"), "; "))

	// one agreed on as the profile had it goes once the jar drops it
	plain(t, rt, "", "http://example.com/", "lang=; Path=/; Max-Age=0")
	_, err = send(t.Context(), rt, Render(newRequest()))
	require.NoError(t, err)
	assert.Empty(t, d.profile.value("lang"))

	// once synced a plain request's change goes in
	plain(t, rt, "", "http://example.com/", "sid=new; Path=/")
	_, err = send(t.Context(), rt, Render(newRequest()))
	require.NoError(t, err)
	assert.Equal(t, "new", d.profile.value("sid"))
}

// a render that fails before the jar gets the profile's copy and an unclean close don't put the jar's in
func TestSharedContextWinsUnclean(t *testing.T) {
	later := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	d, rt := newSharedPool(t, &Options{RetireAfter: 1}, "sid=jar; Path=/; Expires="+later.Format(http.TimeFormat))
	d.profile = &fakeContext{}
	d.closeErr = errors.New("killed")
	d.hook = func(ctx context.Context, call string) error {
		if call == "wait_visible .busy" {
			return errors.New("failed")
		}
		return nil
	}

	u, err := url.Parse("http://example.com/")
	require.NoError(t, err)

	d.profile.set(u, &http.Cookie{
		Name:    "sid",
		Value:   "profile",
		Path:    "/",
		Expires: later,
	}, false)

	_, err = send(t.Context(), rt, Steps().WaitFor(".busy").Render(newRequest()))
	require.ErrorContains(t, err, "failed")

	resp, err := send(t.Context(), rt, Render(newRequest()))
	require.NoError(t, err)
	assert.Len(t, d.backends, 2)
	assert.Equal(t, "profile", d.profile.value("sid"))
	require.Len(t, resp.Cookies(), 1)
	assert.Equal(t, "profile", resp.Cookies()[0].Value)
	assert.Equal(t, "sid=profile", plain(t, rt, "", "http://example.com/"))
}

// the request's own cookie isn't the jar's, it goes in over the profile's though the jar saved it too
func TestSharedContextWinsOwn(t *testing.T) {
	d, rt := newSharedPool(t, nil, "own=1; Path=/")
	d.profile = &fakeContext{}

	u, err := url.Parse("http://example.com/")
	require.NoError(t, err)

	d.profile.set(u, &http.Cookie{
		Name:    "own",
		Value:   "profile",
		Path:    "/",
		Expires: time.Now().Add(time.Hour),
	}, false)

	_, err = send(t.Context(), rt, Render(newRequest().SetHeader("Cookie", "own=1")))
	require.NoError(t, err)
	assert.Equal(t, "1", d.profile.value("own"))
}

// the request's own cookie goes in though the jar dropped the one it loaded
func TestSharedLoadedDroppedOwn(t *testing.T) {
	d, rt := newSharedPool(t, nil, "own=1; Path=/")
	plain(t, rt, "", "http://example.com/", "own=; Path=/; Max-Age=0")

	_, err := send(t.Context(), rt, Render(newRequest().SetHeader("Cookie", "own=2")))
	require.NoError(t, err)
	assert.Equal(t, "2", d.profile.value("own"))
}

// the jar's changes in this run win over the profile's, a delete too
func TestSharedLoadedDropped(t *testing.T) {
	later := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	expires := later.Format(http.TimeFormat)
	d, rt := newSharedPool(t, &Options{RetireAfter: 1},
		"sid=1; Path=/; Expires="+expires,
		"pref=a; Path=/; Expires="+expires,
	)
	d.profile = &fakeContext{}

	u, err := url.Parse("http://example.com/")
	require.NoError(t, err)

	// the profile has them as they were saved
	for _, c := range []*http.Cookie{
		{
			Name:    "sid",
			Value:   "1",
			Path:    "/",
			Expires: later,
		},
		{
			Name:    "pref",
			Value:   "a",
			Path:    "/",
			Expires: later,
		},
	} {
		d.profile.set(u, c, false)
	}

	// logged out in this run, and pref is kept longer
	plain(t, rt, "", "http://example.com/",
		"sid=; Path=/; Max-Age=0",
		"pref=a; Path=/; Expires="+later.Add(time.Hour).Format(http.TimeFormat),
	)

	// sid goes from the profile and the page doesn't give it back, pref goes in
	resp, err := send(t.Context(), rt, Render(newRequest()))
	require.NoError(t, err)
	assert.Empty(t, resp.Header.Values("Set-Cookie"))

	var set, deleted []string
	for _, c := range d.pages[0].setCookies {
		if c.MaxAge < 0 {
			deleted = append(deleted, c.Name)
			continue
		}
		set = append(set, c.Name)
	}
	assert.Equal(t, []string{"pref"}, set)
	assert.Equal(t, []string{"sid"}, deleted)
	assert.Empty(t, d.profile.value("sid"))
	assert.Equal(t, "pref=a", plain(t, rt, "", "http://example.com/"))

	// after a clean close pref doesn't go in again. The profile saved sid's delete, so it's forgotten
	// and sid, which the jar loaded, is deleted once more.
	_, err = send(t.Context(), rt, Render(newRequest()))
	require.NoError(t, err)
	assert.Len(t, d.backends, 2)
	require.Len(t, d.pages[1].setCookies, 1)
	assert.Equal(t, "sid", d.pages[1].setCookies[0].Name)
	assert.Negative(t, d.pages[1].setCookies[0].MaxAge)
	assert.Empty(t, d.profile.value("sid"))
}

func TestSharedRestart(t *testing.T) {
	d, rt := newSyncPool(t, &Options{RetireAfter: 1}, nil)
	d.shared = true

	u, err := url.Parse("http://example.com/")
	require.NoError(t, err)

	later := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	expires := later.Format(http.TimeFormat)
	plain(t, rt, "", "http://example.com/",
		"sid=1; Path=/",
		"keep=1; Path=/; Expires="+expires,
		"pref=1; Path=/; Expires="+expires,
		"gone=1; Path=/; Expires="+expires,
		"far=1; Path=/far",
	)

	_, err = send(t.Context(), rt, Render(newRequest().Url("http://example.com/far")))
	require.NoError(t, err)
	assert.Len(t, d.pages[0].setCookies, 5)

	// a plain request changes pref and drops gone, a render that failed changed keep
	plain(t, rt, "", "http://example.com/",
		"pref=2; Path=/; Expires="+expires,
		"gone=; Path=/; Max-Age=0",
	)
	d.profile.set(u, &http.Cookie{
		Name:    "keep",
		Value:   "2",
		Path:    "/",
		Expires: later,
	}, false)

	// the next one dropped sid and far, the jar puts sid back, the jar gets keep. A page that doesn't
	// have far didn't delete it.
	resp, err := send(t.Context(), rt, Render(newRequest()))
	require.NoError(t, err)
	assert.Len(t, d.backends, 2)
	require.Len(t, resp.Cookies(), 1)
	assert.Equal(t, "keep", resp.Cookies()[0].Name)
	assert.Equal(t, "2", resp.Cookies()[0].Value)

	var set, deleted []string
	for _, c := range d.pages[1].setCookies {
		if c.MaxAge < 0 {
			deleted = append(deleted, c.Name)
			continue
		}
		set = append(set, c.Name)
	}
	assert.ElementsMatch(t, []string{"sid", "pref"}, set)
	assert.Equal(t, []string{"gone"}, deleted)

	assert.Equal(t, "2", d.profile.value("pref"))
	assert.Empty(t, d.profile.value("gone"))
	assert.ElementsMatch(t, []string{"sid=1", "keep=2", "pref=2"}, strings.Split(plain(t, rt, "", "http://example.com/"), "; "))
	assert.Contains(t, plain(t, rt, "", "http://example.com/far"), "far=1")

	// agreed on again, a page that changes nothing gives nothing
	resp, err = send(t.Context(), rt, Render(newRequest()))
	require.NoError(t, err)
	assert.Empty(t, resp.Header.Values("Set-Cookie"))
}

func TestSharedRestartUnclean(t *testing.T) {
	// pref is from the run before
	later := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	expires := later.Format(http.TimeFormat)
	d, rt := newSharedPool(t, &Options{RetireAfter: 1}, "pref=1; Path=/; Expires="+expires)
	d.closeErr = errors.New("killed")

	plain(t, rt, "", "http://example.com/",
		"sid=1; Path=/",
		"keep=1; Path=/; Expires="+expires,
		"far=1; Path=/far; Expires="+expires,
		"farsid=1; Path=/far",
	)

	_, err := send(t.Context(), rt, Render(newRequest().Url("http://example.com/far")))
	require.NoError(t, err)
	assert.Len(t, d.pages[0].setCookies, 5)

	// it was killed before it saved the last ones, it lost keep and has an older pref and far
	u, err := url.Parse("http://example.com/")
	require.NoError(t, err)

	d.profile.del("keep")
	for _, c := range []*http.Cookie{
		{
			Name:    "pref",
			Value:   "0",
			Path:    "/",
			Expires: later,
		},
		{
			Name:    "far",
			Value:   "0",
			Path:    "/far",
			Expires: later,
		},
	} {
		d.profile.set(u, c, false)
	}

	// a plain request changed pref since
	plain(t, rt, "", "http://example.com/", "pref=2; Path=/; Expires="+expires)

	// the jar's all go in again before the page, which ends up on /far. This one closes cleanly.
	d.waitClosed(t)
	d.closeErr = nil
	resp, err := send(t.Context(), rt, Steps().Run(navigateFar).Render(newRequest()))
	require.NoError(t, err)
	assert.Empty(t, resp.Header.Values("Set-Cookie"))

	var set []string
	for _, c := range d.pages[1].setCookies {
		set = append(set, c.Name)
	}
	assert.ElementsMatch(t, []string{"sid", "keep", "pref", "far", "farsid"}, set)
	assert.Equal(t, "1", d.profile.value("keep"))
	assert.Equal(t, "2", d.profile.value("pref"))
	assert.Equal(t, "1", d.profile.value("far"))
	assert.Equal(t, "1", d.profile.value("farsid"))
	assert.Contains(t, plain(t, rt, "", "http://example.com/far"), "far=1")

	// not made Secure, plain http pages still get it
	far, err := url.Parse("http://example.com/far")
	require.NoError(t, err)

	var sent []string
	for _, c := range d.profile.sent(far) {
		sent = append(sent, c.Name)
	}
	assert.Contains(t, sent, "far")

	// they went in once, the session cookie goes in again after a clean close too
	_, err = send(t.Context(), rt, Render(newRequest()))
	require.NoError(t, err)
	require.Len(t, d.pages[2].setCookies, 1)
	assert.Equal(t, "sid", d.pages[2].setCookies[0].Name)
}

// a killed browser may have kept the cookies deleted last, they go again
func TestSharedDeletedUnclean(t *testing.T) {
	later := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	expires := later.Format(http.TimeFormat)
	d, rt := newSharedPool(t, &Options{RetireAfter: 1}, "sid=1; Path=/; Expires="+expires)
	d.profile = &fakeContext{}
	d.closeErr = errors.New("killed")

	u, err := url.Parse("http://example.com/")
	require.NoError(t, err)

	old := []*http.Cookie{
		{
			Name:    "sid",
			Value:   "1",
			Path:    "/",
			Expires: later,
		},
		{
			Name:    "x",
			Value:   "1",
			Path:    "/",
			Expires: later,
		},
	}
	d.profile.set(u, old[0], false)

	// a plain request logs out and sets x, the page deletes x
	plain(t, rt, "", "http://example.com/",
		"sid=; Path=/; Max-Age=0",
		"x=1; Path=/; Expires="+expires,
	)
	_, err = send(t.Context(), rt, Steps().Click("del x").Render(newRequest()))
	require.NoError(t, err)
	assert.Empty(t, d.profile.value("sid"))
	assert.Empty(t, d.profile.value("x"))
	assert.Empty(t, plain(t, rt, "", "http://example.com/"))

	// it was killed before it saved the deletes
	for _, c := range old {
		d.profile.set(u, c, false)
	}

	resp, err := send(t.Context(), rt, Render(newRequest()))
	require.NoError(t, err)
	assert.Len(t, d.backends, 2)
	assert.Empty(t, resp.Header.Values("Set-Cookie"))
	assert.Empty(t, d.profile.value("sid"))
	assert.Empty(t, d.profile.value("x"))
	assert.Empty(t, plain(t, rt, "", "http://example.com/"))
}

// one the browser refuses to take again after an unclean close stays in the jar, the copy the profile
// has doesn't go there
func TestSharedRestartUncleanRefused(t *testing.T) {
	for _, kept := range []string{"", "1"} {
		t.Run("profile has "+cmp.Or(kept, "none"), func(t *testing.T) {
			d, rt := newSharedPool(t, &Options{RetireAfter: 1})
			d.closeErr = errors.New("killed")

			later := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
			expires := later.Format(http.TimeFormat)
			plain(t, rt, "", "http://example.com/", "ref=1; Path=/; Expires="+expires)

			_, err := send(t.Context(), rt, Render(newRequest()))
			require.NoError(t, err)
			assert.Equal(t, "1", d.profile.value("ref"))

			// killed, the jar got one the browser refuses since. This one closes cleanly.
			d.profile.del("ref")
			if kept != "" {
				u, err := url.Parse("http://example.com/")
				require.NoError(t, err)

				d.profile.set(u, &http.Cookie{
					Name:    "ref",
					Value:   kept,
					Path:    "/",
					Expires: later,
				}, false)
			}
			d.waitClosed(t)
			d.closeErr = nil
			plain(t, rt, "", "http://example.com/", "ref=refused; Path=/; Expires="+expires)

			resp, err := send(t.Context(), rt, Render(newRequest()))
			require.NoError(t, err)
			assert.Empty(t, resp.Header.Values("Set-Cookie"))
			assert.Equal(t, kept, d.profile.value("ref"))
			assert.Equal(t, "ref=refused", plain(t, rt, "", "http://example.com/"))

			// the jar's goes in again when it's sent
			_, err = send(t.Context(), rt, Render(newRequest()))
			require.NoError(t, err)
			require.Len(t, d.pages[2].setCookies, 1)
			assert.Equal(t, "ref", d.pages[2].setCookies[0].Name)
			assert.Equal(t, "ref=refused", plain(t, rt, "", "http://example.com/"))
		})
	}
}

// a restore that fails is tried again at the next render
func TestSharedRestartUncleanRetry(t *testing.T) {
	for _, failing := range []string{"set_cookies http://example.com/far", "cookies_for"} {
		t.Run(failing, func(t *testing.T) {
			d, rt := newSharedPool(t, &Options{RetireAfter: 1})
			d.closeErr = errors.New("killed")

			expires := time.Now().Add(time.Hour).UTC().Format(http.TimeFormat)
			plain(t, rt, "", "http://example.com/far", "far=1; Path=/far; Expires="+expires)

			_, err := send(t.Context(), rt, Render(newRequest().Url("http://example.com/far")))
			require.NoError(t, err)

			// killed before it saved far, the next one fails to restore it and closes cleanly
			d.profile.del("far")
			d.waitClosed(t)
			d.closeErr = nil
			var failed atomic.Bool
			d.hook = func(ctx context.Context, call string) error {
				if strings.HasPrefix(call, failing) && !failed.Swap(true) {
					return errors.New("failed")
				}
				return nil
			}

			_, err = send(t.Context(), rt, Render(newRequest()))
			require.ErrorContains(t, err, "failed")
			d.profile.del("far")

			_, err = send(t.Context(), rt, Render(newRequest()))
			require.NoError(t, err)
			assert.Equal(t, "1", d.profile.value("far"))
		})
	}
}

// a restore the browser won't ever take doesn't fail the render, the jar's goes in when it's sent
func TestSharedRestartUncleanPermanent(t *testing.T) {
	d, rt := newSharedPool(t, &Options{RetireAfter: 1})
	d.closeErr = errors.New("killed")

	expires := time.Now().Add(time.Hour).UTC().Format(http.TimeFormat)
	plain(t, rt, "", "http://example.com/", "sid=1; Path=/; Expires="+expires)
	plain(t, rt, "", "http://example.com/far", "far=1; Path=/far; Expires="+expires)

	_, err := send(t.Context(), rt, Render(newRequest().Url("http://example.com/far")))
	require.NoError(t, err)

	// killed before it saved sid, the browser won't take far's URL. This one closes cleanly.
	d.profile.del("sid")
	d.waitClosed(t)
	d.closeErr = nil
	d.hook = func(ctx context.Context, call string) error {
		if call == "set_cookies http://example.com/far" || strings.Contains(call, "https://example.com/far") {
			return core.Permanent(errors.New("failed"))
		}
		return nil
	}

	_, err = send(t.Context(), rt, Render(newRequest()))
	require.NoError(t, err)
	assert.Equal(t, "1", d.profile.value("sid"))

	// sid is agreed on, far isn't
	_, err = send(t.Context(), rt, Render(newRequest()))
	require.NoError(t, err)
	assert.Empty(t, d.pages[2].setCookies)

	_, err = send(t.Context(), rt, Render(newRequest().Url("http://example.com/far")))
	require.ErrorContains(t, err, "failed")
}

// a lookup the browser won't ever take doesn't fail the render
func TestSharedRestartUncleanLookup(t *testing.T) {
	d, rt := newSharedPool(t, &Options{RetireAfter: 1})
	d.closeErr = errors.New("killed")

	expires := time.Now().Add(time.Hour).UTC().Format(http.TimeFormat)
	plain(t, rt, "", "http://example.com/far", "far=1; Path=/far; Expires="+expires)

	_, err := send(t.Context(), rt, Render(newRequest().Url("http://example.com/far")))
	require.NoError(t, err)

	d.profile.del("far")
	var failed atomic.Bool
	d.hook = func(ctx context.Context, call string) error {
		if strings.HasPrefix(call, "cookies_for") && !failed.Swap(true) {
			return core.Permanent(errors.New("failed"))
		}
		return nil
	}

	_, err = send(t.Context(), rt, Render(newRequest()))
	require.NoError(t, err)
	assert.Equal(t, "1", d.profile.value("far"))
	assert.Equal(t, "far=1", plain(t, rt, "", "http://example.com/far"))
}

// a render without the jar after an unclean close leaves restore to one with it
func TestSharedRestartUncleanJarless(t *testing.T) {
	d := &fakeDriver{
		sync:     true,
		shared:   true,
		closeErr: errors.New("killed"),
	}
	p := New(d, &Options{RetireAfter: 1})
	t.Cleanup(func() {
		p.Close()
	})

	rt := middlewares.PersistentCookieJar(middlewares.NewFileCookieStore(t.TempDir()))(syncSite(p))
	t.Cleanup(func() {
		rt.(io.Closer).Close()
	})

	expires := time.Now().Add(time.Hour).UTC().Format(http.TimeFormat)
	plain(t, rt, "", "http://example.com/", "keep=1; Path=/; Expires="+expires)
	plain(t, rt, "", "http://example.com/far", "far=1; Path=/far; Expires="+expires)

	_, err := send(t.Context(), rt, Render(newRequest().Url("http://example.com/far")))
	require.NoError(t, err)

	// killed before it saved far. The render without the jar fails before it reads the cookies, and closes
	// cleanly.
	d.profile.del("far")
	d.waitClosed(t)
	d.closeErr = nil
	d.hook = func(ctx context.Context, call string) error {
		if call == "wait_visible .busy" {
			return errors.New("failed")
		}
		return nil
	}

	_, err = send(t.Context(), syncSite(p), Steps().WaitFor(".busy").Render(newRequest()))
	require.ErrorContains(t, err, "failed")
	assert.Equal(t, "1", d.profile.value("keep"))

	_, err = send(t.Context(), rt, Render(newRequest()))
	require.NoError(t, err)
	assert.Equal(t, "1", d.profile.value("keep"))
	assert.Equal(t, "1", d.profile.value("far"))
}

// a request's own cookie the profile lost in an unclean close goes in again when it's sent
func TestSharedRestartUncleanOwn(t *testing.T) {
	d, rt := newSharedPool(t, &Options{RetireAfter: 1})
	d.closeErr = errors.New("killed")

	_, err := send(t.Context(), rt, Render(newRequest().SetHeader("Cookie", "own=1")))
	require.NoError(t, err)
	assert.Equal(t, "1", d.profile.value("own"))

	d.profile.del("own")
	_, err = send(t.Context(), rt, Render(newRequest().SetHeader("Cookie", "own=1")))
	require.NoError(t, err)
	assert.Equal(t, "1", d.profile.value("own"))
}

// a cookie held for the profile's copy that an unclean close lost is the jar's again
func TestSharedContextWinsLost(t *testing.T) {
	later := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	d, rt := newSharedPool(t, &Options{RetireAfter: 1}, "sid=jar; Path=/; Expires="+later.Format(http.TimeFormat))
	d.profile = &fakeContext{}
	d.closeErr = errors.New("killed")
	d.hook = func(ctx context.Context, call string) error {
		if call == "wait_visible .busy" {
			return errors.New("failed")
		}
		return nil
	}

	u, err := url.Parse("http://example.com/")
	require.NoError(t, err)

	d.profile.set(u, &http.Cookie{
		Name:    "sid",
		Value:   "profile",
		Path:    "/",
		Expires: later,
	}, false)

	_, err = send(t.Context(), rt, Steps().WaitFor(".busy").Render(newRequest()))
	require.ErrorContains(t, err, "failed")

	d.profile.del("sid")
	resp, err := send(t.Context(), rt, Render(newRequest()))
	require.NoError(t, err)
	assert.Empty(t, resp.Header.Values("Set-Cookie"))
	assert.Equal(t, "jar", d.profile.value("sid"))
	assert.Equal(t, "sid=jar", plain(t, rt, "", "http://example.com/"))
}

// a clean close saved the deletes, an unclean one or a clean one before restore ran may have lost them
func TestCookieSyncRestartDeleted(t *testing.T) {
	k := cookieKey{
		domain: "example.com",
		path:   "/",
		name:   "sid",
	}

	tests := []struct {
		name   string
		closes []bool
		kept   bool
	}{
		{
			name: "clean",
			closes: []bool{
				true,
			},
		},
		{
			name: "unclean",
			closes: []bool{
				false,
			},
			kept: true,
		},
		{
			name: "clean before restore ran",
			closes: []bool{
				false,
				true,
			},
			kept: true,
		},
	}
	for _, tt := range tests {
		s := newCookieSync()
		s.shared = true
		s.gone(k)

		for _, clean := range tt.closes {
			s.restart(clean)
		}
		assert.Equal(t, tt.kept, s.deleted[k], tt.name)
		assert.Equal(t, tt.kept, s.unclean, tt.name)
	}
}

// without a jar the response gives the cookies, a page's delete after an unclean close still shows
func TestSharedRestartUncleanNoJar(t *testing.T) {
	d := &fakeDriver{
		sync:     true,
		shared:   true,
		closeErr: errors.New("killed"),
	}
	p := New(d, &Options{RetireAfter: 1})
	defer p.Close()

	expires := time.Now().Add(time.Hour).UTC().Format(http.TimeFormat)
	resp, err := send(t.Context(), p, Steps().Click("set x=1; Path=/; Expires="+expires).Render(newRequest()))
	require.NoError(t, err)
	require.Len(t, resp.Cookies(), 1)
	assert.Equal(t, "1", resp.Cookies()[0].Value)

	resp, err = send(t.Context(), p, Steps().Click("del x").Render(newRequest()))
	require.NoError(t, err)
	require.Len(t, resp.Cookies(), 1)
	assert.Equal(t, "x", resp.Cookies()[0].Name)
	assert.Negative(t, resp.Cookies()[0].MaxAge)
}

func TestSharedContextWinsRedirect(t *testing.T) {
	d, rt := newSharedPool(t, nil, "sid=jar; Path=/start")
	d.profile = &fakeContext{}

	u, err := url.Parse("http://example.com/start")
	require.NoError(t, err)

	d.profile.set(u, &http.Cookie{
		Name:    "sid",
		Value:   "profile",
		Path:    "/start",
		Expires: time.Now().Add(time.Hour),
	}, false)

	// the page ends up on /final, which doesn't send sid, the jar gets the profile's still
	resp, err := send(t.Context(), rt, Render(newRequest().Url("http://example.com/start")))
	require.NoError(t, err)
	assert.Empty(t, d.pages[0].setCookies)
	require.Len(t, resp.Cookies(), 1)
	assert.Equal(t, "profile", resp.Cookies()[0].Value)
	assert.Equal(t, "sid=profile", plain(t, rt, "", "http://example.com/start"))
}

// the copy a page makes wins over the profile's older one, though that one expires later
func TestSharedNewCopy(t *testing.T) {
	d, rt := newSyncPool(t, nil, nil)
	d.shared = true
	d.profile = &fakeContext{}

	u, err := url.Parse("https://example.com/")
	require.NoError(t, err)

	now := time.Now().UTC().Truncate(time.Second)
	d.profile.set(u, &http.Cookie{
		Name:    "sid",
		Value:   "old",
		Path:    "/",
		Secure:  true,
		Expires: now.Add(365 * 24 * time.Hour),
	}, false)

	// the page sets a partitioned one for an hour, the profile has two copies then
	set := "set sid=new; Path=/; Secure; Partitioned; Expires=" + now.Add(time.Hour).Format(http.TimeFormat)
	resp, err := send(t.Context(), rt, Steps().Click(set).Render(newRequest().Url("https://example.com/start")))
	require.NoError(t, err)
	require.Len(t, resp.Cookies(), 1)
	assert.Equal(t, "new", resp.Cookies()[0].Value)

	cookies := d.profile.sent(u)
	require.Len(t, cookies, 1)
	assert.Equal(t, "new", cookies[0].Value)
	assert.Equal(t, "sid=new", plain(t, rt, "", "https://example.com/"))
}

func TestSharedSecondCopy(t *testing.T) {
	d, rt := newSyncPool(t, nil, nil)
	d.shared = true
	d.profile = &fakeContext{}

	u, err := url.Parse("https://example.com/")
	require.NoError(t, err)

	// the profile has two copies, the fake lists the partitioned one first, the other expires later
	now := time.Now().Truncate(time.Second)
	d.profile.set(u, &http.Cookie{
		Name:        "sid",
		Value:       "old",
		Path:        "/",
		Secure:      true,
		Expires:     now.Add(time.Hour),
		Partitioned: true,
	}, false)
	d.profile.set(u, &http.Cookie{
		Name:    "sid",
		Value:   "new",
		Path:    "/",
		Secure:  true,
		Expires: now.Add(2 * time.Hour),
	}, false)

	resp, err := send(t.Context(), rt, Render(newRequest().Url("https://example.com/start")))
	require.NoError(t, err)
	require.Len(t, resp.Cookies(), 1)
	assert.Equal(t, "new", resp.Cookies()[0].Value)

	cookies := d.profile.sent(u)
	require.Len(t, cookies, 1)
	assert.Equal(t, "new", cookies[0].Value)
}

func TestCookieSyncPick(t *testing.T) {
	now := time.Now()
	later := now.Add(time.Hour)

	tests := []struct {
		name string
		// the agreed copy, nil for none
		base *http.Cookie
		// the copies before the page
		had  []*http.Cookie
		a    *http.Cookie
		b    *http.Cookie
		want string
	}{
		{
			name: "b is the page's, a expires later",
			had: []*http.Cookie{
				{
					Value:   "1",
					Expires: later,
				},
			},
			a: &http.Cookie{
				Value:   "1",
				Expires: later,
			},
			b: &http.Cookie{
				Value:       "2",
				Expires:     now,
				Partitioned: true,
			},
			want: "2",
		},
		{
			name: "a is the page's",
			had: []*http.Cookie{
				{
					Value:   "2",
					Expires: later,
				},
			},
			a: &http.Cookie{
				Value:   "1",
				Expires: now,
			},
			b: &http.Cookie{
				Value:   "2",
				Expires: later,
			},
			want: "1",
		},
		{
			name: "both were there, b expires later",
			had: []*http.Cookie{
				{
					Value:   "1",
					Expires: now,
				},
				{
					Value:   "2",
					Expires: later,
				},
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
			name: "the page changed a, the agreed copy counts before had",
			base: &http.Cookie{
				Value: "2",
			},
			had: []*http.Cookie{
				{
					Value: "1",
				},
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

		var had []stamp
		for _, c := range tt.had {
			had = append(had, stampOf(c))
		}
		assert.Equal(t, tt.want, s.pick(k, tt.a, tt.b, had).Value, tt.name)
	}
}
