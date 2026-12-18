package middlewares

import (
	"cmp"
	"maps"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"golang.org/x/net/idna"
)

// cookieJar is a cookiejar.Jar that also keeps the cookies it takes with their attributes, so they
// can be passed on. It works out their host, domain and path the way cookiejar does.
type cookieJar struct {
	jar *cookiejar.Jar

	mu sync.Mutex
	// filed like cookiejar does, by jarKey then by domain, path and name
	cookies map[string]map[string]*jarCookie
}

// jarCookie is a cookie the jar took
type jarCookie struct {
	Name   string
	Value  string
	Quoted bool
	// the host it came from
	Host string
	// empty for a host only cookie
	Domain string
	Path   string
	// zero for a session cookie
	Expires  time.Time
	Secure   bool
	HttpOnly bool
	SameSite http.SameSite
}

func newCookieJar() *cookieJar {
	jar, _ := cookiejar.New(nil)

	return &cookieJar{
		jar:     jar,
		cookies: make(map[string]map[string]*jarCookie),
	}
}

func (j *cookieJar) SetCookies(u *url.URL, cookies []*http.Cookie) {
	j.setCookies(u, cookies, time.Now())
}

func (j *cookieJar) setCookies(u *url.URL, cookies []*http.Cookie, now time.Time) {
	if len(cookies) == 0 {
		return
	}

	u, host, ok := jarURL(u)
	if !ok {
		return
	}

	// a Max-Age becomes an Expires, so the jar and the kept cookie expire together
	set := make([]*http.Cookie, 0, len(cookies))
	for _, c := range cookies {
		if c.MaxAge > 0 {
			abs := *c
			abs.Expires = now.Add(time.Duration(c.MaxAge) * time.Second)
			abs.MaxAge = 0
			c = &abs
		}
		set = append(set, c)
	}

	j.mu.Lock()
	defer j.mu.Unlock()

	j.jar.SetCookies(u, set)

	key := jarKey(host)
	for _, c := range set {
		domain, ok := cookieDomain(host, c.Domain)
		if !ok {
			continue
		}

		path := c.Path
		if path == "" || path[0] != '/' {
			path = defaultPath(u.Path)
		}

		jc := &jarCookie{
			Name:     c.Name,
			Value:    c.Value,
			Quoted:   c.Quoted,
			Host:     host,
			Domain:   domain,
			Path:     path,
			Expires:  c.Expires,
			Secure:   c.Secure,
			HttpOnly: c.HttpOnly,
			SameSite: c.SameSite,
		}

		id := jc.id()
		if c.MaxAge < 0 || jc.expired(now) {
			delete(j.cookies[key], id)
			continue
		}

		if j.cookies[key] == nil {
			j.cookies[key] = make(map[string]*jarCookie)
		}

		j.cookies[key][id] = jc
	}
}

func (j *cookieJar) Cookies(u *url.URL) []*http.Cookie {
	u, host, ok := jarURL(u)
	if !ok {
		return nil
	}

	j.mu.Lock()
	defer j.mu.Unlock()

	j.dropExpired(jarKey(host), time.Now())
	return j.jar.Cookies(u)
}

// sent returns the cookies the jar sends to u, with the attributes they were set with
func (j *cookieJar) sent(u *url.URL) []*http.Cookie {
	u, host, ok := jarURL(u)
	if !ok {
		return nil
	}

	https := u.Scheme == "https"
	path := cmp.Or(u.Path, "/")
	key := jarKey(host)

	j.mu.Lock()
	defer j.mu.Unlock()

	j.dropExpired(key, time.Now())

	var kept []*jarCookie
	for _, c := range j.cookies[key] {
		if c.sendsTo(https, host, path) {
			kept = append(kept, c)
		}
	}

	// the jar decides what goes, the kept cookies only add the attributes
	var cookies []*http.Cookie
	for _, c := range j.jar.Cookies(u) {
		i := slices.IndexFunc(kept, func(k *jarCookie) bool {
			return k != nil && k.Name == c.Name && k.Value == c.Value
		})
		if i < 0 {
			cookies = append(cookies, c)
			continue
		}

		cookies = append(cookies, kept[i].cookie())
		kept[i] = nil
	}

	return cookies
}

// dropExpired drops the expired cookies filed under key, as cookiejar does when it's asked for
// cookies, so one set again later is a new one. j.mu must be held.
func (j *cookieJar) dropExpired(key string, now time.Time) {
	maps.DeleteFunc(j.cookies[key], func(_ string, c *jarCookie) bool {
		return c.expired(now)
	})

	if len(j.cookies[key]) == 0 {
		delete(j.cookies, key)
	}
}

func (c *jarCookie) id() string {
	return cmp.Or(c.Domain, c.Host) + ";" + c.Path + ";" + c.Name
}

func (c *jarCookie) expired(now time.Time) bool {
	return !c.Expires.IsZero() && !c.Expires.After(now)
}

func (c *jarCookie) sendsTo(https bool, host, path string) bool {
	domain := cmp.Or(c.Domain, c.Host)
	if domain != host && (c.Domain == "" || !hasDotSuffix(host, c.Domain)) {
		return false
	}

	if path != c.Path {
		if !strings.HasPrefix(path, c.Path) {
			return false
		}

		if c.Path[len(c.Path)-1] != '/' && path[len(c.Path)] != '/' {
			return false
		}
	}

	// like browsers, localhost counts as secure
	if c.Secure && !https && !isLocalhost(domain) {
		ip, err := netip.ParseAddr(domain)
		return err == nil && ip.IsLoopback()
	}

	return true
}

// cookie is c as a Set-Cookie gives it
func (c *jarCookie) cookie() *http.Cookie {
	return &http.Cookie{
		Name:     c.Name,
		Value:    c.Value,
		Quoted:   c.Quoted,
		Domain:   c.Domain,
		Path:     c.Path,
		Expires:  c.Expires,
		Secure:   c.Secure,
		HttpOnly: c.HttpOnly,
		SameSite: c.SameSite,
	}
}

// jarURL returns u with the host the jar keys cookies by, without the port and the trailing dots,
// lowercase and a non ASCII one in punycode as net/http sends it.
func jarURL(u *url.URL) (*url.URL, string, bool) {
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, "", false
	}

	host := u.Host
	if hasPort(host) {
		var err error
		if host, _, err = net.SplitHostPort(host); err != nil {
			return nil, "", false
		}
	}

	host = strings.TrimRight(host, ".")
	if !isASCII(host) {
		var err error
		if host, err = idna.Lookup.ToASCII(host); err != nil {
			return nil, "", false
		}
	}
	host = strings.ToLower(host)

	return &url.URL{
		Scheme: u.Scheme,
		Host:   host,
		Path:   u.Path,
	}, host, true
}

func hasPort(host string) bool {
	colons := strings.Count(host, ":")
	if colons == 0 {
		return false
	}

	if colons == 1 {
		return true
	}

	return host[0] == '[' && strings.Contains(host, "]:")
}

func isASCII(s string) bool {
	for i := range len(s) {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}

	return true
}

func isIP(host string) bool {
	// hostnames can't have them, so it's an IPv6
	if strings.ContainsAny(host, ":%") {
		return true
	}

	return net.ParseIP(host) != nil
}

func isLocalhost(host string) bool {
	if i := strings.LastIndex(host, "."); i >= 0 {
		host = host[i+1:]
	}

	return host == "localhost"
}

// jarKey is the last two labels of host, or host when it's an IP
func jarKey(host string) string {
	if isIP(host) {
		return host
	}

	i := strings.LastIndex(host, ".")
	if i <= 0 {
		return host
	}

	return host[strings.LastIndex(host[:i-1], ".")+1:]
}

// cookieDomain returns the domain of a domain cookie, "" for a host only one. ok is false
// when the jar drops the cookie.
func cookieDomain(host, domain string) (string, bool) {
	if domain == "" {
		return "", true
	}

	// an IP has no subdomains, the cookie is host only
	if isIP(host) {
		return "", host == domain
	}

	domain = strings.TrimPrefix(domain, ".")
	if domain == "" || domain[0] == '.' || !isASCII(domain) || domain[len(domain)-1] == '.' {
		return "", false
	}

	domain = strings.ToLower(domain)
	if host != domain && !hasDotSuffix(host, domain) {
		return "", false
	}

	return domain, true
}

func hasDotSuffix(s, suffix string) bool {
	return len(s) > len(suffix) && s[len(s)-len(suffix)-1] == '.' && s[len(s)-len(suffix):] == suffix
}

// defaultPath is the directory of the url's path, RFC 6265 5.1.4
func defaultPath(path string) string {
	if path == "" || path[0] != '/' {
		return "/"
	}

	i := strings.LastIndex(path, "/")
	if i == 0 {
		return "/"
	}

	return path[:i]
}
