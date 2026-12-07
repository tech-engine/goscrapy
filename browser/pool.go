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
)

var errClosed = errors.New("browser: pool closed")

// Options apply to every render, the DSN sets them with max_pages, page_timeout, retire_after and block
type Options struct {
	// pages rendering at once, 4 when 0
	MaxPages int
	// render budget when the spec has none, 45s when 0
	PageTimeout time.Duration
	// reopens the browser after this many pages, against memory growth, 0 never
	RetireAfter int
	// resource types blocked for every render
	Block []string
}

// Pool renders requests in pages of a browser it opens on first use. It's a downloader,
// the ones opened from DOWNLOADER_<NAME> are closed by goscrapy, the rest by the caller.
type Pool struct {
	driver Driver
	opts   Options
	slots  chan struct{}

	mu      sync.Mutex
	backend *backend
	closed  bool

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
	if req.Body != nil {
		req.Body.Close()
	}

	if req.Method != http.MethodGet {
		return nil, core.Permanent(fmt.Errorf("%w method %s", ErrUnsupported, req.Method))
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

	p.active.Add(1)
	defer p.active.Add(-1)

	ctx, cancel := context.WithTimeout(req.Context(), cmp.Or(s.Timeout, p.opts.PageTimeout))
	defer cancel()

	resp, err := p.render(ctx, req, s, block)
	if err != nil {
		p.failed.Add(1)
		return nil, err
	}

	p.rendered.Add(1)
	return resp, nil
}

func (p *Pool) render(ctx context.Context, req *http.Request, s spec, block []string) (*http.Response, error) {
	b, err := p.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer p.release(b)

	opts := PageOptions{Block: block}
	opts.Proxy, _ = core.ExtractCtxValue(req.Context(), "GOSProxy").(string)
	opts.Hints, _ = core.ExtractCtxValue(req.Context(), "GOSHints").(map[string]string)

	if len(s.Capture) > 0 {
		opts.Capture = func(u string) bool {
			return slices.ContainsFunc(s.Capture, func(glob string) bool { return match(glob, u) })
		}
	}

	page, err := b.NewPage(ctx, opts)
	if err != nil {
		return nil, fmt.Errorf("browser: failed to open page: %w", err)
	}
	defer page.Close()

	doc, err := page.Navigate(ctx, req.URL.String(), req.Header)
	if err != nil {
		return nil, fmt.Errorf("browser: navigate: %w", err)
	}

	res := &Result{}
	for i, st := range s.Steps {
		if err := st.run(ctx, page, res); err != nil {
			return nil, fmt.Errorf("browser: step %d %s: %w", i+1, st.Do, err)
		}
	}

	html, err := page.HTML(ctx)
	if err != nil {
		return nil, fmt.Errorf("browser: html: %w", err)
	}

	pageURL, err := page.URL(ctx)
	if err != nil {
		return nil, fmt.Errorf("browser: url: %w", err)
	}

	u, err := url.Parse(pageURL)
	if err != nil {
		return nil, fmt.Errorf("browser: url: %w", err)
	}

	if res.Captured, err = page.Captured(ctx); err != nil {
		return nil, fmt.Errorf("browser: captured: %w", err)
	}

	// the body is the DOM as text, not what the server encoded
	header := doc.Header.Clone()
	if header == nil {
		header = make(http.Header)
	}
	header.Del("Content-Encoding")
	header.Del("Content-Length")
	header.Set("Content-Type", "text/html; charset=utf-8")

	// like the http adapter, the request holds the final url
	r := req.Clone(context.WithValue(req.Context(), resultKey{}, res))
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

func (st step) run(ctx context.Context, page PageDriver, res *Result) error {
	switch st.Do {
	case "wait_for":
		return page.WaitVisible(ctx, st.Selector)
	case "wait_ready":
		return page.WaitReady(ctx, st.Selector)
	case "wait_idle":
		return page.WaitIdle(ctx, idleTime)
	case "sleep":
		select {
		case <-time.After(st.Duration):
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	case "click":
		if st.Optional {
			visible, err := page.Visible(ctx, st.Selector)
			if err != nil || !visible {
				return err
			}
		}
		return page.Click(ctx, st.Selector)
	case "type":
		return page.Type(ctx, st.Selector, st.Text)
	case "press":
		return page.Press(ctx, st.Text)
	case "scroll_down":
		for range st.Times {
			if err := page.Eval(ctx, scrollJS); err != nil {
				return err
			}
			if err := page.WaitIdle(ctx, idleTime); err != nil {
				return err
			}
		}
		return nil
	case "eval":
		return page.Eval(ctx, st.Text)
	case "screenshot":
		png, err := page.Screenshot(ctx)
		if err != nil {
			return err
		}
		res.Screenshots = append(res.Screenshots, png)
		return nil
	}
	return fmt.Errorf("%w step %q", ErrUnsupported, st.Do)
}

func (p *Pool) acquire(ctx context.Context) (*backend, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.closed {
		return nil, core.Permanent(errClosed)
	}

	// a failed open isn't kept, the next render tries again
	if p.backend == nil {
		be, err := p.driver.Open(ctx)
		if err != nil {
			return nil, fmt.Errorf("browser: failed to open: %w", err)
		}
		p.backend = &backend{Backend: be}
	}

	b := p.backend
	b.pages++
	b.inflight++

	// the next render opens a new one, this one is closed after its last page
	if p.opts.RetireAfter > 0 && b.pages >= p.opts.RetireAfter {
		b.retired = true
		p.backend = nil
	}
	return b, nil
}

func (p *Pool) release(b *backend) {
	p.mu.Lock()
	b.inflight--
	done := b.retired && b.inflight == 0
	p.mu.Unlock()

	if done {
		b.Close()
	}
}

// Close closes the browser, a page still rendering closes it when done
func (p *Pool) Close() error {
	p.mu.Lock()
	p.closed = true
	b := p.backend
	p.backend = nil
	if b != nil {
		b.retired = true
		if b.inflight > 0 {
			b = nil
		}
	}
	p.mu.Unlock()

	if b == nil {
		return nil
	}
	return b.Close()
}

func (p *Pool) Name() string { return "browser" }

func (p *Pool) Snapshot() stats.ComponentSnapshot {
	return Stats{
		Rendered: p.rendered.Load(),
		Failed:   p.failed.Load(),
		Active:   p.active.Load(),
	}
}
