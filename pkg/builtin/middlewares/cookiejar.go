package middlewares

import (
	"cmp"
	"encoding/json"
	"fmt"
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
// can be saved and passed on. It works out their host, domain and path the way cookiejar does.
type cookieJar struct {
	jar *cookiejar.Jar

	mu sync.Mutex
	// filed like cookiejar does, by jarKey then by domain, path and name
	cookies map[string]map[string]*jarCookie
	seq     uint64
	// a kept cookie changed since the last save
	changed bool
	// the cookies it loaded from the store, filed like cookies
	loaded map[string]map[string]*jarCookie
}

// jarCookie is a cookie the jar took, as it's saved
type jarCookie struct {
	Name   string `json:"name"`
	Value  string `json:"value"`
	Quoted bool   `json:"quoted,omitzero"`
	// the host it came from
	Host string `json:"host"`
	// empty for a host only cookie
	Domain string `json:"domain,omitzero"`
	Path   string `json:"path"`
	// zero for a session cookie
	Expires  time.Time `json:"expires,omitzero"`
	Secure   bool      `json:"secure,omitzero"`
	HttpOnly bool      `json:"http_only,omitzero"`
	// Strict, Lax or None
	SameSite    string `json:"same_site,omitzero"`
	Partitioned bool   `json:"partitioned,omitzero"`
	// the order they were set in
	seq uint64
}

// savedJar is a saved jar, its cookies in the order they were set
type savedJar struct {
	V       int          `json:"v"`
	Cookies []*jarCookie `json:"cookies"`
}

var sameSiteModes = map[string]http.SameSite{
	"Strict": http.SameSiteStrictMode,
	"Lax":    http.SameSiteLaxMode,
	"None":   http.SameSiteNoneMode,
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

		// cookiejar drops a cookie whose Domain is the IP host written another way, e.g. [::1]
		if c.Domain != "" && isIP(host) {
			if ip, err := netip.ParseAddr(strings.Trim(c.Domain, "[]")); err == nil && ip.String() == host {
				own := *c
				own.Domain = ""
				c = &own
			}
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
			Name:        c.Name,
			Value:       c.Value,
			Quoted:      c.Quoted,
			Host:        host,
			Domain:      domain,
			Path:        path,
			Expires:     c.Expires,
			Secure:      c.Secure,
			HttpOnly:    c.HttpOnly,
			Partitioned: c.Partitioned,
		}

		for name, mode := range sameSiteModes {
			if c.SameSite == mode {
				jc.SameSite = name
			}
		}

		id := jc.id()
		if c.MaxAge < 0 || jc.expired(now) {
			if _, ok := j.cookies[key][id]; ok {
				delete(j.cookies[key], id)
				j.changed = true
			}
			continue
		}

		if j.cookies[key] == nil {
			j.cookies[key] = make(map[string]*jarCookie)
		}

		if old, ok := j.cookies[key][id]; ok {
			jc.seq = old.seq
			// sites often set the same cookie again
			if old.same(jc) {
				continue
			}
		} else {
			j.seq++
			jc.seq = j.seq
		}
		j.cookies[key][id] = jc
		j.changed = true
	}
}

// saved returns the kept cookies to save, ok is false when none changed since the last call
func (j *cookieJar) saved(dropSession bool) (data []byte, ok bool, err error) {
	j.mu.Lock()
	defer j.mu.Unlock()

	if !j.changed {
		return nil, false, nil
	}

	now := time.Now()
	saved := savedJar{
		V:       1,
		Cookies: []*jarCookie{},
	}
	for _, filed := range j.cookies {
		for _, c := range filed {
			if c.expired(now) || dropSession && c.Expires.IsZero() {
				continue
			}
			saved.Cookies = append(saved.Cookies, c)
		}
	}

	slices.SortFunc(saved.Cookies, func(a, b *jarCookie) int {
		return cmp.Compare(a.seq, b.seq)
	})

	if data, err = json.Marshal(saved); err != nil {
		return nil, false, err
	}

	j.changed = false
	return data, true, nil
}

// unsaved marks the jar changed again, after a failed save
func (j *cookieJar) unsaved() {
	j.mu.Lock()
	defer j.mu.Unlock()

	j.changed = true
}

// load sets the saved cookies again, as from the hosts they came from
func (j *cookieJar) load(data []byte) error {
	var saved savedJar
	if err := json.Unmarshal(data, &saved); err != nil {
		return err
	}

	if saved.V != 1 {
		return fmt.Errorf("unknown version %d", saved.V)
	}

	now := time.Now()
	for _, c := range saved.Cookies {
		u := &url.URL{
			Scheme: "https",
			Host:   c.Host,
		}
		j.setCookies(u, []*http.Cookie{
			c.cookie(),
		}, now)
	}

	j.mu.Lock()
	defer j.mu.Unlock()

	// a kept cookie isn't changed, a new one replaces it
	j.loaded = make(map[string]map[string]*jarCookie, len(j.cookies))
	for key, filed := range j.cookies {
		j.loaded[key] = maps.Clone(filed)
	}

	j.changed = false
	return nil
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

// loadedFor returns the cookies the jar loaded from the store that it sends to u, as it loaded them
func (j *cookieJar) loadedFor(u *url.URL, now time.Time) []*http.Cookie {
	u, host, ok := jarURL(u)
	if !ok {
		return nil
	}

	https := u.Scheme == "https"
	path := cmp.Or(u.Path, "/")

	j.mu.Lock()
	defer j.mu.Unlock()

	var loaded []*jarCookie
	for _, c := range j.loaded[jarKey(host)] {
		if !c.expired(now) && c.sendsTo(https, host, path) {
			loaded = append(loaded, c)
		}
	}

	slices.SortFunc(loaded, func(a, b *jarCookie) int {
		return cmp.Compare(a.seq, b.seq)
	})

	cookies := make([]*http.Cookie, 0, len(loaded))
	for _, c := range loaded {
		cookies = append(cookies, c.cookie())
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
		Name:        c.Name,
		Value:       c.Value,
		Quoted:      c.Quoted,
		Domain:      c.Domain,
		Path:        c.Path,
		Expires:     c.Expires,
		Secure:      c.Secure,
		HttpOnly:    c.HttpOnly,
		SameSite:    sameSiteModes[c.SameSite],
		Partitioned: c.Partitioned,
	}
}

// same reports whether o is c set again
func (c *jarCookie) same(o *jarCookie) bool {
	a, b := *c, *o
	a.Expires, b.Expires = time.Time{}, time.Time{}

	return a == b && c.Expires.Equal(o.Expires)
}

// jarURL returns u with the host the jar keys cookies by, without the port and the trailing dots,
// lowercase, a non ASCII one in punycode and an IP in one form, as a browser has them.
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
	if ip, err := netip.ParseAddr(strings.Trim(host, "[]")); err == nil {
		// cookiejar keys an IPv6 one without a port apart from the same host with one
		host = ip.String()
	} else if !isASCII(host) {
		if host, err = hostNames.ToASCII(host); err != nil {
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

// hostNames maps a host as browsers do, an underscore and any hyphens allowed
var hostNames = idna.New(
	idna.MapForLookup(),
	idna.Transitional(false),
	idna.StrictDomainName(false),
	idna.CheckHyphens(false),
	idna.BidiRule(),
)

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
