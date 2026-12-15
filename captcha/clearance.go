package captcha

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/tech-engine/goscrapy/browser"
	"github.com/tech-engine/goscrapy/pkg/core"
)

const (
	defaultSolveTimeout = 2 * time.Minute
	defaultCooldown     = time.Minute
	defaultSessionIdle  = 30 * time.Minute
)

// ClearanceOpts change Clearance's defaults, a field left empty keeps its default
type ClearanceOpts struct {
	// the solver's name, solver when empty
	Solver string
	// how long a solve can take, 2m when 0
	SolveTimeout time.Duration
	// after a failed clearance, the session's challenged requests fail this long without paying for
	// another solve, 1m when 0
	Cooldown time.Duration
	// drops a session unused this long, 30m when 0
	SessionIdle time.Duration
}

// Clearance is a middleware that passes Cloudflare and AWS WAF challenges in plain HTTP, opts change
// its defaults. Add it first, so it runs inside Retry:
//
//	var MIDDLEWARES = []middlewaremanager.Middleware{
//		captcha.Clearance(),
//		middlewares.Retry(),
//		middlewares.MultiCookieJar,
//	}
//
// A challenged request is solved for its cookies and sent again with them and the user agent they
// were solved with. Later requests with the same downloader, cookie jar, proxy and host reuse them.
// A Cloudflare clearance needs req.Proxy with a static or sticky IP, its cookie only works from the
// IP it was solved from.
//
// A session runs one solve at a time, its other challenged requests wait for it. When the solve
// fails, or the request is still challenged after it, the request fails without a retry, and so do
// the session's challenged requests for the Cooldown, without paying for another solve. Renders are
// left alone, and so is a request whose body can't be sent again.
func Clearance(opts ...ClearanceOpts) func(http.RoundTripper) http.RoundTripper {
	o := ClearanceOpts{
		Solver:       defaultName,
		SolveTimeout: defaultSolveTimeout,
		Cooldown:     defaultCooldown,
		SessionIdle:  defaultSessionIdle,
	}

	// overwrite defaults
	if len(opts) > 0 {
		// lowercased as Bind and Get do, Stats counts by the same name
		if opts[0].Solver != "" {
			o.Solver = strings.ToLower(opts[0].Solver)
		}

		if opts[0].SolveTimeout > 0 {
			o.SolveTimeout = opts[0].SolveTimeout
		}

		if opts[0].Cooldown > 0 {
			o.Cooldown = opts[0].Cooldown
		}

		if opts[0].SessionIdle > 0 {
			o.SessionIdle = opts[0].SessionIdle
		}
	}

	return func(next http.RoundTripper) http.RoundTripper {
		return &clearance{
			next:     next,
			opts:     o,
			sessions: make(map[sessionKey]*session),
		}
	}
}

type clearance struct {
	next http.RoundTripper
	opts ClearanceOpts

	mu       sync.Mutex
	sessions map[sessionKey]*session
}

// a clearance only works from the client and IP it was solved with, so requests share it when all
// of these match
type sessionKey struct {
	downloader string
	jar        string
	proxy      string
	host       string
}

// session holds a clearance, and the solve that gets a new one
type session struct {
	// how long err is kept
	cooldown time.Duration
	// guarded by clearance.mu
	lastUsed time.Time

	mu sync.Mutex
	// nil before the first solve
	pass    *pass
	solving *solving
	// the last failure and when, kept for cooldown
	err      error
	failedAt time.Time
}

// pass is the cookies and user agent a session's requests are sent with, it's replaced, never changed
type pass struct {
	cookies   []*http.Cookie
	userAgent string
	// the kind of the challenge it passes
	kind string
}

// solving is a running solve, its waiters read its result once done is closed
type solving struct {
	done    chan struct{}
	pass    *pass
	err     error
	waiters int
	cancel  context.CancelFunc
}

func (c *clearance) RoundTrip(req *http.Request) (*http.Response, error) {
	key := keyOf(req)

	s := c.session(key, false)

	var carried *pass
	if s != nil {
		carried = s.current()
	}

	sent := with(req, req.Body, carried)

	resp, err := c.next.RoundTrip(sent)
	if err != nil || browser.Rendered(resp) {
		return resp, err
	}

	if s != nil {
		s.update(resp)
	}

	if !challenged(resp.Header) {
		if carried != nil {
			counter(c.opts.Solver, carried.kind).reused.Add(1)
		}

		return resp, nil
	}

	if carried != nil {
		counter(c.opts.Solver, carried.kind).challenged.Add(1)
	}

	// the body can't be sent again, so the spider gets the challenge as is
	if req.GetBody == nil && req.Body != nil && req.Body != http.NoBody {
		return resp, nil
	}

	// close it before the solve, the attempt's timeout runs until the body is closed
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxPage))
	resp.Body.Close()
	if err != nil {
		return nil, err
	}

	site := siteOf(sent)
	t := challenge(site, resp.Header, body)

	if s == nil {
		s = c.session(key, true)
	}

	p, err := s.renew(req.Context(), carried, func(ctx context.Context) (*pass, error) {
		return c.solve(ctx, t, site)
	})
	if err != nil {
		return nil, err
	}

	again := req.Body
	if req.GetBody != nil {
		again, err = req.GetBody()
		if err != nil {
			return nil, err
		}
	}

	resp, err = c.next.RoundTrip(with(req, again, p))
	if err != nil {
		return nil, err
	}

	s.update(resp)

	if challenged(resp.Header) {
		resp.Body.Close()
		counter(c.opts.Solver, p.kind).challenged.Add(1)

		err := core.Permanent(fmt.Errorf("captcha: still a %s with its clearance", t.Kind()))
		s.fail(p, err)

		return nil, err
	}

	return resp, nil
}

// keyOf returns the key of req's session
func keyOf(req *http.Request) sessionKey {
	key := sessionKey{
		downloader: "default",
		host:       strings.ToLower(req.URL.Host),
	}

	ctx := req.Context()
	if name, _ := core.ExtractCtxValue(ctx, "GOSDownloader").(string); name != "" {
		key.downloader = name
	}

	key.jar, _ = core.ExtractCtxValue(ctx, "GOSCookieJarKey").(string)
	key.proxy, _ = core.ExtractCtxValue(ctx, "GOSProxy").(string)

	return key
}

// session returns key's session, a new one when there's none and create is true
func (c *clearance) session(key sessionKey, create bool) *session {
	c.mu.Lock()
	defer c.mu.Unlock()

	s, ok := c.sessions[key]
	if !ok && create {
		// only a new session grows the map, so evict here
		c.evictIdle()

		s = &session{
			cooldown: c.opts.Cooldown,
		}
		c.sessions[key] = s
	}

	if s != nil {
		s.lastUsed = time.Now()
	}

	return s
}

// evictIdle drops the sessions unused for SessionIdle and not solving, c.mu must be held
func (c *clearance) evictIdle() {
	for key, s := range c.sessions {
		s.mu.Lock()
		solving := s.solving != nil
		s.mu.Unlock()

		if !solving && time.Since(s.lastUsed) > c.opts.SessionIdle {
			delete(c.sessions, key)
		}
	}
}

// solve gets the cookies that pass t from the solver
func (c *clearance) solve(ctx context.Context, t Task, site Site) (*pass, error) {
	if _, ok := t.(CloudflareChallenge); ok && site.Proxy == "" {
		return nil, core.Permanent(fmt.Errorf("%w, a Cloudflare clearance needs req.Proxy, its cookie only works from the IP it was solved from", ErrInvalidTask))
	}

	s, err := Get(c.opts.Solver)
	if err != nil {
		return nil, core.Permanent(err)
	}

	ctx, cancel := context.WithTimeout(ctx, c.opts.SolveTimeout)
	defer cancel()

	sol, err := s.Solve(ctx, t)
	if err != nil {
		return nil, core.Permanent(fmt.Errorf("%s: %w", t.Kind(), err))
	}

	cookies := slices.DeleteFunc(slices.Clone(sol.Cookies), func(c *http.Cookie) bool {
		return c == nil || c.Name == ""
	})
	if len(cookies) == 0 {
		return nil, core.Permanent(fmt.Errorf("%s: the solver answered no cookies", t.Kind()))
	}

	return &pass{
		cookies: cookies,
		// the service's when it says, it may solve with its own
		userAgent: cmp.Or(sol.UserAgent, site.UserAgent),
		kind:      t.Kind(),
	}, nil
}

func (s *session) current() *pass {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.pass
}

// renew returns a pass to replace carried, the one the request was sent with. The session's own is
// used when it's newer, else the request joins the session's solve, or starts it. A failure within
// the cooldown is returned without solving.
func (s *session) renew(ctx context.Context, carried *pass, solve func(context.Context) (*pass, error)) (*pass, error) {
	s.mu.Lock()

	if s.pass != nil && s.pass != carried {
		p := s.pass
		s.mu.Unlock()

		return p, nil
	}

	sv := s.solving
	if sv == nil {
		if s.err != nil && time.Since(s.failedAt) < s.cooldown {
			err := s.err
			s.mu.Unlock()

			return nil, err
		}

		sv = s.start(ctx, solve)
	}

	sv.waiters++
	s.mu.Unlock()

	select {
	case <-sv.done:
		return sv.pass, sv.err

	case <-ctx.Done():
		s.mu.Lock()
		sv.waiters--

		// the last to leave cancels it, the next challenge starts another
		if sv.waiters == 0 {
			sv.cancel()

			if s.solving == sv {
				s.solving = nil
			}
		}
		s.mu.Unlock()

		return nil, ctx.Err()
	}
}

// start runs solve in the background, s.mu must be held. It ignores ctx's cancel, so the solve goes
// on for the other waiters when the request that started it leaves.
func (s *session) start(ctx context.Context, solve func(context.Context) (*pass, error)) *solving {
	ctx, cancel := context.WithCancel(context.WithoutCancel(ctx))

	sv := &solving{
		done:   make(chan struct{}),
		cancel: cancel,
	}
	s.solving = sv

	go func() {
		defer cancel()

		p, err := solve(ctx)

		s.mu.Lock()
		defer s.mu.Unlock()

		if s.solving == sv {
			s.solving = nil
		}

		switch {
		case err == nil:
			s.pass = p
			s.err = nil

		// its waiters all left, that isn't a failure
		case !errors.Is(ctx.Err(), context.Canceled):
			s.err = err
			s.failedAt = time.Now()
		}

		sv.pass = p
		sv.err = err
		close(sv.done)
	}()

	return sv
}

// fail drops p when it's still the session's, and keeps err for the cooldown
func (s *session) fail(p *pass, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	// a newer pass may still work
	if s.pass != p {
		return
	}

	s.pass = nil
	s.err = err
	s.failedAt = time.Now()
}

// update applies the pass cookies resp sets, the server may renew or delete them
func (s *session) update(resp *http.Response) {
	set := resp.Cookies()
	if len(set) == 0 {
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.pass == nil {
		return
	}

	cookies := slices.Clone(s.pass.cookies)
	var changed bool

	for _, c := range set {
		i := slices.IndexFunc(cookies, func(own *http.Cookie) bool {
			return own.Name == c.Name
		})
		if i < 0 {
			continue
		}

		switch {
		case c.MaxAge < 0 || (!c.Expires.IsZero() && c.Expires.Before(time.Now())):
			cookies = slices.Delete(cookies, i, i+1)
		case c.Value != cookies[i].Value:
			cookies[i] = c
		default:
			continue
		}

		changed = true
	}

	if !changed {
		return
	}

	// the server deleted them all, so the clearance is over
	if len(cookies) == 0 {
		s.pass = nil
		return
	}

	s.pass = &pass{
		cookies:   cookies,
		userAgent: s.pass.userAgent,
		kind:      s.pass.kind,
	}
}

// has says p has a cookie named name
func (p *pass) has(name string) bool {
	return slices.ContainsFunc(p.cookies, func(c *http.Cookie) bool {
		return c.Name == name
	})
}

// with returns a clone of req with body and p's cookies and user agent, req is left as it is
func with(req *http.Request, body io.ReadCloser, p *pass) *http.Request {
	if p == nil && body == req.Body {
		return req
	}

	out := req.Clone(req.Context())
	out.Body = body

	if p == nil {
		return out
	}

	if out.Header == nil {
		out.Header = make(http.Header)
	}

	// p's cookies replace the request's cookies of the same name
	var kept []string
	for _, line := range out.Header.Values("Cookie") {
		for part := range strings.SplitSeq(line, ";") {
			part = strings.TrimSpace(part)
			name, _, _ := strings.Cut(part, "=")

			if part != "" && !p.has(strings.TrimSpace(name)) {
				kept = append(kept, part)
			}
		}
	}

	out.Header.Del("Cookie")
	if len(kept) > 0 {
		out.Header.Set("Cookie", strings.Join(kept, "; "))
	}

	for _, c := range p.cookies {
		out.AddCookie(c)
	}

	if p.userAgent != "" {
		out.Header.Set("User-Agent", p.userAgent)
	}

	return out
}
