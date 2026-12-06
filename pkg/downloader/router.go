package downloader

import (
	"errors"
	"fmt"
	"io"
	"iter"
	"maps"
	"net/http"
	"os"
	"strings"

	"github.com/tech-engine/goscrapy/pkg/core"
)

var ErrUnknownDownloader = errors.New("unknown downloader")

// requests without a downloader use it, so it can't be bound
const defaultName = "default"

// Router sends each request to the downloader named with req.Downloader, the rest go to the default one
type Router struct {
	def   http.RoundTripper
	named map[string]http.RoundTripper
	// opened from env, so the router closes them
	opened []io.Closer
}

// NewRouter binds the named downloaders, then the DOWNLOADER_<NAME> DSNs from env, code wins.
// A nil def uses http.DefaultTransport.
func NewRouter(def http.RoundTripper, named map[string]http.RoundTripper) (_ *Router, err error) {
	if def == nil {
		def = http.DefaultTransport
	}

	r := &Router{
		def:   def,
		named: make(map[string]http.RoundTripper, len(named)),
	}

	defer func() {
		if err != nil {
			r.Close()
		}
	}()

	for name, rt := range named {
		name = strings.ToLower(name)
		if name == defaultName {
			return nil, fmt.Errorf("downloader: %q is reserved, set Config.Client instead", name)
		}
		r.named[name] = rt
	}

	for _, kv := range os.Environ() {
		key, dsn, _ := strings.Cut(kv, "=")
		name, ok := strings.CutPrefix(key, "DOWNLOADER_")
		if !ok || name == "" || dsn == "" {
			continue
		}

		name = strings.ToLower(name)
		if name == defaultName {
			return nil, fmt.Errorf("downloader: %s is reserved, set Config.Client instead", key)
		}

		if _, ok := r.named[name]; ok {
			continue
		}

		rt, err := Open(dsn)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", key, err)
		}
		r.named[name] = rt

		if c, ok := rt.(io.Closer); ok {
			r.opened = append(r.opened, c)
		}
	}

	return r, nil
}

// Named returns the named downloaders, the default one isn't included
func (r *Router) Named() iter.Seq2[string, http.RoundTripper] {
	return maps.All(r.named)
}

// Close closes the downloaders opened from DOWNLOADER_<NAME>, the ones bound in code are left to the caller
func (r *Router) Close() error {
	var errs []error
	for _, c := range r.opened {
		errs = append(errs, c.Close())
	}
	r.opened = nil
	return errors.Join(errs...)
}

func (r *Router) RoundTrip(req *http.Request) (*http.Response, error) {
	name, _ := core.ExtractCtxValue(req.Context(), "GOSDownloader").(string)
	if name == "" || name == defaultName {
		return r.def.RoundTrip(req)
	}

	rt, ok := r.named[name]
	if !ok {
		// RoundTrip must close the body, even on errors
		if req.Body != nil {
			req.Body.Close()
		}
		// never the default, it may not do what the request needs
		return nil, core.Permanent(fmt.Errorf("%w %q", ErrUnknownDownloader, name))
	}

	return rt.RoundTrip(req)
}
