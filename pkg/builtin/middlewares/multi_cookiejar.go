package middlewares

import (
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/tech-engine/goscrapy/pkg/core"
	"github.com/tech-engine/goscrapy/pkg/middlewaremanager"
)

type multiCookieJar struct {
	jars map[string]*cookieJar
	mu   sync.RWMutex
}

// NewMultiCookieJar creates a new MultiCookieJar.
func NewMultiCookieJar() *multiCookieJar {
	return &multiCookieJar{
		jars: make(map[string]*cookieJar),
	}
}

// GetCookieJar returns a CookieJar corresponding to a key or create one if key doesn't exist
func (m *multiCookieJar) GetCookieJar(key string) http.CookieJar {
	return m.jar(key)
}

func (m *multiCookieJar) jar(key string) *cookieJar {

	m.mu.Lock()
	defer m.mu.Unlock()
	jar, ok := m.jars[key]

	// in case we don't have a cookie jar based on the key, we create a new one
	if !ok {
		jar = newCookieJar()
	}
	m.jars[key] = jar
	return jar
}

func MultiCookieJar(next http.RoundTripper) http.RoundTripper {
	mCookieJar := NewMultiCookieJar()
	return middlewaremanager.MiddlewareFunc(func(req *http.Request) (*http.Response, error) {
		jarKeyCtx := core.ExtractCtxValue(req.Context(), "GOSCookieJarKey")
		jarKey, _ := jarKeyCtx.(string)
		return sendWithJar(next, mCookieJar.jar(jarKey), req)
	})
}

// sendWithJar sends req with the jar's cookies and keeps the ones the response sets
func sendWithJar(next http.RoundTripper, jar *cookieJar, req *http.Request) (*http.Response, error) {
	// Header keys are received as the client sends them and not normalized.

	reqCookies := jar.sent(req.URL)

	// A browser reads and sets the jar itself through GOSCookieJar, and tells the jar's
	// cookies in the Cookie header apart with GOSCookies
	rj := &requestJar{jar: jar}
	ctx := core.InjectCtxValue(req.Context(), "GOSCookieJar", rj)
	if len(reqCookies) > 0 {
		ctx = core.InjectCtxValue(ctx, "GOSCookies", reqCookies)
	}

	// cloned, req may be sent again, e.g. by a Retry around the jar
	req = req.Clone(ctx)

	for _, rc := range reqCookies {
		req.AddCookie(rc)
	}

	// It is in this step Headers are normalized and sent out.
	resp, err := next.RoundTrip(req)

	if resp != nil {
		// update cookies
		jar.SetCookies(req.URL, rj.notSet(resp.Cookies()))
	}

	return resp, err
}

// requestJar is a request's jar, for a downloader that sets cookies itself, like a browser. The
// response's cookies set through it aren't set again, that would undo a newer one the jar got
// in between.
type requestJar struct {
	jar *cookieJar

	mu  sync.Mutex
	set []*http.Cookie
}

// Cookies returns the cookies the jar sends to u, with the attributes they were set with
func (r *requestJar) Cookies(u *url.URL) []*http.Cookie {
	return r.jar.sent(u)
}

// Loaded returns the cookies the jar loaded from its store that it sends to u, as it loaded them. A
// downloader that keeps cookies of its own, like a browser's profile, can tell from them what the jar
// got in this run.
func (r *requestJar) Loaded(u *url.URL) []*http.Cookie {
	return r.jar.loadedFor(u, time.Now())
}

func (r *requestJar) SetCookies(u *url.URL, cookies []*http.Cookie) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.jar.SetCookies(u, cookies)
	r.set = append(r.set, cookies...)
}

// notSet returns the cookies that weren't set through r
func (r *requestJar) notSet(cookies []*http.Cookie) []*http.Cookie {
	r.mu.Lock()
	defer r.mu.Unlock()

	return slices.DeleteFunc(cookies, func(c *http.Cookie) bool {
		return slices.ContainsFunc(r.set, func(s *http.Cookie) bool {
			return sameCookie(c, s)
		})
	})
}

// sameCookie reports whether a and b are the same cookie with the same value, Set-Cookie drops
// the leading dot of a domain
func sameCookie(a, b *http.Cookie) bool {
	return a.Name == b.Name &&
		a.Value == b.Value &&
		a.Path == b.Path &&
		strings.EqualFold(strings.TrimPrefix(a.Domain, "."), strings.TrimPrefix(b.Domain, "."))
}
