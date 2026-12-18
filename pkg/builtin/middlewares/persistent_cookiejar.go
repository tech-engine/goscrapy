package middlewares

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tech-engine/goscrapy/pkg/core"
	"github.com/tech-engine/goscrapy/pkg/middlewaremanager"
)

// ICookieStore keeps named cookie jars between runs, e.g. in files or Redis
type ICookieStore interface {
	// Load returns what Save stored for jar, nil when nothing was
	Load(ctx context.Context, jar string) ([]byte, error)
	Save(ctx context.Context, jar string, data []byte) error
}

type CookieJarOpts struct {
	// saves the jars that changed this often, 1m when 0, -1 only when the app stops
	SaveEvery time.Duration
	// drops the cookies without an expiry when saving, as a browser does when it exits
	DropSession bool
}

// a save doesn't wait longer for the store
const cookieSaveTimeout = 30 * time.Second

// PersistentCookieJar is MultiCookieJar with the jars kept in store between runs. A jar is loaded on
// its first request, then saved while it changes and when the app stops. A jar that fails to load
// fails its requests and isn't saved, so what the store holds isn't overwritten. Processes sharing
// a store overwrite each other's saves of a jar.
func PersistentCookieJar(store ICookieStore, opts ...CookieJarOpts) middlewaremanager.Middleware {
	return func(next http.RoundTripper) http.RoundTripper {
		p := &persistentCookieJar{
			next:  next,
			store: store,
			jars:  make(map[string]*storedJar),
		}

		if len(opts) > 0 {
			p.opts = opts[0]
		}

		if p.opts.SaveEvery == 0 {
			p.opts.SaveEvery = time.Minute
		}

		return p
	}
}

type persistentCookieJar struct {
	next  http.RoundTripper
	store ICookieStore
	opts  CookieJarOpts

	mu   sync.Mutex
	jars map[string]*storedJar
	// stops the saves, nil when they aren't running
	stop chan struct{}
	done chan struct{}
}

type storedJar struct {
	// held while loading, so a slow load holds up only its own jar
	mu  sync.Mutex
	jar atomic.Pointer[cookieJar]
}

func (p *persistentCookieJar) RoundTrip(req *http.Request) (*http.Response, error) {
	name, _ := core.ExtractCtxValue(req.Context(), "GOSCookieJarKey").(string)

	jar, err := p.jar(req.Context(), name)
	if err != nil {
		// RoundTrip must close the body, even on errors
		if req.Body != nil {
			req.Body.Close()
		}
		return nil, err
	}

	return sendWithJar(p.next, jar, req)
}

// jar returns the named jar, loading it on its first use
func (p *persistentCookieJar) jar(ctx context.Context, name string) (*cookieJar, error) {
	p.mu.Lock()
	s, ok := p.jars[name]
	if !ok {
		s = &storedJar{}
		p.jars[name] = s
	}

	if p.stop == nil && p.opts.SaveEvery > 0 {
		p.stop = make(chan struct{})
		p.done = make(chan struct{})
		go p.saveEvery(p.stop, p.done)
	}
	p.mu.Unlock()

	if jar := s.jar.Load(); jar != nil {
		return jar, nil
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	// loaded while we waited
	if jar := s.jar.Load(); jar != nil {
		return jar, nil
	}

	data, err := p.store.Load(ctx, name)
	if err != nil {
		return nil, fmt.Errorf("cookie jar %q: %w", name, err)
	}

	jar := newCookieJar()
	if data != nil {
		if err := jar.load(data); err != nil {
			return nil, fmt.Errorf("cookie jar %q: %w", name, err)
		}
	}

	s.jar.Store(jar)
	return jar, nil
}

func (p *persistentCookieJar) saveEvery(stop, done chan struct{}) {
	defer close(done)

	t := time.NewTicker(p.opts.SaveEvery)
	defer t.Stop()

	for {
		select {
		case <-stop:
			return
		case <-t.C:
			ctx, cancel := context.WithTimeout(context.Background(), cookieSaveTimeout)
			// a jar that failed to save is saved again on the next tick
			p.save(ctx)
			cancel()
		}
	}
}

// save saves the jars that changed since their last save
func (p *persistentCookieJar) save(ctx context.Context) error {
	p.mu.Lock()
	jars := maps.Clone(p.jars)
	p.mu.Unlock()

	var errs []error
	for name, s := range jars {
		// not loaded, or failed to
		jar := s.jar.Load()
		if jar == nil {
			continue
		}

		data, ok, err := jar.saved(p.opts.DropSession)
		if err == nil && ok {
			if err = p.store.Save(ctx, name, data); err != nil {
				jar.unsaved()
			}
		}

		if err != nil {
			errs = append(errs, fmt.Errorf("cookie jar %q: %w", name, err))
		}
	}

	return errors.Join(errs...)
}

// Close stops the saves and saves the jars that changed
func (p *persistentCookieJar) Close() error {
	p.mu.Lock()
	stop, done := p.stop, p.done
	p.stop, p.done = nil, nil
	p.mu.Unlock()

	if stop != nil {
		close(stop)
		<-done
	}

	ctx, cancel := context.WithTimeout(context.Background(), cookieSaveTimeout)
	defer cancel()

	return p.save(ctx)
}
