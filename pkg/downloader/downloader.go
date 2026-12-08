package downloader

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sync"
)

// Factory creates a downloader from its DSN, e.g. azuretls://?profile=firefox
type Factory func(dsn *url.URL) (http.RoundTripper, error)

// IConcurrencyLimiter is implemented by a named downloader that runs at most MaxConcurrency requests
// at once, e.g. a browser with that many pages. Its requests get that many workers of their own,
// so they don't hold the workers other requests need while they wait.
type IConcurrencyLimiter interface {
	MaxConcurrency() int
}

var (
	mu        sync.RWMutex
	factories = make(map[string]Factory)
)

// Register makes a downloader available by its DSN scheme, it's meant to be called from init
func Register(scheme string, f Factory) {
	mu.Lock()
	defer mu.Unlock()

	if f == nil {
		panic("downloader: Register factory is nil")
	}

	if _, dup := factories[scheme]; dup {
		panic("downloader: Register called twice for " + scheme)
	}

	factories[scheme] = f
}

// Open creates a downloader with the factory registered for the DSN scheme
func Open(dsn string) (http.RoundTripper, error) {
	u, err := url.Parse(dsn)
	if err != nil {
		// the dsn is left out as it may hold credentials
		return nil, fmt.Errorf("downloader: invalid dsn: %w", errors.Unwrap(err))
	}

	mu.RLock()
	f, ok := factories[u.Scheme]
	mu.RUnlock()

	if !ok {
		return nil, fmt.Errorf("downloader: unknown scheme %q (forgotten import?)", u.Scheme)
	}

	return f(u)
}
