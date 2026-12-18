package middlewares

import (
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/cookiejar"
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
		"bücher.example",
		"www.bücher.example",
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

// sameAsCookiejar checks that j sends what a plain cookiejar sends, with attributes a cookiejar
// sends to the url as well, and that the kept cookies set again give the same cookiejar
func sameAsCookiejar(t *testing.T, j *cookieJar, ref *cookiejar.Jar, step string) {
	t.Helper()

	again, _ := cookiejar.New(nil)
	for _, c := range keptCookies(j) {
		u := &url.URL{
			Scheme: "https",
			Host:   c.Host,
		}
		again.SetCookies(u, []*http.Cookie{
			c.cookie(),
		})
	}

	for _, scheme := range []string{"http", "https"} {
		for _, host := range jarHosts {
			for _, path := range jarPaths {
				u := &url.URL{
					Scheme: scheme,
					Host:   host,
					Path:   path,
				}

				want := cookieStrings(ref.Cookies(u))
				require.ElementsMatch(t, want, cookieStrings(again.Cookies(u)), "%s: %s, set again", step, u)

				sent := j.sent(u)
				require.Equal(t, want, cookieStrings(sent), "%s: %s", step, u)

				for _, c := range sent {
					require.NotEmpty(t, c.Path, "%s: %s sent %s without its attributes", step, u, c.Name)

					one, _ := cookiejar.New(nil)
					one.SetCookies(u, []*http.Cookie{
						c,
					})
					require.Equal(t, cookieStrings([]*http.Cookie{c}), cookieStrings(one.Cookies(u)), "%s: %s, %s with its attributes", step, u, c.Name)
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
		ref.SetCookies(u, cookies)
		sameAsCookiejar(t, j, ref, fmt.Sprintf("step %d", i))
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
		ref.SetCookies(u, cookies)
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
			Name:     "sid",
			Value:    "1",
			Domain:   ".Example.com",
			Path:     "/",
			MaxAge:   3600,
			Secure:   true,
			HttpOnly: true,
			SameSite: http.SameSiteLaxMode,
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
			Name:     "sid",
			Value:    "1",
			Domain:   "example.com",
			Path:     "/",
			Expires:  now.Add(time.Hour),
			Secure:   true,
			HttpOnly: true,
			SameSite: http.SameSiteLaxMode,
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
