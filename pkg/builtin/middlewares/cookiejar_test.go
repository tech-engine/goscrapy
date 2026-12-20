package middlewares

import (
	"cmp"
	"fmt"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/netip"
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tech-engine/goscrapy/pkg/core"
	"github.com/tech-engine/goscrapy/pkg/middlewaremanager"
)

var (
	jarHosts = []string{
		"example.com",
		"www.example.com",
		"a.www.example.com",
		"EXAMPLE.com:8080",
		"example.com.",
		"other.com",
		"localhost",
		"app.localhost",
		"127.0.0.1",
		"[::1]",
		"[::1]:8080",
		"[0:0:0:0:0:0:0:1]",
		"[::ffff:127.0.0.1]",
		"[::ffff:7f00:1]:8080",
		"bücher.example",
		"www.bücher.example",
		"my_host.bücher.example",
		"ab--cd.bücher.example",
	}
	jarPaths = []string{
		"",
		"/",
		"/a",
		"/a/",
		"/a/b",
		"/ab",
	}
	jarDomains = []string{
		"",
		"",
		"example.com",
		".example.com",
		"www.example.com",
		"EXAMPLE.COM",
		"other.com",
		"com",
		"..example.com",
		"example.com.",
		"localhost",
		"127.0.0.1",
		"xn--bcher-kva.example",
	}
	jarCookiePaths = []string{
		"",
		"",
		"/",
		"/a",
		"/a/b",
		"a",
	}
)

// refURL is u for cookiejar, which keys an IPv6 host without a port apart from the same host with one,
// and each of its forms apart
func refURL(u *url.URL) *url.URL {
	ip, err := netip.ParseAddr(u.Hostname())
	if err != nil || !ip.Is6() {
		return u
	}

	ru := *u
	ru.Host = net.JoinHostPort(ip.String(), cmp.Or(u.Port(), "80"))
	return &ru
}

func cookieStrings(cookies []*http.Cookie) []string {
	var s []string
	for _, c := range cookies {
		s = append(s, fmt.Sprintf("%s=%s %v", c.Name, c.Value, c.Quoted))
	}

	return s
}

// keptCookies returns the cookies j kept
func keptCookies(j *cookieJar) []*jarCookie {
	var kept []*jarCookie
	for _, filed := range j.cookies {
		for _, c := range filed {
			kept = append(kept, c)
		}
	}

	return kept
}

func cookieAttributes(cookies []*http.Cookie) []string {
	var s []string
	for _, c := range cookies {
		s = append(s, fmt.Sprintf("%s=%s %v %q %q %s %v %v %v", c.Name, c.Value, c.Quoted, c.Domain, c.Path, c.Expires.UTC().Format(time.RFC3339Nano), c.Secure, c.HttpOnly, c.SameSite))
	}

	return s
}

// sameAsCookiejar checks that j sends what a plain cookiejar sends, with attributes a cookiejar
// sends to the url as well, and that j saved and loaded again is the same
func sameAsCookiejar(t *testing.T, j *cookieJar, ref *cookiejar.Jar, step string) {
	t.Helper()

	j.unsaved()
	data, ok, err := j.saved(false)
	require.NoError(t, err)
	require.True(t, ok)

	again := newCookieJar()
	require.NoError(t, again.load(data), "%s: load", step)

	for _, scheme := range []string{"http", "https"} {
		for _, host := range jarHosts {
			for _, path := range jarPaths {
				u := &url.URL{
					Scheme: scheme,
					Host:   host,
					Path:   path,
				}

				want := cookieStrings(ref.Cookies(refURL(u)))
				require.Equal(t, want, cookieStrings(again.Cookies(u)), "%s: %s, loaded", step, u)

				sent := j.sent(u)
				require.Equal(t, want, cookieStrings(sent), "%s: %s", step, u)
				require.ElementsMatch(t, cookieAttributes(sent), cookieAttributes(again.sent(u)), "%s: %s, loaded", step, u)

				for _, c := range sent {
					require.NotEmpty(t, c.Path, "%s: %s sent %s without its attributes", step, u, c.Name)

					one, _ := cookiejar.New(nil)
					one.SetCookies(refURL(u), []*http.Cookie{
						c,
					})
					require.Equal(t, cookieStrings([]*http.Cookie{c}), cookieStrings(one.Cookies(refURL(u))), "%s: %s, %s with its attributes", step, u, c.Name)
				}
			}
		}
	}
}

func TestCookieJarMatchesCookiejar(t *testing.T) {
	now := time.Now()

	steps := []struct {
		url    string
		cookie *http.Cookie
	}{
		{
			url: "http://www.example.com/a/b",
			cookie: &http.Cookie{
				Name:  "a",
				Value: "host-only",
			},
		},
		{
			url: "http://www.example.com/",
			cookie: &http.Cookie{
				Name:   "a",
				Value:  "domain",
				Domain: ".example.com",
			},
		},
		{
			url: "http://www.example.com/",
			cookie: &http.Cookie{
				Name:   "a",
				Value:  "rotated",
				Domain: "EXAMPLE.com",
			},
		},
		{
			url: "https://EXAMPLE.com:8080/a",
			cookie: &http.Cookie{
				Name:   "s",
				Value:  "secure",
				Path:   "/a",
				Secure: true,
				MaxAge: 3600,
			},
		},
		{
			url: "http://www.example.com/",
			cookie: &http.Cookie{
				Name:   "x",
				Value:  "other site",
				Domain: "other.com",
			},
		},
		{
			url: "http://127.0.0.1/",
			cookie: &http.Cookie{
				Name:   "ip",
				Value:  "1",
				Domain: "127.0.0.1",
			},
		},
		{
			url: "http://app.localhost/",
			cookie: &http.Cookie{
				Name:   "l",
				Value:  "1",
				Domain: "localhost",
				Secure: true,
			},
		},
		{
			url: "http://www.bücher.example/",
			cookie: &http.Cookie{
				Name:   "u",
				Value:  "1",
				Domain: "xn--bcher-kva.example",
			},
		},
		{
			url: "http://example.com./",
			cookie: &http.Cookie{
				Name:   "q",
				Value:  "quoted value",
				Quoted: true,
			},
		},
		{
			url: "http://www.example.com/",
			cookie: &http.Cookie{
				Name:   "a",
				Domain: "example.com",
				MaxAge: -1,
			},
		},
		{
			url: "http://www.example.com/a/b",
			cookie: &http.Cookie{
				Name:    "a",
				Expires: now.Add(-time.Hour),
			},
		},
	}

	j := newCookieJar()
	ref, _ := cookiejar.New(nil)

	for i, s := range steps {
		u, err := url.Parse(s.url)
		require.NoError(t, err)

		cookies := []*http.Cookie{
			s.cookie,
		}
		j.SetCookies(u, cookies)
		ref.SetCookies(refURL(u), cookies)
		sameAsCookiejar(t, j, ref, fmt.Sprintf("step %d", i))
	}
}

func TestCookieJarHostForms(t *testing.T) {
	// a browser has each set and get as one host, and the domain as the host's
	for _, tt := range []struct {
		set    string
		domain string
		get    string
	}{
		{
			set: "http://[::1]:8080/",
			get: "https://[::1]/",
		},
		{
			set: "http://[0:0:0:0:0:0:0:1]/",
			get: "http://[::1]:8080/",
		},
		{
			set: "http://[::ffff:127.0.0.1]:8080/",
			get: "https://[::ffff:7f00:1]/",
		},
		{
			set: "http://my_host.bücher.example/",
			get: "https://my_host.xn--bcher-kva.example/",
		},
		{
			set: "http://ab--cd.bücher.example/",
			get: "https://AB--CD.BÜCHER.example/",
		},
		{
			set:    "http://[::1]/",
			domain: "[::1]",
			get:    "http://[::1]:8080/",
		},
		{
			set:    "http://[::ffff:127.0.0.1]/",
			domain: "[::ffff:7f00:1]",
			get:    "https://[::ffff:127.0.0.1]/",
		},
	} {
		su, err := url.Parse(tt.set)
		require.NoError(t, err)
		gu, err := url.Parse(tt.get)
		require.NoError(t, err)

		j := newCookieJar()
		j.SetCookies(su, []*http.Cookie{
			{
				Name:     "sid",
				Value:    "1",
				Domain:   tt.domain,
				HttpOnly: true,
			},
		})

		sent := j.sent(gu)
		require.Len(t, sent, 1, "%s at %s", tt.set, tt.get)
		assert.True(t, sent[0].HttpOnly, "%s at %s", tt.set, tt.get)
		assert.Empty(t, sent[0].Domain, "%s at %s", tt.set, tt.get)
	}
}

func TestCookieJarMatchesCookiejarRandom(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	now := time.Now()

	pick := func(s []string) string {
		return s[r.IntN(len(s))]
	}

	j := newCookieJar()
	ref, _ := cookiejar.New(nil)

	for i := range 150 {
		u := &url.URL{
			Scheme: pick([]string{"http", "https"}),
			Host:   pick(jarHosts),
			Path:   pick(jarPaths),
		}

		var cookies []*http.Cookie
		for range 1 + r.IntN(3) {
			c := &http.Cookie{
				Name:     pick([]string{"a", "b", "sid"}),
				Value:    pick([]string{"1", "2", "3"}),
				Domain:   pick(jarDomains),
				Path:     pick(jarCookiePaths),
				Secure:   r.IntN(4) == 0,
				HttpOnly: r.IntN(2) == 0,
			}

			switch r.IntN(6) {
			case 0:
				c.MaxAge = 3600
			case 1:
				c.MaxAge = -1
			case 2:
				c.Expires = now.Add(time.Hour)
			case 3:
				c.Expires = now.Add(-time.Hour)
			}
			cookies = append(cookies, c)
		}

		j.SetCookies(u, cookies)
		ref.SetCookies(refURL(u), cookies)
		sameAsCookiejar(t, j, ref, fmt.Sprintf("step %d, %s", i, u))
	}
}

func TestCookieJarDomains(t *testing.T) {
	tests := []struct {
		url    string
		domain string
		// "-" when the jar drops the cookie
		want string
	}{
		{
			url:    "http://www.example.com/",
			domain: "",
			want:   "",
		},
		{
			url:    "http://www.example.com/",
			domain: ".EXAMPLE.com",
			want:   "example.com",
		},
		{
			url:    "http://www.example.com/",
			domain: "www.example.com",
			want:   "www.example.com",
		},
		{
			url:    "http://www.example.com/",
			domain: "other.com",
			want:   "-",
		},
		{
			url:    "http://www.example.com/",
			domain: "..example.com",
			want:   "-",
		},
		{
			url:    "http://127.0.0.1/",
			domain: "127.0.0.1",
			want:   "",
		},
		{
			url:    "http://127.0.0.1/",
			domain: "localhost",
			want:   "-",
		},
	}

	for _, tt := range tests {
		j := newCookieJar()

		u, err := url.Parse(tt.url)
		require.NoError(t, err)

		j.SetCookies(u, []*http.Cookie{
			{
				Name:   "a",
				Value:  "1",
				Domain: tt.domain,
			},
		})

		kept := keptCookies(j)
		if tt.want == "-" {
			assert.Empty(t, kept, "%s %q", tt.url, tt.domain)
			continue
		}

		require.Len(t, kept, 1, "%s %q", tt.url, tt.domain)
		assert.Equal(t, tt.want, kept[0].Domain, "%s %q", tt.url, tt.domain)
	}
}

func TestCookieJarAttributes(t *testing.T) {
	j := newCookieJar()
	now := time.Now()

	u, err := url.Parse("https://www.example.com/a/b")
	require.NoError(t, err)

	j.setCookies(u, []*http.Cookie{
		{
			Name:        "sid",
			Value:       "1",
			Domain:      ".Example.com",
			Path:        "/",
			MaxAge:      3600,
			Secure:      true,
			HttpOnly:    true,
			SameSite:    http.SameSiteLaxMode,
			Partitioned: true,
		},
		{
			Name:  "host",
			Value: "2",
		},
	}, now)

	assert.Equal(t, []*http.Cookie{
		{
			Name:  "host",
			Value: "2",
			Path:  "/a",
		},
		{
			Name:        "sid",
			Value:       "1",
			Domain:      "example.com",
			Path:        "/",
			Expires:     now.Add(time.Hour),
			Secure:      true,
			HttpOnly:    true,
			SameSite:    http.SameSiteLaxMode,
			Partitioned: true,
		},
	}, j.sent(u))
}

func TestCookieJarSameNameAndValue(t *testing.T) {
	j := newCookieJar()

	parent, err := url.Parse("http://example.com/")
	require.NoError(t, err)

	www, err := url.Parse("http://www.example.com/")
	require.NoError(t, err)

	j.SetCookies(parent, []*http.Cookie{
		{
			Name:     "sid",
			Value:    "1",
			HttpOnly: true,
		},
	})
	j.SetCookies(www, []*http.Cookie{
		{
			Name:  "sid",
			Value: "1",
		},
	})

	assert.Equal(t, []*http.Cookie{
		{
			Name:  "sid",
			Value: "1",
			Path:  "/",
		},
	}, j.sent(www), "the parent's host only cookie isn't www's")
}

func TestMultiCookieJarPassesCookies(t *testing.T) {
	var got *http.Request
	rt := MultiCookieJar(middlewaremanager.MiddlewareFunc(func(req *http.Request) (*http.Response, error) {
		got = req

		resp := &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{},
			Request:    req,
		}
		resp.Header.Add("Set-Cookie", "sid=1; Domain=example.com; Path=/")
		return resp, nil
	}))

	newReq := func() *http.Request {
		req, err := http.NewRequest(http.MethodGet, "http://www.example.com/", nil)
		require.NoError(t, err)
		return req.WithContext(core.InjectCtxValue(req.Context(), "GOSCookieJarKey", "acc1"))
	}

	_, err := rt.RoundTrip(newReq())
	require.NoError(t, err)
	assert.Nil(t, core.ExtractCtxValue(got.Context(), "GOSCookies"), "no cookies yet")

	req := newReq()
	_, err = rt.RoundTrip(req)
	require.NoError(t, err)

	assert.Equal(t, "sid=1", got.Header.Get("Cookie"))
	assert.Equal(t, []*http.Cookie{
		{
			Name:   "sid",
			Value:  "1",
			Domain: "example.com",
			Path:   "/",
		},
	}, core.ExtractCtxValue(got.Context(), "GOSCookies"))
	assert.Empty(t, req.Header.Get("Cookie"), "the caller's request is left as is")
}

func TestMultiCookieJarRequestJar(t *testing.T) {
	var rt http.RoundTripper

	// a browser sets what its page changed in the jar, then answers with it
	browser := middlewaremanager.MiddlewareFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path != "/render" {
			return cookieSite(req)
		}

		jar, ok := core.ExtractCtxValue(req.Context(), "GOSCookieJar").(http.CookieJar)
		require.True(t, ok)

		assert.Equal(t, []*http.Cookie{
			{
				Name:     "sid",
				Value:    "1",
				Domain:   "example.com",
				Path:     "/",
				HttpOnly: true,
			},
		}, jar.Cookies(req.URL), "with their attributes")

		jar.SetCookies(req.URL, []*http.Cookie{
			{
				Name:     "sid",
				Value:    "2",
				Domain:   ".example.com",
				Path:     "/",
				HttpOnly: true,
			},
			{
				Name:  "pref",
				Value: "x",
				Path:  "/",
			},
		})
		assert.Equal(t, "sid=2; pref=x", sentCookie(t, rt, "acc1", "http://www.example.com/"), "set right away")

		// a plain request changes it before the response gets back to the jar
		_, err := jarGet(t, rt, "acc1", "http://www.example.com/plain", "sid=3; Domain=example.com; Path=/; HttpOnly")
		require.NoError(t, err)

		return cookieSite(req)
	})

	rt = MultiCookieJar(browser)

	_, err := jarGet(t, rt, "acc1", "http://www.example.com/login", "sid=1; Domain=example.com; Path=/; HttpOnly")
	require.NoError(t, err)

	_, err = jarGet(t, rt, "acc1", "http://www.example.com/render", "sid=2; Domain=example.com; Path=/; HttpOnly", "pref=a; Path=/")
	require.NoError(t, err)

	assert.Equal(t, "sid=3; pref=a", sentCookie(t, rt, "acc1", "http://www.example.com/"), "the newer sid stays, a cookie the response has another value of is set")
}

func TestCookieJarSaved(t *testing.T) {
	j := newCookieJar()

	u, err := url.Parse("http://www.example.com/")
	require.NoError(t, err)

	_, ok, err := j.saved(false)
	require.NoError(t, err)
	assert.False(t, ok, "nothing set yet")

	set := func(raw string) {
		c, err := http.ParseSetCookie(raw)
		require.NoError(t, err)

		j.SetCookies(u, []*http.Cookie{
			c,
		})
	}

	set("sid=1; Expires=Fri, 01 Jan 2100 00:00:00 GMT")
	set("pref=a")

	data, ok, err := j.saved(false)
	require.NoError(t, err)
	require.True(t, ok)
	assert.JSONEq(t, `{"v":1,"cookies":[
		{"name":"sid","value":"1","host":"www.example.com","path":"/","expires":"2100-01-01T00:00:00Z"},
		{"name":"pref","value":"a","host":"www.example.com","path":"/"}
	]}`, string(data))

	set("sid=1; Expires=Fri, 01 Jan 2100 00:00:00 GMT")
	_, ok, err = j.saved(false)
	require.NoError(t, err)
	assert.False(t, ok, "the same cookie set again is no change")

	set("pref=b")
	data, ok, err = j.saved(true)
	require.NoError(t, err)
	require.True(t, ok)
	assert.JSONEq(t, `{"v":1,"cookies":[
		{"name":"sid","value":"1","host":"www.example.com","path":"/","expires":"2100-01-01T00:00:00Z"}
	]}`, string(data), "session cookies dropped")

	set("sid=; Max-Age=0")
	data, ok, err = j.saved(false)
	require.NoError(t, err)
	require.True(t, ok)
	assert.JSONEq(t, `{"v":1,"cookies":[
		{"name":"pref","value":"b","host":"www.example.com","path":"/"}
	]}`, string(data), "a removed cookie is a change")

	https, err := url.Parse("https://www.example.com/")
	require.NoError(t, err)

	c, err := http.ParseSetCookie("cf=1; Secure; SameSite=None; Partitioned")
	require.NoError(t, err)

	j.SetCookies(https, []*http.Cookie{
		c,
	})

	data, ok, err = j.saved(false)
	require.NoError(t, err)
	require.True(t, ok)
	assert.JSONEq(t, `{"v":1,"cookies":[
		{"name":"pref","value":"b","host":"www.example.com","path":"/"},
		{"name":"cf","value":"1","host":"www.example.com","path":"/","secure":true,"same_site":"None","partitioned":true}
	]}`, string(data))

	loaded := newCookieJar()
	require.NoError(t, loaded.load(data))
	assert.Equal(t, j.sent(https), loaded.sent(https), "loaded with the attributes")
}

func TestCookieJarLoaded(t *testing.T) {
	u, err := url.Parse("http://www.example.com/")
	require.NoError(t, err)

	set := func(j *cookieJar, raw string) {
		c, err := http.ParseSetCookie(raw)
		require.NoError(t, err)

		j.SetCookies(u, []*http.Cookie{
			c,
		})
	}

	pairs := func(cookies []*http.Cookie) []string {
		var got []string
		for _, c := range cookies {
			got = append(got, c.Name+"="+c.Value)
		}
		return got
	}

	j := newCookieJar()
	set(j, "sid=1; Expires=Fri, 01 Jan 2100 00:00:00 GMT")
	set(j, "pref=a")
	set(j, "far=1; Path=/far")
	assert.Empty(t, j.loadedFor(u, time.Now()), "none loaded")

	data, ok, err := j.saved(false)
	require.NoError(t, err)
	require.True(t, ok)

	loaded := newCookieJar()
	require.NoError(t, loaded.load(data))

	// changed and dropped in this run, they're still told as they were loaded
	set(loaded, "sid=2; Expires=Fri, 01 Jan 2100 00:00:00 GMT")
	set(loaded, "pref=; Max-Age=0")
	set(loaded, "new=1")

	now := time.Now()
	assert.Equal(t, []string{"sid=1", "pref=a"}, pairs(loaded.loadedFor(u, now)))
	assert.Equal(t, []string{"sid=2", "new=1"}, pairs(loaded.sent(u)))

	far, err := url.Parse("http://www.example.com/far")
	require.NoError(t, err)
	assert.Equal(t, []string{"sid=1", "pref=a", "far=1"}, pairs(loaded.loadedFor(far, now)))

	other, err := url.Parse("http://other.example.org/")
	require.NoError(t, err)
	assert.Empty(t, loaded.loadedFor(other, now))

	// once expired it isn't
	assert.Equal(t, []string{"pref=a"}, pairs(loaded.loadedFor(u, time.Date(2100, 1, 2, 0, 0, 0, 0, time.UTC))))
}

func TestCookieJarLoadErrors(t *testing.T) {
	assert.Error(t, newCookieJar().load([]byte("{")))
	assert.ErrorContains(t, newCookieJar().load([]byte(`{"v":2,"cookies":[]}`)), "unknown version 2")
}
