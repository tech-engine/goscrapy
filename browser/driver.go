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
	// NewPage opens a page in a new isolated context, its cookies and storage die with it,
	// or in the context of opts.Session, which lasts until EndSession
	NewPage(ctx context.Context, opts PageOptions) (PageDriver, error)
	// EndSession closes a session's context, the pool calls it once no page of the session is open
	EndSession(ctx context.Context, session string) error
	Close() error
}

// SharedBackend is a Backend that can render every page in the browser's own context, e.g. a profile's
// kept between runs. When Shared reports true the pool opens no sessions on it, max_sessions and
// session_idle don't apply, and its renders take one cookie jar, the first one's. Its pages have the
// browser's proxy, NewPage fails for another. The next one opens once Close returned, so Close mustn't
// hang. It has the cookies this one had, the pool doesn't set them again, so Close fails when the browser
// didn't close cleanly and may have lost some.
type SharedBackend interface {
	Shared() bool
}

type PageOptions struct {
	// names the context the page shares with the other pages of a session, empty for a context of
	// its own, or on a shared backend. A session has one proxy, and its name isn't used again after
	// EndSession.
	Session string
	// req.Proxy, it may hold user:pass
	Proxy string
	// resource types to block: image, media, font and stylesheet
	Block []string
	// reports whether to keep the response for url, nil keeps none
	Capture func(url string) bool
	// the request's hints, for the driver's own
	Hints map[string]string
	// the cookie jar's cookies for the url with their attributes, Domain has a leading dot for a
	// domain cookie and is empty for a host only one. The Cookie header has them too, but not for a
	// CookieSyncer, the pool sets them itself.
	Cookies []*http.Cookie
}

// PageDriver drives a page, the pool turns the steps into its calls, one at a time
type PageDriver interface {
	// Navigate loads url with the method, headers and body, and waits for its load event.
	// A method it can't send fails with ErrUnsupported, wrapped with core.Permanent.
	Navigate(ctx context.Context, method, url string, header http.Header, body []byte) (*Document, error)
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
	// Eval returns the result as JSON, nothing for undefined
	Eval(ctx context.Context, js string) ([]byte, error)
	// HTML returns the DOM as it is now
	HTML(ctx context.Context) ([]byte, error)
	// Screenshot returns a full page PNG
	Screenshot(ctx context.Context) ([]byte, error)
	// URL returns the page's URL now, after redirects and clicks
	URL(ctx context.Context) (string, error)
	// Captured returns the responses kept so far, waiting for bodies still being read
	Captured(ctx context.Context) ([]Captured, error)
	// Cookies returns the cookies of the page and its frames, with Domain as the browser has it:
	// a leading dot for a domain cookie, none for a host only one
	Cookies(ctx context.Context) ([]*http.Cookie, error)
	Close() error
}

// InitScripter is a PageDriver that runs js in every document of the page before the document's own.
// The pool calls it before Navigate, without it a render with init scripts fails with ErrUnsupported.
type InitScripter interface {
	AddInitScript(ctx context.Context, js string) error
}

// URLBlocker is a PageDriver that fails the page's requests whose URL matches a glob, see Match.
// The pool calls it before Navigate, without it a render that blocks URLs fails with ErrUnsupported.
type URLBlocker interface {
	BlockURLs(ctx context.Context, globs []string) error
}

// DocumentTracker is a PageDriver that follows the main document, also when the page navigates by
// itself, e.g. a challenge page that reloads once passed. A render has the status and headers of the
// document it ends on, without it the last Navigate's.
type DocumentTracker interface {
	// Document returns the main document's response, nil for a document that has none, e.g. about:blank
	Document(ctx context.Context) (*Document, error)
}

// CookieSyncer is a PageDriver that sets and reads its context's cookies, so the pool keeps them and the
// cookie jar in step: before Navigate it sets what the jar changed, after the render the jar gets what
// the page changed, deleted ones too. Without it the jar's cookies go with the Cookie header and
// PageOptions.Cookies, and a render has all the page's cookies.
type CookieSyncer interface {
	// SetCookies sets cookies for u with their attributes, Domain as Cookies has it, empty for a host
	// only one. One with MaxAge < 0 is deleted. One the browser refuses isn't set, it isn't an error.
	// A browser with more than one copy of a cookie, e.g. partitioned and not, keeps the one set, all
	// of them when it refuses it.
	SetCookies(ctx context.Context, u string, cookies []*http.Cookie) error
	// CookiesFor returns the context's cookies sent to the urls, like Cookies
	CookiesFor(ctx context.Context, urls []string) ([]*http.Cookie, error)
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
