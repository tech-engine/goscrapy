package downloader

import (
	"errors"
	"fmt"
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
}

// NewRouter binds the named downloaders, then the DOWNLOADER_<NAME> DSNs from env, code wins.
// A nil def uses http.DefaultTransport.
func NewRouter(def http.RoundTripper, named map[string]http.RoundTripper) (*Router, error) {
	if def == nil {
		def = http.DefaultTransport
	}

	r := &Router{
		def:   def,
		named: make(map[string]http.RoundTripper, len(named)),
	}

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
	}

	return r, nil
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
