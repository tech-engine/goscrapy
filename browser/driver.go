package browser

import (
	"context"
	"net/http"
	"net/url"
	"time"

	"github.com/tech-engine/goscrapy/pkg/downloader"
)

// Driver launches or connects to a browser, a pool has one
type Driver interface {
	// Open is called on first use, ctx bounds the open, not the backend's life
	Open(ctx context.Context) (Backend, error)
}

// Backend is an open browser
type Backend interface {
	// NewPage opens a page in a new isolated context, its cookies and storage die with it
	NewPage(ctx context.Context, opts PageOptions) (PageDriver, error)
	Close() error
}

type PageOptions struct {
	// req.Proxy, it may hold user:pass
	Proxy string
	// resource types to block: image, media, font and stylesheet
	Block []string
	// reports whether to keep the response for url, nil keeps none
	Capture func(url string) bool
	// the request's hints, for the driver's own
	Hints map[string]string
}

// PageDriver drives a page, the pool turns the steps into its calls, one at a time
type PageDriver interface {
	// Navigate loads url with the headers and waits for its load event
	Navigate(ctx context.Context, url string, header http.Header) (*Document, error)
	// WaitVisible waits until sel is visible
	WaitVisible(ctx context.Context, sel string) error
	// WaitReady waits until sel is in the DOM
	WaitReady(ctx context.Context, sel string) error
	// WaitIdle waits until no request is in flight for d
	WaitIdle(ctx context.Context, d time.Duration) error
	// Visible reports whether sel is visible now, without waiting
	Visible(ctx context.Context, sel string) (bool, error)
	// Click clicks sel once it's visible
	Click(ctx context.Context, sel string) error
	Type(ctx context.Context, sel, text string) error
	Press(ctx context.Context, key string) error
	Eval(ctx context.Context, js string) error
	// HTML returns the DOM as it is now
	HTML(ctx context.Context) ([]byte, error)
	// Screenshot returns a full page PNG
	Screenshot(ctx context.Context) ([]byte, error)
	// URL returns the page's URL now, after redirects and clicks
	URL(ctx context.Context) (string, error)
	// Captured returns the responses kept so far, waiting for bodies still being read
	Captured(ctx context.Context) ([]Captured, error)
	Close() error
}

// Document is the main document's response
type Document struct {
	Status int
	Header http.Header
}

// Register makes a driver available by its DSN scheme, it's meant to be called from init.
// newDriver gets the DSN without the pool's parameters and checks it, the browser is opened on first use.
func Register(scheme string, newDriver func(dsn *url.URL) (Driver, error)) {
	if newDriver == nil {
		panic("browser: Register driver is nil")
	}

	downloader.Register(scheme, func(dsn *url.URL) (http.RoundTripper, error) {
		opts, rest, err := parseDSN(dsn)
		if err != nil {
			return nil, err
		}

		d, err := newDriver(rest)
		if err != nil {
			return nil, err
		}
		return New(d, opts), nil
	})
}
