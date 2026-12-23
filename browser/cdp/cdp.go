// Package cdp is a goscrapy browser driver that drives Chrome over the DevTools protocol with chromedp.
//
// Import it and bind a browser to a name:
//
//	import _ "github.com/tech-engine/goscrapy/browser/cdp"
//
//	DOWNLOADER_BROWSER=cdp://local
//	DOWNLOADER_BROWSER=cdp://local?headless=false&exec_path=/usr/bin/chromium
//	DOWNLOADER_BROWSER=cdp://local?user_data_dir=/profiles/acc1&proxy=http://host:8080
//	DOWNLOADER_BROWSER=cdp+ws://127.0.0.1:9222
//	DOWNLOADER_BROWSER=cdp+wss://host/path?token=XXX
//
// cdp://local launches Chrome, or Edge on Windows when Chrome isn't installed. sandbox=false turns
// Chrome's sandbox off, which it can't start as root, e.g. in a container. cdp+ws and cdp+wss
// connect to a running browser, with the query the browser package doesn't use.
//
// user_data_dir keeps Chrome's profile there between runs, its cookies, local storage and the rest,
// profile picks one inside it, Default when unset. Pages then render in the profile, not in contexts
// of their own, see browser.SharedBackend. Chrome doesn't debug its default dir, so it's a dir of its
// own. proxy is the browser's proxy, url-encoded, it may have user:pass. Pages without req.Proxy use
// it, a shared browser's can't use another.
package cdp

import (
	"cmp"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"net/netip"
	"net/url"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	protocol "github.com/chromedp/cdproto"
	cdproto "github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/fetch"
	"github.com/chromedp/cdproto/network"
	cdppage "github.com/chromedp/cdproto/page"
	"github.com/chromedp/cdproto/storage"
	"github.com/chromedp/cdproto/target"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
	"github.com/chromedp/chromedp/remote"
	"github.com/tech-engine/goscrapy/browser"
	"github.com/tech-engine/goscrapy/pkg/core"
	"golang.org/x/net/idna"
)

func init() {
	browser.Register("cdp", newLocal)
	browser.Register("cdp+ws", newRemote)
	browser.Register("cdp+wss", newRemote)
}

var resourceTypes = map[string]network.ResourceType{
	"image":      network.ResourceTypeImage,
	"media":      network.ResourceTypeMedia,
	"font":       network.ResourceTypeFont,
	"stylesheet": network.ResourceTypeStylesheet,
}

// Chrome fails these whatever their case, as fetch does
var forbiddenMethods = []string{"CONNECT", "TRACE", "TRACK"}

// the proxy schemes Chrome takes
var proxySchemes = []string{"http", "https", "socks4", "socks5"}

// Fetch takes ? as any one character and \ as an escape, a glob only *
var globEscaper = strings.NewReplacer(`\`, `\\`, `?`, `\?`)

// how long Close waits for Chrome to close and write its profile before it kills it
const closeTimeout = 10 * time.Second

type driver struct {
	// a remote browser's address, empty for a local one
	addr string
	opts []chromedp.ExecAllocatorOption
	// the browser's proxy, it may hold user:pass
	proxy string
	// pages render in the browser's own context, a user data dir's
	shared bool
}

func newLocal(dsn *url.URL) (browser.Driver, error) {
	if dsn.Host != "local" || dsn.User != nil || dsn.Path != "" {
		return nil, errors.New("cdp: a local browser is cdp://local, options go in the query")
	}

	query, err := url.ParseQuery(dsn.RawQuery)
	if err != nil {
		return nil, fmt.Errorf("cdp: %w", err)
	}

	d := &driver{opts: slices.Clone(chromedp.DefaultExecAllocatorOptions[:])}
	// Chrome's built-in background extensions add processes with every browser context and slow down closing
	d.opts = append(d.opts, chromedp.Flag("disable-component-extensions-with-background-pages", true))
	var dir, profile string
	for key, values := range query {
		value := values[len(values)-1]
		switch key {
		case "headless":
			headless, err := strconv.ParseBool(value)
			if err != nil {
				return nil, fmt.Errorf("cdp: invalid headless: %w", err)
			}
			if !headless {
				d.opts = append(d.opts, chromedp.VisibleWindow)
			}
		case "exec_path":
			d.opts = append(d.opts, chromedp.ExecPath(value))
		case "sandbox":
			sandbox, err := strconv.ParseBool(value)
			if err != nil {
				return nil, fmt.Errorf("cdp: invalid sandbox: %w", err)
			}
			if !sandbox {
				d.opts = append(d.opts, chromedp.NoSandbox)
			}
		case "user_data_dir":
			if dir = value; dir == "" {
				return nil, errors.New("cdp: empty user_data_dir")
			}
		case "profile":
			if profile = value; profile == "" {
				return nil, errors.New("cdp: empty profile")
			}
		case "proxy":
			proxy, err := url.Parse(value)
			if err != nil || proxy.Host == "" || !slices.Contains(proxySchemes, proxy.Scheme) {
				// the error would show the password
				return nil, errors.New("cdp: invalid proxy url")
			}
			d.proxy = value

			// without user:pass, pages answer its auth
			d.opts = append(d.opts, chromedp.ProxyServer(proxy.Scheme+"://"+proxy.Host))
		default:
			return nil, fmt.Errorf("cdp: unknown option %q", key)
		}
	}

	if dir != "" {
		d.opts = append(d.opts, chromedp.UserDataDir(dir))
		d.shared = true
	}

	if profile != "" {
		if dir == "" {
			return nil, errors.New("cdp: profile needs user_data_dir")
		}
		d.opts = append(d.opts, chromedp.Flag("profile-directory", profile))
	}
	return d, nil
}

func newRemote(dsn *url.URL) (browser.Driver, error) {
	if dsn.Host == "" {
		return nil, errors.New("cdp: the dsn has no host")
	}

	u := *dsn
	u.Scheme = strings.TrimPrefix(dsn.Scheme, "cdp+")
	return &driver{addr: u.String()}, nil
}

func (d *driver) Open(ctx context.Context) (browser.Backend, error) {
	// the browser outlives ctx, which only bounds the start
	var allocCtx context.Context
	var allocCancel context.CancelFunc
	if d.addr != "" {
		allocCtx, allocCancel = remote.NewAllocator(context.WithoutCancel(ctx), d.addr)
	} else {
		allocCtx, allocCancel = chromedp.NewExecAllocator(context.WithoutCancel(ctx), d.opts...)
	}

	browserCtx, browserCancel := chromedp.NewContext(allocCtx)
	b := &backend{
		ctx: browserCtx,
		cancel: func() {
			browserCancel()
			allocCancel()
		},
		proxy:    d.proxy,
		shared:   d.shared,
		sessions: make(map[string]cdproto.BrowserContextID),
	}
	b.close = sync.OnceValue(b.shutdown)

	if err := start(ctx, browserCtx); err != nil {
		b.cancel()
		// no browser to launch, retrying won't find one
		if errors.Is(err, exec.ErrNotFound) || errors.Is(err, fs.ErrNotExist) {
			return nil, core.Permanent(err)
		}

		// Chrome quits when another one has the dir, and isn't debugged on its default dir
		if d.shared && ctx.Err() == nil {
			err = fmt.Errorf("cdp: the browser didn't start, its user data dir may be in use by another Chrome, or be Chrome's default dir: %w", err)

			// a slow start may pass
			if !errors.Is(err, chromedp.ErrStartTimeout) {
				return nil, core.Permanent(err)
			}
		}
		return nil, err
	}
	return b, nil
}

// start runs the first actions of cctx, the browser or tab they open lives as long as cctx and not ctx
func start(ctx, cctx context.Context, actions ...chromedp.Action[chromedp.Void]) error {
	errc := make(chan error, 1)
	go func() { errc <- chromedp.Do(cctx, actions...) }()

	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

type backend struct {
	ctx    context.Context
	cancel func()
	// shutdown once, later calls get its error
	close func() error
	// the browser's proxy, it may hold user:pass
	proxy  string
	shared bool

	mu sync.Mutex
	// browser contexts of the pool's sessions
	sessions map[string]cdproto.BrowserContextID
}

func (b *backend) NewPage(ctx context.Context, opts browser.PageOptions) (browser.PageDriver, error) {
	if b.shared && opts.Proxy != "" && opts.Proxy != b.proxy {
		return nil, core.Permanent(errors.New("cdp: a shared browser's pages use its proxy, req.Proxy can't change it"))
	}

	// a page without req.Proxy has the browser's
	proxy, err := url.Parse(cmp.Or(opts.Proxy, b.proxy))
	if err != nil {
		// the error would show the password
		return nil, core.Permanent(errors.New("cdp: invalid proxy url"))
	}

	p := &page{
		capture:  opts.Capture,
		user:     proxy.User,
		cookies:  opts.Cookies,
		inflight: make(map[network.RequestID]cdproto.FrameID),
		pending:  make(map[network.RequestID]*captured),
		answered: make(map[fetch.RequestID]struct{}),
		docs:     make(map[cdproto.LoaderID]*network.Response),
	}

	for _, t := range opts.Block {
		p.block = append(p.block, resourceTypes[t])
	}

	// the proxy is set per browser context, a session's lasts until EndSession
	proxy.User = nil
	var server string
	if opts.Proxy != "" {
		server = proxy.String()
	}

	var copts []chromedp.ContextOption
	switch {
	case b.shared:
		// a tab in the browser's own context
	case opts.Session != "":
		id, err := b.session(ctx, opts.Session, server)
		if err != nil {
			return nil, err
		}
		copts = append(copts, chromedp.WithExistingBrowserContext(id))
	default:
		copts = append(copts, chromedp.WithNewBrowserContext(func(params *target.CreateBrowserContextParams) {
			params.ProxyServer = server
		}))
	}
	p.ctx, p.cancel = chromedp.NewContext(b.ctx, copts...)

	if err := start(ctx, p.ctx, chromedp.Func(p.setup)); err != nil {
		p.cancel()
		return nil, err
	}
	return p, nil
}

// session returns the browser context of a session, created with its first page
func (b *backend) session(ctx context.Context, session, proxy string) (cdproto.BrowserContextID, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	if id, ok := b.sessions[session]; ok {
		return id, nil
	}

	res, err := cdproto.Call(ctx, chromedp.FromContext(b.ctx).Browser, target.CreateBrowserContext, target.CreateBrowserContextParams{
		// as chromedp does, so a remote browser drops it when the connection goes
		DisposeOnDetach: new(true),
		ProxyServer:     proxy,
	})
	if err != nil {
		return "", err
	}

	b.sessions[session] = res.BrowserContextID
	return res.BrowserContextID, nil
}

func (b *backend) EndSession(ctx context.Context, session string) error {
	b.mu.Lock()
	id, ok := b.sessions[session]
	delete(b.sessions, session)
	b.mu.Unlock()

	if !ok {
		return nil
	}

	_, err := cdproto.Call(ctx, chromedp.FromContext(b.ctx).Browser, target.DisposeBrowserContext, target.DisposeBrowserContextParams{BrowserContextID: id})
	return err
}

// Shared reports whether pages render in the browser's own context, with user_data_dir
func (b *backend) Shared() bool {
	return b.shared
}

// Close closes Chrome gracefully, so it writes its profile, and kills it when that takes too long.
// A remote browser stays open.
func (b *backend) Close() error {
	return b.close()
}

func (b *backend) shutdown() error {
	defer b.cancel()

	ctx, cancel := context.WithTimeout(context.WithoutCancel(b.ctx), closeTimeout)
	defer cancel()

	err := chromedp.Cancel(ctx)
	if ctx.Err() != nil {
		return fmt.Errorf("cdp: the browser didn't close in %v, it was killed", closeTimeout)
	}

	if err != nil {
		return fmt.Errorf("cdp: close: %w", err)
	}
	return nil
}

type captured struct {
	browser.Captured
	// closed once the body is read
	done chan struct{}
}

type page struct {
	ctx     context.Context
	cancel  context.CancelFunc
	target  *chromedp.Target
	capture func(string) bool
	block   []network.ResourceType
	user    *url.Userinfo
	// the cookie jar's, their copies in the Cookie header go with these attributes
	cookies []*http.Cookie

	mu sync.Mutex
	// the frame each request is in
	inflight map[network.RequestID]cdproto.FrameID
	activity time.Time
	pending  map[network.RequestID]*captured
	captured []*captured
	answered map[fetch.RequestID]struct{}
	nav      *nav
	blockURL []string
	// document responses by loader. A child frame's go once it commits them, the main frame's stay
	// for the back-forward cache, which brings a document back with its loader.
	docs map[cdproto.LoaderID]*network.Response
	// the main document's loader
	loader cdproto.LoaderID
}

// nav is a navigation with a method other than GET or a body. Chrome navigates with a GET,
// so its request is rewritten once paused.
type nav struct {
	method string
	body   []byte
	// they only go on the navigation's requests
	ctype  string
	origin string
	// the navigation's last request, a redirect of it comes with its id as RedirectedRequestID
	id  fetch.RequestID
	url string
}

func (p *page) setup(ctx context.Context, t *chromedp.Target) error {
	p.target = t
	if err := chromedp.Listen(ctx, p.onEvent); err != nil {
		return err
	}

	if len(p.block) == 0 && p.user == nil {
		return nil
	}

	params := fetch.EnableParams{}
	if p.user != nil {
		// the proxy's challenge is only answered with every request paused
		params.HandleAuthRequests = new(true)
	} else {
		params.Patterns = p.patterns()
	}

	_, err := cdproto.Call(ctx, t, fetch.Enable, params)
	return err
}

// patterns pause the blocked types and urls, and more
func (p *page) patterns(more ...network.ResourceType) []*fetch.RequestPattern {
	var patterns []*fetch.RequestPattern
	for _, rt := range slices.Concat(p.block, more) {
		patterns = append(patterns, &fetch.RequestPattern{ResourceType: rt})
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	for _, glob := range p.blockURL {
		patterns = append(patterns, &fetch.RequestPattern{URLPattern: globEscaper.Replace(glob)})
	}
	return patterns
}

func (p *page) blocked(u string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.ContainsFunc(p.blockURL, func(glob string) bool { return browser.Match(glob, u) })
}

// onEvent runs on the tab's reader, so commands go to another goroutine
func (p *page) onEvent(ev any) {
	switch ev := ev.(type) {
	case *network.EventRequestWillBeSent:
		p.mu.Lock()
		p.inflight[ev.RequestID] = ev.FrameID
		p.activity = time.Now()
		p.mu.Unlock()
	case *network.EventResponseReceived:
		if ev.Type == network.ResourceTypeDocument {
			p.mu.Lock()
			p.docs[ev.LoaderID] = ev.Response
			p.mu.Unlock()
		}

		if p.capture != nil && p.capture(ev.Response.URL) {
			p.mu.Lock()
			p.pending[ev.RequestID] = &captured{Captured: browser.Captured{
				URL:    ev.Response.URL,
				Status: int(ev.Response.Status),
				Header: httpHeader(ev.Response.Headers),
			}}
			p.mu.Unlock()
		}
	case *cdppage.EventFrameNavigated:
		p.mu.Lock()
		if ev.Frame.ParentID == "" {
			p.loader = ev.Frame.LoaderID
		} else {
			delete(p.docs, ev.Frame.LoaderID)
		}
		p.mu.Unlock()
	case *cdppage.EventFrameDetached:
		p.detached(ev.FrameID)
	case *network.EventLoadingFinished:
		p.finish(ev.RequestID, true)
	case *network.EventLoadingFailed:
		p.finish(ev.RequestID, false)
	case *fetch.EventRequestPaused:
		go p.paused(ev)
	case *fetch.EventAuthRequired:
		go p.auth(ev)
	}
}

func (p *page) finish(id network.RequestID, loaded bool) {
	p.mu.Lock()
	defer p.mu.Unlock()

	delete(p.inflight, id)
	p.activity = time.Now()

	c, ok := p.pending[id]
	if !ok {
		return
	}
	delete(p.pending, id)

	if loaded {
		c.done = make(chan struct{})
		p.captured = append(p.captured, c)
		go p.readBody(id, c)
	}
}

// detached drops the requests of a frame that left the page, they won't finish here. A frame from
// another site moves to a process of its own once it commits, and its events go there.
func (p *page) detached(frame cdproto.FrameID) {
	p.mu.Lock()
	defer p.mu.Unlock()

	maps.DeleteFunc(p.inflight, func(_ network.RequestID, f cdproto.FrameID) bool {
		return f == frame
	})
	p.activity = time.Now()
}

func (p *page) readBody(id network.RequestID, c *captured) {
	defer close(c.done)
	// a page closed meanwhile leaves the body empty
	if res, err := cdproto.Call(p.ctx, p.target, network.GetResponseBody, network.GetResponseBodyParams{RequestID: id}); err == nil {
		c.Body = res.Body
	}
}

// errors are left out, they only come from a page being closed
func (p *page) paused(ev *fetch.EventRequestPaused) {
	if slices.Contains(p.block, ev.ResourceType) || p.blocked(ev.Request.URL) {
		cdproto.Call(p.ctx, p.target, fetch.FailRequest, fetch.FailRequestParams{
			RequestID:   ev.RequestID,
			ErrorReason: network.ErrorReasonBlockedByClient,
		})
		return
	}

	params := fetch.ContinueRequestParams{RequestID: ev.RequestID}
	if ev.ResourceType == network.ResourceTypeDocument {
		p.rewrite(ev, &params)
	}
	cdproto.Call(p.ctx, p.target, fetch.ContinueRequest, params)
}

// rewrite sends the navigation's method and body with its request, and its headers with each
// redirect that keeps the method, Chrome only keeps the body
func (p *page) rewrite(ev *fetch.EventRequestPaused, params *fetch.ContinueRequestParams) {
	p.mu.Lock()
	defer p.mu.Unlock()

	n := p.nav
	switch {
	case n == nil:
		return
	case n.id == "":
		// the navigation's request, the page loaded nothing before it
		params.Method = n.method
		params.PostData = n.body
		if n.origin == "" && n.method != http.MethodGet && n.method != http.MethodHead {
			n.origin = origin(ev.Request.URL)
		}
	case ev.RedirectedRequestID != n.id || ev.Request.Method != n.method:
		// not its redirect, or one that made it a GET
		return
	case n.origin != "" && origin(ev.Request.URL) != origin(n.url):
		// as Chrome does after a redirect to another origin
		n.origin = "null"
	}
	n.id, n.url = ev.RequestID, ev.Request.URL

	for key, v := range ev.Request.Headers {
		if s, ok := v.(string); ok {
			params.Headers = append(params.Headers, &fetch.HeaderEntry{Name: key, Value: s})
		}
	}

	if n.ctype != "" {
		params.Headers = append(params.Headers, &fetch.HeaderEntry{Name: "Content-Type", Value: n.ctype})
	}

	if n.origin != "" {
		params.Headers = append(params.Headers, &fetch.HeaderEntry{Name: "Origin", Value: n.origin})
	}
}

// origin is u's scheme and host, as Origin has them
func origin(u string) string {
	pu, err := url.Parse(u)
	if err != nil {
		return ""
	}

	return pu.Scheme + "://" + pu.Host
}

func (p *page) auth(ev *fetch.EventAuthRequired) {
	// answered once, wrong credentials would be asked for again and again
	p.mu.Lock()
	_, again := p.answered[ev.RequestID]
	p.answered[ev.RequestID] = struct{}{}
	p.mu.Unlock()

	resp := &fetch.AuthChallengeResponse{
		Response: fetch.AuthChallengeResponseResponseCancelAuth,
	}

	if !again && p.user != nil && ev.AuthChallenge.Source == fetch.AuthChallengeSourceProxy {
		pass, _ := p.user.Password()
		resp = &fetch.AuthChallengeResponse{
			Response: fetch.AuthChallengeResponseResponseProvideCredentials,
			Username: p.user.Username(),
			Password: pass,
		}
	}

	cdproto.Call(p.ctx, p.target, fetch.ContinueWithAuth, fetch.ContinueWithAuthParams{
		RequestID:             ev.RequestID,
		AuthChallengeResponse: resp,
	})
}

// run runs a in the page, ctx bounds it
func run[T any](ctx context.Context, p *page, a chromedp.Action[T]) (T, error) {
	actx, cancel := context.WithCancel(p.ctx)
	defer cancel()
	defer context.AfterFunc(ctx, cancel)()

	v, err := chromedp.Run(actx, a)
	if err != nil && ctx.Err() != nil {
		// the cancel came from ctx, so report why ctx ended
		return v, ctx.Err()
	}
	return v, err
}

func call[P, R any](c cdproto.Command[P, R], params P) chromedp.Action[chromedp.Void] {
	return chromedp.Func(func(ctx context.Context, t *chromedp.Target) error {
		_, err := cdproto.Call(ctx, t, c, params)
		return err
	})
}

func (p *page) AddInitScript(ctx context.Context, js string) error {
	_, err := run(ctx, p, call(cdppage.AddScriptToEvaluateOnNewDocument, cdppage.AddScriptToEvaluateOnNewDocumentParams{Source: js}))
	return err
}

func (p *page) BlockURLs(ctx context.Context, globs []string) error {
	p.mu.Lock()
	p.blockURL = globs
	p.mu.Unlock()

	// with proxy credentials every request is paused already
	if p.user != nil {
		return nil
	}

	_, err := run(ctx, p, call(fetch.Enable, fetch.EnableParams{Patterns: p.patterns()}))
	return err
}

func (p *page) Navigate(ctx context.Context, method, u string, header http.Header, body []byte) (*browser.Document, error) {
	var n *nav
	if method != http.MethodGet || len(body) > 0 {
		if slices.ContainsFunc(forbiddenMethods, func(m string) bool { return strings.EqualFold(m, method) }) {
			return nil, core.Permanent(fmt.Errorf("%w method %s", browser.ErrUnsupported, method))
		}
		n = &nav{method: method, body: body, ctype: header.Get("Content-Type"), origin: header.Get("Origin")}
	}

	p.mu.Lock()
	p.nav = n
	p.mu.Unlock()

	var setup []chromedp.Action[chromedp.Void]

	// the override also changes navigator.userAgent
	if ua := header.Get("User-Agent"); ua != "" {
		setup = append(setup, call(emulation.SetUserAgentOverride, emulation.SetUserAgentOverrideParams{UserAgent: ua}))
	}

	cookies, err := cookieParams(u, p.cookies, header)
	if err != nil {
		return nil, err
	}

	if len(cookies) > 0 {
		setup = append(setup, setCookies(slices.Collect(slices.Chunk(cookies, 1))))
	}

	extra := network.Headers{}
	for key, values := range header {
		switch http.CanonicalHeaderKey(key) {
		// the browser sets these itself
		case "User-Agent", "Cookie", "Host", "Content-Length", "Connection", "Accept-Encoding":
			continue
		// rewrite puts them on the navigation's requests
		case "Content-Type", "Origin":
			if n != nil {
				continue
			}
		}
		extra[key] = strings.Join(values, ", ")
	}

	if len(extra) > 0 {
		setup = append(setup, call(network.SetExtraHTTPHeaders, network.SetExtraHTTPHeadersParams{Headers: extra}))
	}

	// with proxy credentials every request is paused already
	if n != nil && p.user == nil {
		setup = append(setup, call(fetch.Enable, fetch.EnableParams{Patterns: p.patterns(network.ResourceTypeDocument)}))
	}

	if _, err := run(ctx, p, chromedp.Steps(setup...)); err != nil {
		return nil, err
	}

	resp, err := run(ctx, p, chromedp.NavigateResponse(u))
	if err != nil {
		return nil, err
	}

	if resp == nil {
		return nil, errors.New("cdp: no response for the page")
	}
	return &browser.Document{Status: int(resp.Status), Header: httpHeader(resp.Headers)}, nil
}

func (p *page) Document(ctx context.Context) (*browser.Document, error) {
	p.mu.Lock()
	resp := p.docs[p.loader]
	p.mu.Unlock()

	if resp == nil {
		return nil, nil
	}

	return &browser.Document{
		Status: int(resp.Status),
		Header: httpHeader(resp.Headers),
	}, nil
}

func (p *page) WaitVisible(ctx context.Context, sel string) error {
	_, err := run(ctx, p, chromedp.WaitVisible(chromedp.CSS(sel)))
	return err
}

func (p *page) WaitReady(ctx context.Context, sel string) error {
	_, err := run(ctx, p, chromedp.WaitReady(chromedp.CSS(sel)))
	return err
}

func (p *page) WaitIdle(ctx context.Context, d time.Duration) error {
	// quiet for d from now on, a request a step just caused may not have started yet
	start := time.Now()

	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()

	for {
		p.mu.Lock()
		last := p.activity
		idle := len(p.inflight) == 0
		p.mu.Unlock()

		if last.Before(start) {
			last = start
		}

		if idle && time.Since(last) >= d {
			return nil
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
	}
}

func (p *page) Visible(ctx context.Context, sel string) (bool, error) {
	q, _ := json.Marshal(sel)
	return run(ctx, p, chromedp.Evaluate[bool](fmt.Sprintf(`(e => !!e && e.checkVisibility({visibilityProperty: true}))(document.querySelector(%s))`, q)))
}

func (p *page) Click(ctx context.Context, sel string) error {
	_, err := run(ctx, p, chromedp.Click(chromedp.CSS(sel)))
	return err
}

func (p *page) Type(ctx context.Context, sel, text string) error {
	_, err := run(ctx, p, chromedp.SendKeys(chromedp.CSS(sel), text))
	return err
}

// keyNames maps names such as Enter or ArrowDown to the runes kb encodes them from
var keyNames = sync.OnceValue(func() map[string]rune {
	names := make(map[string]rune, len(kb.Keys))
	for r, k := range kb.Keys {
		if old, ok := names[k.Key]; !ok || r < old {
			names[k.Key] = r
		}
	}
	return names
})

func (p *page) Press(ctx context.Context, key string) error {
	r, ok := keyNames()[key]
	if !ok {
		if utf8.RuneCountInString(key) != 1 {
			return core.Permanent(fmt.Errorf("cdp: unknown key %q", key))
		}
		r, _ = utf8.DecodeRuneInString(key)
	}

	_, err := run(ctx, p, chromedp.KeyEvent(string(r)))
	return err
}

func (p *page) Eval(ctx context.Context, js string) ([]byte, error) {
	return run(ctx, p, chromedp.Evaluate[[]byte](js, chromedp.EvalAwaitPromise))
}

func (p *page) HTML(ctx context.Context) ([]byte, error) {
	html, err := run(ctx, p, chromedp.Evaluate[string]("document.documentElement.outerHTML"))
	return []byte(html), err
}

func (p *page) Screenshot(ctx context.Context) ([]byte, error) {
	// 100 makes it a PNG
	return run(ctx, p, chromedp.FullScreenshot(100))
}

func (p *page) URL(ctx context.Context) (string, error) {
	return run(ctx, p, chromedp.Location())
}

func (p *page) Captured(ctx context.Context) ([]browser.Captured, error) {
	p.mu.Lock()
	kept := slices.Clone(p.captured)
	p.mu.Unlock()

	var out []browser.Captured
	for _, c := range kept {
		select {
		case <-c.done:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		out = append(out, c.Captured)
	}
	return out, nil
}

func (p *page) Cookies(ctx context.Context) ([]*http.Cookie, error) {
	res, err := run(ctx, p, func(ctx context.Context, t *chromedp.Target) (network.GetCookiesResult, error) {
		return cdproto.Call(ctx, t, network.GetCookies, network.GetCookiesParams{})
	})
	if err != nil {
		return nil, err
	}

	var cookies []*http.Cookie
	for _, c := range res.Cookies {
		if ownPartition(c) {
			cookies = append(cookies, httpCookie(c))
		}
	}
	return cookies, nil
}

// SetCookies sets each cookie where a page of its site finds it and deletes the site's other copies
// of it, so a page sends one
func (p *page) SetCookies(ctx context.Context, u string, cookies []*http.Cookie) error {
	pu, _, err := cookieURL(u)
	if err != nil {
		return core.Permanent(fmt.Errorf("cdp: %w", err))
	}

	groups := make([][]*network.CookieParam, 0, len(cookies))
	for _, c := range cookies {
		groups = append(groups, siteParams(pu, c))
	}

	_, err = run(ctx, p, setCookies(groups))
	return err
}

// CookiesFor returns the context's cookies sent to the urls. Of the partitioned ones Chrome gives those
// of the page's partition only, so the sites' own are found among all of the context's.
func (p *page) CookiesFor(ctx context.Context, urls []string) ([]*http.Cookie, error) {
	type dest struct {
		host string
		path string
	}

	dests := make([]dest, 0, len(urls))
	for _, raw := range urls {
		u, path, err := cookieURL(raw)
		if err != nil {
			return nil, core.Permanent(fmt.Errorf("cdp: %w", err))
		}

		dests = append(dests, dest{
			host: cookieHost(u),
			path: path,
		})
	}

	res, err := run(ctx, p, func(ctx context.Context, t *chromedp.Target) (network.GetCookiesResult, error) {
		return cdproto.Call(ctx, t, network.GetCookies, network.GetCookiesParams{URLs: urls})
	})
	if err != nil {
		return nil, err
	}

	// all of the page's browser context
	all, err := run(ctx, p, func(ctx context.Context, _ *chromedp.Target) (storage.GetCookiesResult, error) {
		c := chromedp.FromContext(ctx)
		return cdproto.Call(ctx, c.Browser, storage.GetCookies, storage.GetCookiesParams{BrowserContextID: c.BrowserContextID})
	})
	if err != nil {
		return nil, err
	}

	var cookies []*http.Cookie
	for _, c := range res.Cookies {
		if c.PartitionKey == nil && !c.PartitionKeyOpaque {
			cookies = append(cookies, httpCookie(c))
		}
	}

	for _, c := range all.Cookies {
		sent := slices.ContainsFunc(dests, func(d dest) bool {
			return sentTo(c, d.host, d.path)
		})
		if c.PartitionKey != nil && ownPartition(c) && sent {
			cookies = append(cookies, httpCookie(c))
		}
	}
	return cookies, nil
}

// httpCookie is c as net/http has it
func httpCookie(c *network.Cookie) *http.Cookie {
	hc := &http.Cookie{
		Name:        c.Name,
		Value:       c.Value,
		Domain:      c.Domain,
		Path:        c.Path,
		Secure:      c.Secure,
		HttpOnly:    c.HTTPOnly,
		Partitioned: c.PartitionKey != nil,
	}

	if !c.Session {
		hc.Expires = time.Unix(int64(c.Expires), 0)
	}

	switch c.SameSite {
	case network.CookieSameSiteStrict:
		hc.SameSite = http.SameSiteStrictMode
	case network.CookieSameSiteLax:
		hc.SameSite = http.SameSiteLaxMode
	case network.CookieSameSiteNone:
		hc.SameSite = http.SameSiteNoneMode
	}

	// Chrome keeps a quoted value with its quotes
	if v := c.Value; len(v) > 1 && v[0] == '"' && v[len(v)-1] == '"' {
		hc.Value = v[1 : len(v)-1]
		hc.Quoted = true
	}
	return hc
}

// ownPartition reports whether c is its site's own, unpartitioned or in its site's partition. One in
// another site's partition is an embed's there, a page of the cookie's site doesn't send it.
func ownPartition(c *network.Cookie) bool {
	switch {
	case c.PartitionKeyOpaque:
		return false
	case c.PartitionKey == nil:
		return true
	case c.PartitionKey.HasCrossSiteAncestor:
		return false
	}

	top, err := url.Parse(c.PartitionKey.TopLevelSite)
	if err != nil {
		return false
	}

	site := cookieHost(top)
	domain := strings.TrimPrefix(c.Domain, ".")
	return domain == site || strings.HasSuffix(domain, "."+site)
}

// sentTo reports whether c goes with a request to host and path, by its domain and path
func sentTo(c *network.Cookie, host, path string) bool {
	if domain, ok := strings.CutPrefix(c.Domain, "."); ok {
		if host != domain && !strings.HasSuffix(host, c.Domain) {
			return false
		}
	} else if host != c.Domain {
		return false
	}

	if path == c.Path {
		return true
	}
	return strings.HasPrefix(path, c.Path) && (strings.HasSuffix(c.Path, "/") || path[len(c.Path)] == '/')
}

// cookieURL is raw's scheme and host, and its path as it's given, Chrome matches a cookie's path
// against it as it is. Go refuses some paths Chrome takes, e.g. with a bad escape.
func cookieURL(raw string) (*url.URL, string, error) {
	rest, _, _ := strings.Cut(raw, "#")
	rest, _, _ = strings.Cut(rest, "?")

	scheme, rest, ok := strings.Cut(rest, "://")
	if !ok {
		return nil, "", fmt.Errorf("%q isn't an absolute url", raw)
	}

	host, path, _ := strings.Cut(rest, "/")
	u, err := url.Parse(scheme + "://" + host)
	if err != nil {
		return nil, "", err
	}
	return u, "/" + path, nil
}

// cookieHost is u's host as Chrome has it in a cookie's domain, lower case and in punycode, an IP as
// Chrome writes it, an IPv6 one in brackets
func cookieHost(u *url.URL) string {
	host := strings.ToLower(u.Hostname())
	if ip, err := netip.ParseAddr(host); err == nil {
		switch {
		case ip.Is4In6():
			// Chrome has ::ffff:127.0.0.1 as ::ffff:7f00:1
			b := ip.As16()
			return fmt.Sprintf("[::ffff:%x:%x]", binary.BigEndian.Uint16(b[12:]), binary.BigEndian.Uint16(b[14:]))
		case ip.Is6():
			return "[" + ip.String() + "]"
		}
		return ip.String()
	}

	if ascii, err := hostNames.ToASCII(host); err == nil {
		return ascii
	}
	return host
}

// hostNames maps a host as Chrome does, an underscore and any hyphens allowed
var hostNames = idna.New(
	idna.MapForLookup(),
	idna.Transitional(false),
	idna.StrictDomainName(false),
	idna.CheckHyphens(false),
	idna.BidiRule(),
)

// cookieParams are the Cookie header's cookies. The jar's copies go with their attributes, so Chrome
// updates its own cookie instead of keeping a second one, the others host only on path /. A jar
// cookie that isn't in the header isn't sent, e.g. a middleware after the jar replaced it.
func cookieParams(u string, jar []*http.Cookie, header http.Header) ([]*network.CookieParam, error) {
	raw := header.Values("Cookie")
	if len(raw) == 0 {
		return nil, nil
	}

	pu, err := url.Parse(u)
	if err != nil {
		return nil, core.Permanent(fmt.Errorf("cdp: %w", err))
	}

	cookies, err := http.ParseCookie(strings.Join(raw, "; "))
	if err != nil {
		return nil, core.Permanent(fmt.Errorf("cdp: %w", err))
	}

	jar = slices.Clone(jar)
	var params []*network.CookieParam
	for _, c := range cookies {
		i := slices.IndexFunc(jar, func(j *http.Cookie) bool {
			return j != nil && j.Name == c.Name && j.Value == c.Value
		})
		if i < 0 {
			params = append(params, &network.CookieParam{
				Name:  c.Name,
				Value: cookieValue(c),
				URL:   u,
				Path:  "/",
			})
			continue
		}

		params = append(params, cookieParam(pu, jar[i]))
		jar[i] = nil
	}
	return params, nil
}

// siteParams set c, unpartitioned or in its site's partition, and delete the site's other copies of it,
// so a page sends one. A copy is unpartitioned or in the site's partition over https or http, a deleted
// cookie's all go.
func siteParams(u *url.URL, c *http.Cookie) []*network.CookieParam {
	set := cookieParam(u, c)
	host := cookieHost(u)

	var params []*network.CookieParam
	if c.MaxAge >= 0 {
		params = append(params, set)
	}

	partitions := []*network.CookiePartitionKey{
		nil,
		partition("https", host),
		partition("http", host),
	}
	for _, key := range partitions {
		if c.MaxAge >= 0 && samePartition(key, set.PartitionKey) {
			continue
		}

		// expired whatever the browser's clock. Secure over https, a partitioned or __Host- cookie
		// isn't deleted without it.
		gone := *set
		gone.URL = "https://" + host + "/"
		gone.Value = ""
		gone.Secure = true
		gone.Expires = 1
		gone.PartitionKey = key
		params = append(params, &gone)
	}
	return params
}

// cookieParam is c with its attributes at u, a partitioned one in its site's partition
func cookieParam(u *url.URL, c *http.Cookie) *network.CookieParam {
	param := &network.CookieParam{
		Name:     c.Name,
		Value:    cookieValue(c),
		URL:      u.String(),
		Domain:   c.Domain,
		Path:     cmp.Or(c.Path, "/"),
		Secure:   c.Secure,
		HTTPOnly: c.HttpOnly,
		SameSite: sameSites[c.SameSite],
	}

	// Chrome drops SameSite=None without Secure, without SameSite it keeps the cookie
	if param.SameSite == network.CookieSameSiteNone && !c.Secure {
		param.SameSite = ""
	}

	if !c.Expires.IsZero() {
		param.Expires = cdproto.TimeSinceEpoch(float64(c.Expires.UnixMicro()) / 1e6)
	}

	// it's Secure, a page gets it over https or over http on a local host, in that page's partition
	if c.Partitioned {
		at := *u
		if at.Scheme != "http" || !local(u) {
			at.Scheme = "https"
		}

		param.URL = at.String()
		param.PartitionKey = partition(at.Scheme, cookieHost(u))
	}
	return param
}

// local reports whether u's host is this machine's, Chrome sends it Secure cookies over http
func local(u *url.URL) bool {
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if ip, err := netip.ParseAddr(host); err == nil {
		return ip.IsLoopback()
	}
	return host == "localhost" || strings.HasSuffix(host, ".localhost")
}

// partition is the partition of host's site over scheme, Chrome works the site out from the host
func partition(scheme, host string) *network.CookiePartitionKey {
	return &network.CookiePartitionKey{
		TopLevelSite: scheme + "://" + host,
	}
}

func samePartition(a, b *network.CookiePartitionKey) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.TopLevelSite == b.TopLevelSite
}

var sameSites = map[http.SameSite]network.CookieSameSite{
	http.SameSiteStrictMode: network.CookieSameSiteStrict,
	http.SameSiteLaxMode:    network.CookieSameSiteLax,
	http.SameSiteNoneMode:   network.CookieSameSiteNone,
}

// cookieValue is c's value as Chrome keeps it, a quoted one with its quotes
func cookieValue(c *http.Cookie) string {
	if c.Quoted {
		return `"` + c.Value + `"`
	}
	return c.Value
}

// setCookies sets the groups of cookies. Chrome drops the ones it doesn't allow, but one it can't take
// at all, e.g. over 4096 bytes, fails the call before any is set. Then each group is set on its own, one
// with a cookie it can't take isn't.
func setCookies(groups [][]*network.CookieParam) chromedp.Action[chromedp.Void] {
	return chromedp.Func(func(ctx context.Context, t *chromedp.Target) error {
		cookies := slices.Concat(groups...)
		if len(cookies) == 0 {
			return nil
		}

		_, err := cdproto.Call(ctx, t, network.SetCookies, network.SetCookiesParams{Cookies: cookies})
		if !invalidParams(err) {
			return err
		}

		for _, g := range groups {
			_, err := cdproto.Call(ctx, t, network.SetCookies, network.SetCookiesParams{Cookies: g})
			if err != nil && !invalidParams(err) {
				return err
			}
		}
		return nil
	})
}

// invalidParams reports whether Chrome refused the call's params
func invalidParams(err error) bool {
	var e *protocol.Error
	// JSON-RPC's invalid params
	return errors.As(err, &e) && e.Code == -32602
}

// Close closes the tab, and disposes of its browser context unless a session owns it
func (p *page) Close() error {
	p.cancel()
	return nil
}

func httpHeader(h network.Headers) http.Header {
	header := make(http.Header, len(h))
	for key, v := range h {
		s, ok := v.(string)
		if !ok {
			continue
		}
		// repeated headers come joined with \n
		for line := range strings.SplitSeq(s, "\n") {
			header.Add(key, line)
		}
	}
	return header
}

var (
	_ browser.SharedBackend   = (*backend)(nil)
	_ browser.InitScripter    = (*page)(nil)
	_ browser.URLBlocker      = (*page)(nil)
	_ browser.DocumentTracker = (*page)(nil)
	_ browser.CookieSyncer    = (*page)(nil)
)
