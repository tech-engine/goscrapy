package middlewares

import (
	"net/http"
	"sync"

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

	if len(reqCookies) > 0 {
		// cloned, req may be sent again, e.g. by a Retry around the jar.
		// A browser takes the cookies with their attributes from GOSCookies
		req = req.Clone(core.InjectCtxValue(req.Context(), "GOSCookies", reqCookies))
	}

	for _, rc := range reqCookies {
		req.AddCookie(rc)
	}

	// It is in this step Headers are normalized and sent out.
	resp, err := next.RoundTrip(req)

	if resp != nil {
		// update cookies
		jar.SetCookies(req.URL, resp.Cookies())
	}

	return resp, err
}
