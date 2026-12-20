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
	addr, _ := remoteBrowser(t)

	// the bare address, so the driver finds the browser through /json/version
	browsertest.Run(t, "cdp+ws://"+addr)
}

// closing a remote browser closes the tab, the browser stays open
func TestRemoteClose(t *testing.T) {
	addr, ctx := remoteBrowser(t)

	d, err := newRemote(&url.URL{
		Scheme: "cdp+ws",
		Host:   addr,
	})
	require.NoError(t, err)

	b, err := d.Open(t.Context())
	require.NoError(t, err)
	require.NoError(t, b.Close())

	_, err = chromedp.Run(ctx, chromedp.Title())
	assert.NoError(t, err)
}

// remoteBrowser starts a browser with a debugging port, and returns its host and port, and its context
func remoteBrowser(t *testing.T) (string, context.Context) {
	t.Helper()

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
	return u.Host, ctx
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

// a browser that died didn't close cleanly
func TestCloseDied(t *testing.T) {
	d, err := newLocal(&url.URL{
		Scheme: "cdp",
		Host:   "local",
	})
	require.NoError(t, err)

	b, err := d.Open(t.Context())
	if core.IsPermanent(err) {
		t.Skipf("no browser: %v", err)
	}
	require.NoError(t, err)

	require.NoError(t, chromedp.FromContext(b.(*backend).ctx).Browser.Process().Kill())

	err = b.Close()
	assert.Error(t, err)
	assert.Equal(t, err, b.Close())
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
		case "/plogin":
			w.Header().Add("Set-Cookie", "pid=p1; Path=/; Max-Age=3600; Secure; SameSite=None; Partitioned")
		case "/protate":
			w.Header().Add("Set-Cookie", "pid=p2; Path=/; Max-Age=3600; Secure; SameSite=None; Partitioned")
		case "/punpart":
			w.Header().Add("Set-Cookie", "pid=u1; Path=/; Max-Age=3600; Secure; SameSite=None")
		case "/plogout":
			w.Header().Add("Set-Cookie", "pid=; Path=/; Max-Age=0; Secure; SameSite=None; Partitioned")
		case "/frame":
			w.Header().Add("Set-Cookie", "emb=1; Domain=app.localhost; Path=/; Secure; SameSite=None; Partitioned")
		}

		// on other.localhost a page embeds app.localhost
		var frame string
		if host, port, _ := net.SplitHostPort(r.Host); host == "other.localhost" {
			frame = `<iframe src="http://app.localhost:` + port + `/frame"></iframe>`
		}

		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<p id="cookie">%s</p><p id="js"></p><script>document.getElementById("js").textContent = document.cookie</script>%s`, html.EscapeString(r.Header.Get("Cookie")), frame)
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

	// a partitioned cookie goes to the jar with the attribute
	resp, _, _ = got(true, base+"/plogin")
	require.Len(t, resp.Cookies(), 1)
	assert.True(t, resp.Cookies()[0].Partitioned)

	_, cookies, _ = got(false, base+"/page")
	assert.Equal(t, []string{"big=" + big, "none=1", "pid=p1", `q="v"`}, cookies)

	// a plain rotation replaces the site's partitioned one, the page doesn't get two
	got(false, base+"/protate")
	_, cookies, _ = got(true, base+"/page")
	assert.Equal(t, []string{"none=1", "pid=p2", `q="v"`}, cookies)

	// a page that ends on another site doesn't delete it, and what app.localhost's frame keeps there
	// isn't app.localhost's own
	resp, _, _ = got(true, base+"/page", browser.Steps().Run(navigateOther))
	assert.Empty(t, resp.Cookies())

	_, cookies, _ = got(false, base+"/page")
	assert.Equal(t, []string{"big=" + big, "none=1", "pid=p2", `q="v"`}, cookies)

	// the page's logout reaches the jar
	got(true, base+"/plogout")
	_, cookies, _ = got(false, base+"/page")
	assert.Equal(t, []string{"big=" + big, "none=1", `q="v"`}, cookies)

	// a plain login goes in the site's partition, so the page's own rotation replaces it
	got(false, base+"/plogin")
	got(true, base+"/protate")
	_, cookies, _ = got(true, base+"/page")
	assert.Equal(t, []string{"none=1", "pid=p2", `q="v"`}, cookies)

	// the jar's unpartitioned one replaces it
	got(false, base+"/punpart")
	_, cookies, _ = got(true, base+"/page")
	assert.Equal(t, []string{"none=1", "pid=u1", `q="v"`}, cookies)

	// the page's partitioned login next to it goes to the jar, then the page gets one
	resp, _, _ = got(true, base+"/plogin")
	require.Len(t, resp.Cookies(), 1)
	assert.Equal(t, "p1", resp.Cookies()[0].Value)

	_, cookies, _ = got(true, base+"/page")
	assert.Equal(t, []string{"none=1", "pid=p1", `q="v"`}, cookies)

	got(false, base+"/plogout")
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
		{
			Name:        "chips",
			Value:       "1",
			Path:        "/",
			Secure:      true,
			SameSite:    http.SameSiteNoneMode,
			Partitioned: true,
		},
	}
	// the request's own sid, then the jar's as AddCookie writes them, pref without the backslash,
	// and gone taken out by a middleware
	header := http.Header{
		"Cookie": {`sid=manual; a=1; none=1; secure=1; sid=v1; pref=ab; dup=1; dup=1; chips=1`},
	}

	params, err := cookieParams(u, jar, header)
	require.NoError(t, err)

	// the jar's copies go with their attributes, without a path on /, SameSite=None without
	// Secure without SameSite, a partitioned one in the site's partition over https. The others
	// host only, a jar cookie not in the header not at all.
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
		{
			Name:     "chips",
			Value:    "1",
			URL:      "https://example.com/x/y",
			Path:     "/",
			Secure:   true,
			SameSite: network.CookieSameSiteNone,
			PartitionKey: &network.CookiePartitionKey{
				TopLevelSite: "https://example.com",
			},
		},
	}
	assert.Equal(t, want, params)
}

func TestSiteParams(t *testing.T) {
	chips := &http.Cookie{
		Name:        "chips",
		Value:       "1",
		Path:        "/",
		Secure:      true,
		SameSite:    http.SameSiteNoneMode,
		Partitioned: true,
	}
	plain := &http.Cookie{
		Name:  "chips",
		Value: "1",
		Path:  "/",
	}
	gone := &http.Cookie{
		Name:   "chips",
		Path:   "/",
		Secure: true,
		MaxAge: -1,
	}

	// where each param goes, a deletion with its partition
	slots := func(u string, c *http.Cookie) []string {
		pu, err := url.Parse(u)
		require.NoError(t, err)

		var out []string
		for _, p := range siteParams(pu, c) {
			slot := "unpartitioned"
			if p.PartitionKey != nil {
				slot = p.PartitionKey.TopLevelSite
			}

			if p.Expires == 1 {
				assert.Equal(t, "https://"+pu.Hostname()+"/", p.URL)
				assert.Empty(t, p.Value)
				assert.True(t, p.Secure)
				slot = "delete " + slot
			}
			out = append(out, slot)
		}
		return out
	}

	assert.Equal(t, []string{
		"https://www.example.com",
		"delete unpartitioned",
		"delete http://www.example.com",
	}, slots("https://www.example.com/a", chips))

	// over http a page of the site doesn't get it, an https one does
	assert.Equal(t, []string{
		"https://www.example.com",
		"delete unpartitioned",
		"delete http://www.example.com",
	}, slots("http://www.example.com/a", chips))

	pu, err := url.Parse("http://www.example.com/a")
	require.NoError(t, err)
	assert.Equal(t, "https://www.example.com/a", siteParams(pu, chips)[0].URL)

	assert.Equal(t, []string{
		"http://app.localhost",
		"delete unpartitioned",
		"delete https://app.localhost",
	}, slots("http://app.localhost:8080/a", chips))

	assert.Equal(t, []string{
		"unpartitioned",
		"delete https://www.example.com",
		"delete http://www.example.com",
	}, slots("https://www.example.com/a", plain))

	assert.Equal(t, []string{
		"delete unpartitioned",
		"delete https://www.example.com",
		"delete http://www.example.com",
	}, slots("https://www.example.com/a", gone))
}

func TestOwnPartition(t *testing.T) {
	tests := []struct {
		name   string
		domain string
		// the partition's top level site, empty for an unpartitioned cookie
		site   string
		cross  bool
		opaque bool
		own    bool
	}{
		{
			name:   "unpartitioned",
			domain: "example.com",
			own:    true,
		},
		{
			name:   "its site's",
			domain: "example.com",
			site:   "https://example.com",
			own:    true,
		},
		{
			name:   "a subdomain's",
			domain: "www.example.com",
			site:   "https://example.com",
			own:    true,
		},
		{
			name:   "a domain cookie",
			domain: ".example.com",
			site:   "https://example.com",
			own:    true,
		},
		{
			name:   "an IPv6 host's",
			domain: "[::1]",
			site:   "http://[::1]",
			own:    true,
		},
		{
			name:   "an embed's",
			domain: "example.com",
			site:   "https://other.com",
		},
		{
			name:   "a lookalike's",
			domain: "notexample.com",
			site:   "https://example.com",
		},
		{
			name:   "under a cross site frame",
			domain: "example.com",
			site:   "https://example.com",
			cross:  true,
		},
		{
			name:   "opaque",
			domain: "example.com",
			opaque: true,
		},
	}
	for _, tt := range tests {
		c := &network.Cookie{
			Domain:             tt.domain,
			PartitionKeyOpaque: tt.opaque,
		}
		if tt.site != "" {
			c.PartitionKey = &network.CookiePartitionKey{
				TopLevelSite:         tt.site,
				HasCrossSiteAncestor: tt.cross,
			}
		}
		assert.Equal(t, tt.own, ownPartition(c), tt.name)
	}
}

func TestSentTo(t *testing.T) {
	tests := []struct {
		domain string
		path   string
		host   string
		to     string
		sent   bool
	}{
		{
			domain: "example.com",
			path:   "/",
			host:   "example.com",
			to:     "/",
			sent:   true,
		},
		{
			domain: "example.com",
			path:   "/",
			host:   "www.example.com",
			to:     "/",
		},
		{
			domain: ".example.com",
			path:   "/",
			host:   "www.example.com",
			to:     "/",
			sent:   true,
		},
		{
			domain: ".example.com",
			path:   "/",
			host:   "example.com",
			to:     "/",
			sent:   true,
		},
		{
			domain: ".example.com",
			path:   "/",
			host:   "notexample.com",
			to:     "/",
		},
		{
			domain: "example.com",
			path:   "/a",
			host:   "example.com",
			to:     "/a/b",
			sent:   true,
		},
		{
			domain: "example.com",
			path:   "/a/",
			host:   "example.com",
			to:     "/a/b",
			sent:   true,
		},
		{
			domain: "example.com",
			path:   "/a",
			host:   "example.com",
			to:     "/ab",
		},
		{
			domain: "example.com",
			path:   "/a",
			host:   "example.com",
			to:     "/",
		},
	}
	for _, tt := range tests {
		c := &network.Cookie{
			Domain: tt.domain,
			Path:   tt.path,
		}
		assert.Equal(t, tt.sent, sentTo(c, tt.host, tt.to), "%s%s to %s%s", tt.domain, tt.path, tt.host, tt.to)
	}
}

// a site's partitioned cookie is found with the page on another site, a copy the browser refuses
// doesn't take its place and a page of another subdomain deletes it
func TestPartitionedCookies(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "<p>page</p>")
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

	cs, ok := p.(browser.CookieSyncer)
	require.True(t, ok)

	_, port, err := net.SplitHostPort(srv.Listener.Addr().String())
	require.NoError(t, err)

	set := func(host string, c *http.Cookie) {
		err := cs.SetCookies(t.Context(), "http://"+host+":"+port+"/", []*http.Cookie{
			c,
		})
		require.NoError(t, err)
	}

	// each in its site's partition, as a page of the site sets it
	for _, site := range []string{"app.localhost", "other.localhost"} {
		set("www."+site, &http.Cookie{
			Name:        site,
			Value:       "1",
			Domain:      "." + site,
			Path:        "/",
			Secure:      true,
			SameSite:    http.SameSiteNoneMode,
			Partitioned: true,
		})
	}

	_, err = p.Navigate(t.Context(), http.MethodGet, "http://other.localhost:"+port+"/", nil, nil)
	require.NoError(t, err)

	app := func() []*http.Cookie {
		got, err := cs.CookiesFor(t.Context(), []string{"https://app.localhost/"})
		require.NoError(t, err)
		return got
	}

	got := app()
	require.Len(t, got, 1)
	assert.Equal(t, "app.localhost", got[0].Name)
	assert.True(t, got[0].Partitioned)

	// Chrome keeps the path as it's given, one Go can't parse too
	esc := &http.Cookie{
		Name:        "esc",
		Value:       "1",
		Domain:      ".app.localhost",
		Path:        "/a%zz",
		Secure:      true,
		SameSite:    http.SameSiteNoneMode,
		Partitioned: true,
	}
	set("www.app.localhost", esc)

	got, err = cs.CookiesFor(t.Context(), []string{"https://app.localhost/a%zz/c"})
	require.NoError(t, err)
	require.Len(t, got, 2)
	assert.ElementsMatch(t, []string{"app.localhost", "esc"}, []string{got[0].Name, got[1].Name})

	esc.MaxAge = -1
	require.NoError(t, cs.SetCookies(t.Context(), "https://app.localhost/a%zz", []*http.Cookie{
		esc,
	}))

	got, err = cs.CookiesFor(t.Context(), []string{"https://app.localhost/a%zz/c"})
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, "app.localhost", got[0].Name)

	// over 4096 bytes
	set("app.localhost", &http.Cookie{
		Name:   "app.localhost",
		Value:  strings.Repeat("x", 5000),
		Domain: ".app.localhost",
		Path:   "/",
	})

	got = app()
	require.Len(t, got, 1)
	assert.Equal(t, "1", got[0].Value)

	set("api.app.localhost", &http.Cookie{
		Name:   "app.localhost",
		Domain: ".app.localhost",
		Path:   "/",
		MaxAge: -1,
	})
	assert.Empty(t, app())
}

func TestCookieURL(t *testing.T) {
	tests := []struct {
		raw  string
		host string
		path string
	}{
		{
			raw:  "https://app.localhost/a%zz/c?q=1#f",
			host: "app.localhost",
			path: "/a%zz/c",
		},
		{
			raw:  "https://WWW.Example.com:8443",
			host: "www.example.com",
			path: "/",
		},
		{
			raw:  "http://[::1]:8080/a%20b#x?y",
			host: "[::1]",
			path: "/a%20b",
		},
	}
	for _, tt := range tests {
		u, path, err := cookieURL(tt.raw)
		require.NoError(t, err, tt.raw)
		assert.Equal(t, tt.host, cookieHost(u), tt.raw)
		assert.Equal(t, tt.path, path, tt.raw)
	}

	_, _, err := cookieURL("/a")
	assert.Error(t, err)
}

func TestLocal(t *testing.T) {
	for raw, want := range map[string]bool{
		"http://localhost:8080/":    true,
		"http://App.LocalHost./":    true,
		"http://127.0.0.2/":         true,
		"http://[::1]/":             true,
		"http://notlocalhost/":      false,
		"http://localhost.example/": false,
		"http://10.0.0.1/":          false,
	} {
		u, err := url.Parse(raw)
		require.NoError(t, err)
		assert.Equal(t, want, local(u), raw)
	}
}

func TestCookieHost(t *testing.T) {
	for raw, want := range map[string]string{
		"https://WWW.Example.COM:8443/x": "www.example.com",
		"http://bücher.example/":         "xn--bcher-kva.example",
		"http://[::1]:8080/":             "[::1]",
		"http://[2001:DB8:0:0::1]/":      "[2001:db8::1]",
		"http://127.0.0.1/":              "127.0.0.1",
		"http://My_Host.example/":        "my_host.example",
		"http://my_host.bücher.example/": "my_host.xn--bcher-kva.example",
		"http://faß.example/":            "xn--fa-hia.example",
	} {
		u, err := url.Parse(raw)
		require.NoError(t, err)
		assert.Equal(t, want, cookieHost(u), raw)
	}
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
