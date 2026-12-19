package cdp

import (
	"context"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	cdpbrowser "github.com/chromedp/cdproto/browser"
	cdproto "github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/remote"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tech-engine/goscrapy/browser"
	"github.com/tech-engine/goscrapy/browser/browsertest"
	"github.com/tech-engine/goscrapy/pkg/builtin/middlewares"
	"github.com/tech-engine/goscrapy/pkg/core"
	"github.com/tech-engine/goscrapy/pkg/middlewaremanager"
)

func TestConformance(t *testing.T) {
	d, err := newLocal(&url.URL{Scheme: "cdp", Host: "local"})
	require.NoError(t, err)

	b, err := d.Open(t.Context())
	if core.IsPermanent(err) {
		t.Skipf("no browser: %v", err)
	}
	require.NoError(t, err)
	require.NoError(t, b.Close())

	browsertest.Run(t, "cdp://local")
}

// the suite connects with cdp+ws to a browser started with a debugging port
func TestConformanceRemote(t *testing.T) {
	// the address chrome prints, a profile dir to read it from can still be written to as the cleanup removes it
	var addr string
	dial := func(ctx context.Context, wsURL string) (chromedp.Transport, error) {
		addr = wsURL
		return remote.DialContext(ctx, wsURL)
	}
	opts := append(chromedp.DefaultExecAllocatorOptions[:], chromedp.WithDialer(dial))

	// cleanups and not defers, the parallel subtests run after this func returns
	allocCtx, allocCancel := chromedp.NewExecAllocator(context.Background(), opts...)
	t.Cleanup(allocCancel)
	ctx, cancel := chromedp.NewContext(allocCtx)
	t.Cleanup(cancel)

	if err := chromedp.Do(ctx); errors.Is(err, exec.ErrNotFound) {
		t.Skipf("no browser: %v", err)
	} else {
		require.NoError(t, err)
	}

	u, err := url.Parse(addr)
	require.NoError(t, err)

	// the bare address, so the driver finds the browser through /json/version
	browsertest.Run(t, "cdp+ws://"+u.Host)
}

func TestSandboxOff(t *testing.T) {
	d, err := newLocal(&url.URL{Scheme: "cdp", Host: "local", RawQuery: "sandbox=false"})
	require.NoError(t, err)

	b, err := d.Open(t.Context())
	if core.IsPermanent(err) {
		t.Skipf("no browser: %v", err)
	}
	require.NoError(t, err)
	defer b.Close()

	// the browser answers this as it runs with --enable-automation
	res, err := cdproto.Call(t.Context(), chromedp.FromContext(b.(*backend).ctx).Browser, cdpbrowser.GetBrowserCommandLine, cdproto.Empty{})
	require.NoError(t, err)
	assert.Contains(t, res.Arguments, "--no-sandbox")
}

// a cross-site iframe runs in a process of its own, so the page never sees its document finish
func TestWaitIdleCrossSiteFrame(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if r.URL.Path == "/frame" {
			fmt.Fprint(w, "<p>frame</p>")
			return
		}

		// localhost is another site than the page's 127.0.0.1
		u, _ := url.Parse(srv.URL)
		fmt.Fprintf(w, `<iframe src="http://localhost:%s/frame"></iframe>`, u.Port())
	}))
	defer srv.Close()

	d, err := newLocal(&url.URL{Scheme: "cdp", Host: "local"})
	require.NoError(t, err)

	b, err := d.Open(t.Context())
	if core.IsPermanent(err) {
		t.Skipf("no browser: %v", err)
	}
	require.NoError(t, err)
	defer b.Close()

	p, err := b.NewPage(t.Context(), browser.PageOptions{})
	require.NoError(t, err)
	defer p.Close()

	_, err = p.Navigate(t.Context(), http.MethodGet, srv.URL, nil, nil)
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	assert.NoError(t, p.WaitIdle(ctx, 500*time.Millisecond))
}

// a session gets the jar's cookies as the jar has them, so Chrome keeps one of each. From the Cookie
// header they went in host only, next to Chrome's domain one, and the login went twice.
func TestJarCookies(t *testing.T) {
	big := strings.Repeat("x", 5000)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/login":
			w.Header().Add("Set-Cookie", "sid=v1; Domain=app.localhost; Path=/; Max-Age=3600; HttpOnly; SameSite=Lax")
		case "/rotate":
			w.Header().Add("Set-Cookie", "sid=v2; Domain=app.localhost; Path=/; Max-Age=3600; HttpOnly; SameSite=Lax")
		case "/logout":
			w.Header().Add("Set-Cookie", "sid=; Domain=app.localhost; Path=/; Max-Age=0")
		case "/more":
			w.Header().Add("Set-Cookie", "big="+big+"; Path=/")
			w.Header().Add("Set-Cookie", `q="v"; Path=/`)
			w.Header().Add("Set-Cookie", "none=1; Domain=app.localhost; Path=/; HttpOnly; SameSite=None")
		}

		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<p id="cookie">%s</p><p id="js"></p><script>document.getElementById("js").textContent = document.cookie</script>`, html.EscapeString(r.Header.Get("Cookie")))
	}))
	defer srv.Close()

	d, err := newLocal(&url.URL{Scheme: "cdp", Host: "local"})
	require.NoError(t, err)

	b, err := d.Open(t.Context())
	if core.IsPermanent(err) {
		t.Skipf("no browser: %v", err)
	}
	require.NoError(t, err)
	require.NoError(t, b.Close())

	pool, err := browser.Open("cdp://local")
	require.NoError(t, err)
	defer pool.Close()

	// Chrome takes *.localhost for the loopback, plain requests dial the server
	_, port, err := net.SplitHostPort(srv.Listener.Addr().String())
	require.NoError(t, err)
	base := "http://app.localhost:" + port

	plain := &http.Transport{
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			var dialer net.Dialer
			return dialer.DialContext(ctx, network, srv.Listener.Addr().String())
		},
	}
	defer plain.CloseIdleConnections()

	// one jar, like the app's around its downloaders
	type plainKey struct{}
	jar := middlewares.MultiCookieJar(middlewaremanager.MiddlewareFunc(func(req *http.Request) (*http.Response, error) {
		if req.Context().Value(plainKey{}) != nil {
			return plain.RoundTrip(req)
		}
		return pool.RoundTrip(req)
	}))

	echo := regexp.MustCompile(`<p id="cookie">(.*?)</p><p id="js">(.*?)</p>`)

	// got sends u in the session, rendered with the steps or not, and returns the cookies the server
	// got, sorted, and the ones the page's scripts can read
	got := func(rendered bool, u string, steps ...browser.Spec) (*http.Response, []string, string) {
		t.Helper()

		ctx := core.InjectCtxValue(t.Context(), "GOSCookieJarKey", "cdp-jar-cookies")
		if !rendered {
			ctx = context.WithValue(ctx, plainKey{}, true)
		}

		if len(steps) > 0 {
			ctx = core.InjectCtxValue(ctx, "GOSHints", steps[0].Render(&core.Request{}).Hints_)
		}

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		require.NoError(t, err)

		resp, err := jar.RoundTrip(req)
		require.NoError(t, err)
		defer resp.Body.Close()

		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)

		m := echo.FindSubmatch(body)
		require.NotNil(t, m, "%s", body)

		var cookies []string
		if header := html.UnescapeString(string(m[1])); header != "" {
			cookies = strings.Split(header, "; ")
		}
		slices.Sort(cookies)

		return resp, cookies, html.UnescapeString(string(m[2]))
	}

	resp, cookies, _ := got(true, base+"/login")
	assert.Empty(t, cookies)

	require.Len(t, resp.Cookies(), 1)
	sid := resp.Cookies()[0]
	assert.Equal(t, "sid", sid.Name)
	assert.Equal(t, "app.localhost", sid.Domain)
	assert.True(t, sid.HttpOnly)
	assert.Equal(t, http.SameSiteLaxMode, sid.SameSite)
	assert.WithinDuration(t, time.Now().Add(time.Hour), sid.Expires, time.Minute)

	resp, cookies, js := got(true, base+"/page")
	assert.Equal(t, []string{"sid=v1"}, cookies)
	assert.Empty(t, js, "scripts read an http only cookie")
	assert.Empty(t, resp.Cookies(), "the page changed none")

	_, cookies, _ = got(true, base+"/rotate")
	assert.Equal(t, []string{"sid=v1"}, cookies)

	_, cookies, _ = got(true, base+"/page")
	assert.Equal(t, []string{"sid=v2"}, cookies)

	// Chrome can't take the big one, the others go in still, the SameSite=None one without Secure
	// with its other attributes
	_, cookies, _ = got(false, base+"/more")
	assert.Equal(t, []string{"sid=v2"}, cookies)

	_, cookies, js = got(true, base+"/page")
	assert.Equal(t, []string{"none=1", `q="v"`, "sid=v2"}, cookies)
	assert.Equal(t, `q="v"`, js)

	// the jar kept the domain cookies and the quotes, with no host only copies
	_, cookies, _ = got(false, "http://sub.app.localhost:"+port+"/page")
	assert.Equal(t, []string{"none=1", "sid=v2"}, cookies)

	_, cookies, _ = got(false, base+"/page")
	assert.Equal(t, []string{"big=" + big, "none=1", `q="v"`, "sid=v2"}, cookies)

	// a step that goes to another host takes none of them there, and they aren't deleted
	resp, cookies, js = got(true, base+"/page", browser.Steps().Run(navigateOther))
	assert.Empty(t, cookies)
	assert.Empty(t, js)
	assert.Empty(t, resp.Cookies())

	// a logout in the browser reaches the jar
	_, cookies, _ = got(true, base+"/logout")
	assert.Equal(t, []string{"none=1", `q="v"`, "sid=v2"}, cookies)

	_, cookies, _ = got(false, base+"/page")
	assert.Equal(t, []string{"big=" + big, "none=1", `q="v"`}, cookies)

	// and a plain request's logout reaches the session
	got(false, base+"/login")
	_, cookies, _ = got(true, base+"/page")
	assert.Equal(t, []string{"none=1", `q="v"`, "sid=v1"}, cookies)

	got(false, base+"/logout")
	_, cookies, _ = got(true, base+"/page")
	assert.Equal(t, []string{"none=1", `q="v"`}, cookies)
}

// navigateOther goes to the page's url on other.localhost
func navigateOther(ctx context.Context, p *browser.Page) error {
	raw, err := p.URL()
	if err != nil {
		return err
	}

	u, err := url.Parse(raw)
	if err != nil {
		return err
	}

	u.Host = "other.localhost:" + u.Port()
	return p.Navigate(u.String())
}

func TestCookieParams(t *testing.T) {
	u := "http://example.com/x/y"
	jar := []*http.Cookie{
		{
			Name:     "a",
			Value:    "1",
			HttpOnly: true,
		},
		{
			Name:     "none",
			Value:    "1",
			Path:     "/",
			SameSite: http.SameSiteNoneMode,
		},
		{
			Name:     "secure",
			Value:    "1",
			Path:     "/",
			Secure:   true,
			SameSite: http.SameSiteNoneMode,
		},
		{
			Name:   "sid",
			Value:  "v1",
			Domain: ".example.com",
			Path:   "/",
		},
		{
			Name:   "pref",
			Value:  `a\b`,
			Domain: ".example.com",
			Path:   "/",
		},
		{
			Name:  "gone",
			Value: "1",
			Path:  "/",
		},
		{
			Name:  "dup",
			Value: "1",
			Path:  "/x",
		},
		{
			Name:  "dup",
			Value: "1",
			Path:  "/",
		},
	}
	// the request's own sid, then the jar's as AddCookie writes them, pref without the backslash,
	// and gone taken out by a middleware
	header := http.Header{
		"Cookie": {`sid=manual; a=1; none=1; secure=1; sid=v1; pref=ab; dup=1; dup=1`},
	}

	params, err := cookieParams(u, jar, header)
	require.NoError(t, err)

	// the jar's copies go with their attributes, without a path on /, SameSite=None without
	// Secure without SameSite. The others host only, a jar cookie not in the header not at all.
	want := []*network.CookieParam{
		{
			Name:  "sid",
			Value: "manual",
			URL:   u,
			Path:  "/",
		},
		{
			Name:     "a",
			Value:    "1",
			URL:      u,
			Path:     "/",
			HTTPOnly: true,
		},
		{
			Name:  "none",
			Value: "1",
			URL:   u,
			Path:  "/",
		},
		{
			Name:     "secure",
			Value:    "1",
			URL:      u,
			Path:     "/",
			Secure:   true,
			SameSite: network.CookieSameSiteNone,
		},
		{
			Name:   "sid",
			Value:  "v1",
			URL:    u,
			Domain: ".example.com",
			Path:   "/",
		},
		{
			Name:  "pref",
			Value: "ab",
			URL:   u,
			Path:  "/",
		},
		{
			Name:  "dup",
			Value: "1",
			URL:   u,
			Path:  "/x",
		},
		{
			Name:  "dup",
			Value: "1",
			URL:   u,
			Path:  "/",
		},
	}
	assert.Equal(t, want, params)
}

func TestMissingBrowser(t *testing.T) {
	d, err := newLocal(&url.URL{Scheme: "cdp", Host: "local", RawQuery: "exec_path=" + url.QueryEscape(t.TempDir()+"/missing")})
	require.NoError(t, err)

	_, err = d.Open(t.Context())
	assert.True(t, core.IsPermanent(err), "%v", err)
}

func TestForbiddenMethods(t *testing.T) {
	// refused before the page is used
	for _, method := range []string{"CONNECT", "TRACE", "track"} {
		_, err := (&page{}).Navigate(t.Context(), method, "http://example.com", nil, nil)
		assert.ErrorIs(t, err, browser.ErrUnsupported, method)
		assert.True(t, core.IsPermanent(err), method)
	}
}

func TestDSN(t *testing.T) {
	p, err := browser.Open("cdp+wss://production-sfo.browserless.io?token=abc&max_pages=2")
	require.NoError(t, err)
	require.NoError(t, p.Close())

	d, err := newRemote(&url.URL{Scheme: "cdp+wss", Host: "production-sfo.browserless.io", RawQuery: "token=abc"})
	require.NoError(t, err)
	assert.Equal(t, "wss://production-sfo.browserless.io?token=abc", d.(*driver).addr)

	d, err = newRemote(&url.URL{Scheme: "cdp+ws", Host: "127.0.0.1:9222"})
	require.NoError(t, err)
	assert.Equal(t, "ws://127.0.0.1:9222", d.(*driver).addr)

	for dsn, msg := range map[string]string{
		"cdp://local?headless=maybe": "cdp: invalid headless",
		"cdp://local?sandbox=maybe":  "cdp: invalid sandbox",
		"cdp://local?profile=x":      `cdp: unknown option "profile"`,
		"cdp://chrome":               "cdp: a local browser is cdp://local",
		"cdp:local":                  "cdp: a local browser is cdp://local",
		"cdp+ws://":                  "cdp: the dsn has no host",
	} {
		_, err := browser.Open(dsn)
		assert.ErrorContains(t, err, msg, dsn)
	}
}
