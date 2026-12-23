package browser

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tech-engine/goscrapy/pkg/core"
	"github.com/tech-engine/goscrapy/pkg/downloader"
	"github.com/tech-engine/goscrapy/pkg/telemetry/stats"
)

const (
	defaultMaxPages    = 4
	defaultPageTimeout = 45 * time.Second
	defaultMaxSessions = 16
	// same as azuretls's idle sessions
	defaultSessionIdle = 5 * time.Minute
)

var errClosed = errors.New("browser: pool closed")

// errBusy is acquire's for a retired shared browser that's still open, RoundTrip waits for it to close
var errBusy = errors.New("browser: the retired browser is still open")

// Options apply to every render, the DSN sets them with max_pages, page_timeout, retire_after, block,
// max_sessions and session_idle
type Options struct {
	// pages rendering at once, 4 when 0
	MaxPages int
	// render budget when the spec has none, 45s when 0
	PageTimeout time.Duration
	// reopens the browser after this many pages, against memory growth, 0 never
	RetireAfter int
	// resource types blocked for every render
	Block []string
	// sessions kept open, 16 when 0. Idle ones are closed first, busy ones stay over the limit.
	MaxSessions int
	// closes a session unused this long, 5m when 0
	SessionIdle time.Duration
}

// Pool renders requests in pages of a browser it opens on first use. It's a downloader,
// the ones opened from DOWNLOADER_<NAME> are closed by goscrapy, the rest by the caller.
//
// Requests with the same req.CookieJar and proxy share a session, a browser context whose cookies
// and storage last between renders. Without a cookie jar each render gets a context of its own.
// A SharedBackend renders them all in the browser's own context instead, where a cookie the browser
// has wins over the one the jar loaded from its store and didn't change since, until they're synced once.
type Pool struct {
	driver Driver
	opts   Options
	slots  chan struct{}

	mu      sync.Mutex
	backend *backend
	closed  bool
	// the last session id
	sessionID int
	// counts session uses, the clock can give two the same time
	uses uint64
	// the cookie jar of a shared browser, its first render binds it
	jar   string
	bound bool
	// a shared browser's sync, the next one goes on with it
	cookies *cookieSync
	// a retired shared browser that's still open, the next one waits for it to close, they can't both
	// hold its profile
	closing *backend
	// a retired browser closing in the background, only one at a time so they don't pile up
	shutting *backend

	rendered atomic.Uint64
	failed   atomic.Uint64
	active   atomic.Int64
}

type backend struct {
	Backend
	// guarded by Pool.mu
	pages    int
	inflight int
	retired  bool
	sessions map[string]*session
	// a shared browser's pages sync with it, it has no sessions
	cookies *cookieSync
	// closed once Close returned
	done chan struct{}
	// Close's, set before done is closed
	closeErr error
}

// guarded by Pool.mu
type session struct {
	// a new one each time, so a context being ended is never handed out again
	id       string
	inflight int
	lastUsed time.Time
	// Pool.uses at the last use, orders the least recently used
	used uint64
	// set once, it has a lock of its own
	cookies *cookieSync
}

// Stats is the pool's snapshot for the telemetry hub
type Stats struct {
	Rendered uint64
	Failed   uint64
	Active   int64
}

// New creates a pool for d, a nil opts uses the defaults
func New(d Driver, opts *Options) *Pool {
	p := &Pool{driver: d}
	if opts != nil {
		p.opts = *opts
	}

	if p.opts.MaxPages <= 0 {
		p.opts.MaxPages = defaultMaxPages
	}

	if p.opts.PageTimeout <= 0 {
		p.opts.PageTimeout = defaultPageTimeout
	}

	if p.opts.MaxSessions <= 0 {
		p.opts.MaxSessions = defaultMaxSessions
	}

	if p.opts.SessionIdle <= 0 {
		p.opts.SessionIdle = defaultSessionIdle
	}

	p.slots = make(chan struct{}, p.opts.MaxPages)
	return p
}

// Open opens a pool from its DSN, e.g. to bind it with gos.Config.Downloaders. The caller closes it.
func Open(dsn string) (*Pool, error) {
	rt, err := downloader.Open(dsn)
	if err != nil {
		return nil, err
	}

	p, ok := rt.(*Pool)
	if !ok {
		if c, ok := rt.(io.Closer); ok {
			c.Close()
		}
		scheme, _, _ := strings.Cut(dsn, ":")
		return nil, fmt.Errorf("browser: %q isn't a browser driver", scheme)
	}
	return p, nil
}

// parseDSN takes the pool's parameters out of the query, the rest is the driver's
func parseDSN(dsn *url.URL) (*Options, *url.URL, error) {
	// dsn.Query drops what it can't parse, so a typo would fall back to the defaults
	query, err := url.ParseQuery(dsn.RawQuery)
	if err != nil {
		return nil, nil, fmt.Errorf("browser: %w", err)
	}

	opts := &Options{}
	for key, values := range query {
		value := values[len(values)-1]
		switch key {
		case "max_pages":
			opts.MaxPages, err = strconv.Atoi(value)
			if err == nil && opts.MaxPages < 1 {
				err = errors.New("must be at least 1")
			}
		case "page_timeout":
			opts.PageTimeout, err = time.ParseDuration(value)
			if err == nil && opts.PageTimeout <= 0 {
				err = errors.New("must be positive")
			}
		case "retire_after":
			opts.RetireAfter, err = strconv.Atoi(value)
			if err == nil && opts.RetireAfter < 0 {
				err = errors.New("can't be negative")
			}
		case "block":
			opts.Block = strings.Split(value, ",")
			if err = checkBlock(opts.Block); err != nil {
				return nil, nil, err
			}
		case "max_sessions":
			opts.MaxSessions, err = strconv.Atoi(value)
			if err == nil && opts.MaxSessions < 1 {
				err = errors.New("must be at least 1")
			}
		case "session_idle":
			opts.SessionIdle, err = time.ParseDuration(value)
			if err == nil && opts.SessionIdle <= 0 {
				err = errors.New("must be positive")
			}
		default:
			continue
		}

		if err != nil {
			return nil, nil, fmt.Errorf("browser: invalid %s: %w", key, err)
		}
		delete(query, key)
	}

	rest := *dsn
	rest.RawQuery = query.Encode()
	return opts, &rest, nil
}

func (p *Pool) RoundTrip(req *http.Request) (*http.Response, error) {
	// RoundTrip must close the body, even on errors
	var body []byte
	if req.Body != nil {
		b, err := io.ReadAll(req.Body)
		req.Body.Close()
		if err != nil {
			return nil, fmt.Errorf("browser: failed to read body: %w", err)
		}
		body = b
	}

	s, err := specFrom(req.Context())
	if err != nil {
		return nil, core.Permanent(err)
	}

	block := slices.Concat(p.opts.Block, s.Block)
	if err := checkBlock(block); err != nil {
		return nil, core.Permanent(err)
	}

	// the render budget starts once a page is free
	select {
	case p.slots <- struct{}{}:
	case <-req.Context().Done():
		return nil, req.Context().Err()
	}
	defer func() { <-p.slots }()

	for {
		resp, err := p.timed(req, body, s, block)

		// and once a retired shared browser closed
		if errors.Is(err, errBusy) {
			if err := p.wait(req.Context()); err != nil {
				return nil, err
			}
			continue
		}

		if err != nil {
			p.failed.Add(1)
			return nil, err
		}

		p.rendered.Add(1)
		return resp, nil
	}
}

// timed renders req in its page's time
func (p *Pool) timed(req *http.Request, body []byte, s spec, block []string) (*http.Response, error) {
	p.active.Add(1)
	defer p.active.Add(-1)

	ctx, cancel := context.WithTimeout(req.Context(), cmp.Or(s.Timeout, p.opts.PageTimeout))
	defer cancel()

	return p.render(ctx, req, body, s, block)
}

func (p *Pool) render(ctx context.Context, req *http.Request, body []byte, s spec, block []string) (*http.Response, error) {
	opts := PageOptions{Block: block}
	opts.Proxy, _ = core.ExtractCtxValue(req.Context(), "GOSProxy").(string)
	opts.Hints, _ = core.ExtractCtxValue(req.Context(), "GOSHints").(map[string]string)
	opts.Cookies = pageCookies(req)

	if len(s.Capture) > 0 {
		opts.Capture = func(u string) bool {
			return slices.ContainsFunc(s.Capture, func(glob string) bool { return Match(glob, u) })
		}
	}

	jar, _ := core.ExtractCtxValue(req.Context(), "GOSCookieJarKey").(string)
	b, sess, ended, err := p.acquire(ctx, jar, opts.Proxy)
	if err != nil {
		return nil, err
	}
	defer p.release(b, sess)

	// a failed end leaves the context open until the browser closes
	for _, id := range ended {
		b.EndSession(ctx, id)
	}

	if sess != nil {
		opts.Session = sess.id
	}

	pd, err := b.NewPage(ctx, opts)
	if err != nil {
		return nil, fmt.Errorf("browser: failed to open page: %w", err)
	}
	defer pd.Close()

	if err := prepare(ctx, pd, s); err != nil {
		return nil, err
	}

	header := req.Header
	var cookies *cookieSync
	var had copies
	if cs, ok := pd.(CookieSyncer); ok {
		switch {
		case sess != nil:
			cookies = sess.cookies
		case b.cookies != nil:
			cookies = b.cookies
		default:
			cookies = newCookieSync()
		}

		if header, had, err = cookies.push(ctx, cs, req); err != nil {
			return nil, err
		}
	}

	// an empty method is a GET, as with net/http
	doc, err := pd.Navigate(ctx, cmp.Or(req.Method, http.MethodGet), req.URL.String(), header, body)
	if err != nil {
		return nil, fmt.Errorf("browser: navigate: %w", err)
	}

	res := &Result{}
	page := &Page{
		ctx:     ctx,
		req:     req,
		driver:  pd,
		res:     res,
		doc:     doc,
		cookies: cookies,
		had:     &had,
	}
	for i, st := range s.Steps {
		if err := st.run(page); err != nil {
			return nil, fmt.Errorf("browser: step %d %s: %w", i+1, st.Do, err)
		}
	}

	if res.Captured, err = pd.Captured(ctx); err != nil {
		return nil, fmt.Errorf("browser: captured: %w", err)
	}

	// last, so a render that fails doesn't sync the page's cookies
	return page.response(context.WithValue(req.Context(), resultKey{}, res), true)
}

// pageCookies are the cookie jar's cookies of req, a domain cookie with the leading dot the browser
// gives it
func pageCookies(req *http.Request) []*http.Cookie {
	jarCookies, _ := core.ExtractCtxValue(req.Context(), "GOSCookies").([]*http.Cookie)

	var cookies []*http.Cookie
	for _, c := range jarCookies {
		pc := *c
		if pc.Domain != "" {
			pc.Domain = "." + strings.TrimPrefix(pc.Domain, ".")
		}
		cookies = append(cookies, &pc)
	}
	return cookies
}

// prepare sets the page up for the spec before it navigates
func prepare(ctx context.Context, pd PageDriver, s spec) error {
	if len(s.Init) > 0 {
		is, ok := pd.(InitScripter)
		if !ok {
			return core.Permanent(fmt.Errorf("%w init scripts, the driver can't run them", ErrUnsupported))
		}

		for _, name := range s.Init {
			// specFrom checked it's registered
			js, _ := initScripts.Load(name)
			if err := is.AddInitScript(ctx, js.(string)); err != nil {
				return fmt.Errorf("browser: init script %s: %w", name, err)
			}
		}
	}

	if len(s.BlockURL) > 0 {
		ub, ok := pd.(URLBlocker)
		if !ok {
			return core.Permanent(fmt.Errorf("%w block_url, the driver can't block urls", ErrUnsupported))
		}

		if err := ub.BlockURLs(ctx, s.BlockURL); err != nil {
			return fmt.Errorf("browser: block urls: %w", err)
		}
	}
	return nil
}

// response is the page as it is now, ctx is its request's. keep gives the cookies the page changed to
// the jar, a snapshot only looks.
func (p *Page) response(ctx context.Context, keep bool) (*http.Response, error) {
	html, err := p.driver.HTML(p.ctx)
	if err != nil {
		return nil, fmt.Errorf("browser: html: %w", err)
	}

	pageURL, err := p.driver.URL(p.ctx)
	if err != nil {
		return nil, fmt.Errorf("browser: url: %w", err)
	}

	u, err := url.Parse(pageURL)
	if err != nil {
		return nil, fmt.Errorf("browser: url: %w", err)
	}

	doc, err := p.document()
	if err != nil {
		return nil, fmt.Errorf("browser: document: %w", err)
	}

	// last, so a response that fails doesn't sync them
	cookies, err := p.setCookies(keep)
	if err != nil {
		return nil, fmt.Errorf("browser: cookies: %w", err)
	}

	// the body is the DOM as text, not what the server encoded
	header := doc.Header.Clone()
	if header == nil {
		header = make(http.Header)
	}
	header.Del("Content-Encoding")
	header.Del("Content-Length")
	header.Set("Content-Type", "text/html; charset=utf-8")

	// the browser's cookies replace the document's, so a cookie jar around the downloader gets
	// the ones scripts set too
	header.Del("Set-Cookie")
	for _, c := range cookies {
		if v := c.String(); v != "" {
			header.Add("Set-Cookie", v)
		}
	}

	// like the http adapter, the request holds the final url
	r := p.req.Clone(ctx)
	r.URL = u

	return &http.Response{
		Status:        fmt.Sprintf("%d %s", doc.Status, http.StatusText(doc.Status)),
		StatusCode:    doc.Status,
		Proto:         "HTTP/1.1",
		ProtoMajor:    1,
		ProtoMinor:    1,
		Header:        header,
		Body:          io.NopCloser(bytes.NewReader(html)),
		ContentLength: int64(len(html)),
		Request:       r,
	}, nil
}

// setCookies are the cookies the response sets, the ones the context changed when the driver is a
// CookieSyncer, else all the page's
func (p *Page) setCookies(keep bool) ([]*http.Cookie, error) {
	if p.cookies != nil {
		return p.cookies.pull(p.ctx, p.driver, p.driver.(CookieSyncer), p.req, *p.had, keep)
	}

	cookies, err := p.driver.Cookies(p.ctx)
	if err != nil {
		return nil, err
	}

	host := keyHost(p.req.URL)
	for _, c := range cookies {
		// a host only cookie of the request's host stays one, the jar takes no Domain for an IP.
		// The ones of other hosts keep theirs, so the jar drops them.
		if keyDomain(c.Domain) == host {
			c.Domain = ""
		}
	}
	return cookies, nil
}

// document is the main document's response now, the page may have navigated by itself
func (p *Page) document() (*Document, error) {
	dt, ok := p.driver.(DocumentTracker)
	if !ok {
		return p.doc, nil
	}

	doc, err := dt.Document(p.ctx)
	if err != nil {
		return nil, err
	}

	if doc == nil {
		return p.doc, nil
	}

	return doc, nil
}

// acquire returns the backend, opened on first use, and the session of the jar and proxy, nil
// without a jar or on a shared backend. ended are the sessions closed to make room, for the caller
// to end.
func (p *Pool) acquire(ctx context.Context, jar, proxy string) (_ *backend, _ *session, ended []string, _ error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.bound && jar != p.jar {
		return nil, nil, nil, core.Permanent(fmt.Errorf("browser: the shared browser renders for cookie jar %q, use a downloader per jar", p.jar))
	}

	if p.closed {
		return nil, nil, nil, core.Permanent(errClosed)
	}

	// they can't both hold its profile, the wait isn't the page's time
	if p.backend == nil && p.closing != nil {
		return nil, nil, nil, errBusy
	}

	// a failed open isn't kept, the next render tries again
	if p.backend == nil {
		be, err := p.driver.Open(ctx)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("browser: failed to open: %w", err)
		}

		p.backend = &backend{
			Backend:  be,
			sessions: make(map[string]*session),
			done:     make(chan struct{}),
		}

		// the profile keeps what the one before agreed on with the jar
		if sb, ok := be.(SharedBackend); ok && sb.Shared() {
			if p.cookies == nil {
				p.cookies = newCookieSync()
				p.cookies.shared = true
			}
			p.backend.cookies = p.cookies
		}
	}

	// the first render binds a shared browser to its jar
	b := p.backend
	if b.cookies != nil && !p.bound {
		p.jar = jar
		p.bound = true
	}

	b.pages++
	b.inflight++

	// the next render opens a new one, this one is closed after its last page
	if p.opts.RetireAfter > 0 && b.pages >= p.opts.RetireAfter {
		b.retired = true
		p.backend = nil
		if b.cookies != nil {
			p.closing = b
		}
	}

	if jar == "" || b.cookies != nil {
		return b, nil, nil, nil
	}

	key := jar + "\x00" + proxy
	s, ok := b.sessions[key]
	if !ok {
		ended = p.evict(b)
		p.sessionID++
		s = &session{
			id:      strconv.Itoa(p.sessionID),
			cookies: newCookieSync(),
		}
		b.sessions[key] = s
	}
	s.inflight++
	return b, s, ended, nil
}

// wait waits for a retired shared browser to close
func (p *Pool) wait(ctx context.Context) error {
	p.mu.Lock()
	closing := p.closing
	p.mu.Unlock()

	if closing == nil {
		return nil
	}

	select {
	case <-closing.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// evict drops the idle sessions unused for SessionIdle, then the least recently used idle ones
// to make room for one more. p.mu must be held.
func (p *Pool) evict(b *backend) []string {
	var idle []string
	for key, s := range b.sessions {
		if s.inflight == 0 {
			idle = append(idle, key)
		}
	}
	slices.SortFunc(idle, func(x, y string) int {
		return cmp.Compare(b.sessions[x].used, b.sessions[y].used)
	})

	var ended []string
	cutoff := time.Now().Add(-p.opts.SessionIdle)
	for _, key := range idle {
		s := b.sessions[key]
		if s.lastUsed.After(cutoff) && len(b.sessions) < p.opts.MaxSessions {
			break
		}
		delete(b.sessions, key)
		ended = append(ended, s.id)
	}
	return ended
}

func (p *Pool) release(b *backend, s *session) {
	p.mu.Lock()
	b.inflight--
	if s != nil {
		p.uses++
		s.inflight--
		s.lastUsed = time.Now()
		s.used = p.uses
	}
	done := b.retired && b.inflight == 0
	// close it in the background so the render doesn't wait, Close waits for it
	background := done && !p.closed && p.shutting == nil
	if background {
		p.shutting = b
		go p.shut(b)
	}
	p.mu.Unlock()

	// Close already returned or another one is still closing, close it here
	if done && !background {
		p.shut(b)
	}
}

// shut closes a retired backend after its last page, then a shared one's successor can open
func (p *Pool) shut(b *backend) error {
	err := b.Close()
	if b.cookies != nil {
		b.cookies.restart(err == nil)
	}

	p.mu.Lock()
	if p.closing == b {
		p.closing = nil
	}
	if p.shutting == b {
		p.shutting = nil
	}
	p.mu.Unlock()

	b.closeErr = err
	close(b.done)
	return err
}

// Close closes the browser, a page still rendering closes it when done. A shared browser's Close waits
// for that, its profile is free and has its cookies once Close returned. It also waits for a retired
// browser that's still closing.
func (p *Pool) Close() error {
	p.mu.Lock()
	p.closed = true
	b := p.backend
	p.backend = nil
	if b != nil {
		b.retired = true
		if b.inflight > 0 {
			if b.cookies != nil {
				p.closing = b
			}
			b = nil
		}
	}
	wait := p.closing
	shutting := p.shutting
	p.mu.Unlock()

	var err error
	switch {
	case b != nil:
		err = p.shut(b)
	case wait != nil:
		<-wait.done
		err = wait.closeErr
	}

	if shutting != nil {
		<-shutting.done
	}
	return err
}

var _ downloader.IConcurrencyLimiter = (*Pool)(nil)

// MaxConcurrency is max_pages, goscrapy gives the pool that many workers of its own,
// so other requests don't wait behind renders
func (p *Pool) MaxConcurrency() int { return p.opts.MaxPages }

func (p *Pool) Name() string { return "browser" }

func (p *Pool) Snapshot() stats.ComponentSnapshot {
	return Stats{
		Rendered: p.rendered.Load(),
		Failed:   p.failed.Load(),
		Active:   p.active.Load(),
	}
}
