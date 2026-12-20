package browser

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/tech-engine/goscrapy/pkg/core"
	"golang.org/x/net/idna"
)

// cookieSync keeps a context's cookies and the cookie jar in step. Each side's changes since they last
// agreed go to the other, so neither gets back what it already had, e.g. an older value. When both
// changed a cookie, the last sync wins, as with two tabs.
type cookieSync struct {
	// a page's turn, held over the calls to the browser, so the pages of a session sync one at a time
	turn    chan struct{}
	cookies map[cookieKey]synced
}

// cookieKey is a cookie as the browser tells it apart
type cookieKey struct {
	// as Cookies has it, a leading dot for a domain cookie
	domain string
	path   string
	name   string
}

// synced is a cookie as the jar and the context last agreed on it. They can have it differently, the
// browser keeps the expiry in seconds and caps it, Set-Cookie drops what a value can't have.
type synced struct {
	jar     stamp
	browser stamp
	// the jar has it, so it's deleted in the context once the jar drops it. The request's own cookies
	// aren't the jar's.
	inJar bool
}

// stamp is what a change of a cookie shows in, a page that makes it partitioned or not changes it too
type stamp struct {
	value       string
	expires     time.Time
	partitioned bool
}

func newCookieSync() *cookieSync {
	return &cookieSync{
		turn:    make(chan struct{}, 1),
		cookies: make(map[cookieKey]synced),
	}
}

// lock waits for the page's turn, until ctx is done
func (s *cookieSync) lock(ctx context.Context) error {
	select {
	case s.turn <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *cookieSync) unlock() {
	<-s.turn
}

func stampOf(c *http.Cookie) stamp {
	return stamp{
		value:       c.Value,
		expires:     c.Expires,
		partitioned: c.Partitioned,
	}
}

func (s stamp) equal(o stamp) bool {
	return s.value == o.value && s.expires.Equal(o.expires) && s.partitioned == o.partitioned
}

// push sets the cookies req carries that the context doesn't have, deletes the ones the jar dropped,
// and returns req's header without its cookies. The jar's go with their attributes, the header's own
// host only on path /, and a jar cookie with the name of one of those isn't set.
func (s *cookieSync) push(ctx context.Context, cs CookieSyncer, req *http.Request) (http.Header, error) {
	header := req.Header.Clone()
	if header == nil {
		header = make(http.Header)
	}
	raw := header.Values("Cookie")
	header.Del("Cookie")

	own, removed, err := ownCookies(req, raw)
	if err != nil {
		return nil, err
	}

	jar, _ := core.ExtractCtxValue(req.Context(), "GOSCookieJar").(http.CookieJar)
	host := keyHost(req.URL)

	ownKeys := make(map[cookieKey]bool)
	for _, c := range own {
		ownKeys[keyOf(host, c)] = true
	}

	if err := s.lock(ctx); err != nil {
		return nil, err
	}
	defer s.unlock()

	// read in the page's turn, another page of the session may have just given the jar a newer one
	cookies := own
	for _, c := range jarCookies(req) {
		// the request's own of that name goes instead, one a middleware took out doesn't go
		ownName := slices.ContainsFunc(own, func(o *http.Cookie) bool {
			return o.Name == c.Name
		})
		if ownName || slices.Contains(removed, c.Name) {
			continue
		}
		cookies = append(cookies, c)
	}

	var set []*http.Cookie
	var urls []string
	for _, c := range cookies {
		k := keyOf(host, c)
		if old, ok := s.cookies[k]; ok && old.jar.equal(stampOf(c)) {
			continue
		}

		set = append(set, c)
		if u := k.url(); !slices.Contains(urls, u) {
			urls = append(urls, u)
		}
	}

	dropped := s.dropped(jar, ownKeys)
	if len(set) == 0 && len(dropped) == 0 {
		return header, nil
	}

	if len(set) > 0 {
		if err := cs.SetCookies(ctx, req.URL.String(), set); err != nil {
			return nil, fmt.Errorf("browser: set cookies: %w", err)
		}
	}

	// each at its own URL, a host only cookie may be another host's
	for _, k := range dropped {
		// Secure, a __Host- or __Secure- cookie isn't set without it
		gone := &http.Cookie{
			Name:   k.name,
			Path:   k.path,
			Secure: true,
			MaxAge: -1,
		}
		if strings.HasPrefix(k.domain, ".") {
			gone.Domain = k.domain
		}

		if err := cs.SetCookies(ctx, k.url(), []*http.Cookie{gone}); err != nil {
			return nil, fmt.Errorf("browser: set cookies: %w", err)
		}

		if u := k.url(); !slices.Contains(urls, u) {
			urls = append(urls, u)
		}
	}

	got, err := cs.CookiesFor(ctx, urls)
	if err != nil {
		return nil, fmt.Errorf("browser: cookies: %w", err)
	}

	index := func(k cookieKey) int {
		return slices.IndexFunc(got, func(g *http.Cookie) bool {
			return keyOf(host, g) == k
		})
	}

	// only what the browser took is agreed on. One it refused keeps what was agreed before, its older
	// value isn't the page's.
	for _, c := range set {
		k := keyOf(host, c)
		bc := took(got, host, c)
		if bc == nil {
			continue
		}

		s.cookies[k] = synced{
			jar:     stampOf(c),
			browser: stampOf(bc),
			inJar:   jar != nil && !slices.Contains(own, c),
		}
	}

	for _, k := range dropped {
		if index(k) < 0 {
			delete(s.cookies, k)
		}
	}
	return header, nil
}

// dropped are the cookies the jar had that it doesn't have anymore, e.g. after a plain request's
// logout, but for the request's own. s must be locked.
func (s *cookieSync) dropped(jar http.CookieJar, own map[cookieKey]bool) []cookieKey {
	if jar == nil {
		return nil
	}

	var keys []cookieKey
	for k, sc := range s.cookies {
		if sc.inJar && !own[k] {
			keys = append(keys, k)
		}
	}

	has := jarHas(jar, keys)
	keys = slices.DeleteFunc(keys, func(k cookieKey) bool {
		return has[k] != nil
	})
	sortKeys(keys)
	return keys
}

// pull returns the context's cookies that changed since the jar and the context last agreed, a deleted
// one expired, Domain as Set-Cookie has it. keep gives them to the jar and agrees on them, a snapshot
// only looks.
func (s *cookieSync) pull(ctx context.Context, pd PageDriver, cs CookieSyncer, req *http.Request, keep bool) ([]*http.Cookie, error) {
	host := keyHost(req.URL)

	if err := s.lock(ctx); err != nil {
		return nil, err
	}
	defer s.unlock()

	now, err := pd.Cookies(ctx)
	if err != nil {
		return nil, err
	}

	// a page of req's URL can set it
	settable := func(k cookieKey) bool {
		d, dotted := strings.CutPrefix(k.domain, ".")
		return host == d || dotted && strings.HasSuffix(host, k.domain)
	}

	var current []*http.Cookie
	seen := make(map[cookieKey]int)
	// a page can make a second copy of a cookie, e.g. a partitioned one next to the jar's
	twice := make(map[cookieKey]bool)
	add := func(cookies []*http.Cookie) {
		listed := len(current)
		for _, c := range cookies {
			k := keyOf(host, c)
			i, ok := seen[k]
			if !ok {
				seen[k] = len(current)
				current = append(current, c)
				continue
			}

			// a lookup gives again some the page has, one partitioned where the page's isn't, or the
			// other way, is another copy
			if i < listed && current[i].Partitioned == c.Partitioned {
				continue
			}

			// the same one listed twice isn't another copy either
			if stampOf(current[i]).equal(stampOf(c)) {
				continue
			}

			// copies of one req's page can't set stay, the first listed counts
			if !settable(k) {
				continue
			}

			twice[k] = true
			current[i] = s.pick(k, current[i], c)
		}
	}
	add(now)

	// the page has its own and its frames' cookies, one of another path or host is looked up
	var missing []cookieKey
	var urls []string
	for k := range s.cookies {
		if _, ok := seen[k]; ok {
			continue
		}

		missing = append(missing, k)
		if u := k.url(); !slices.Contains(urls, u) {
			urls = append(urls, u)
		}
	}

	if len(urls) > 0 {
		slices.Sort(urls)
		more, err := cs.CookiesFor(ctx, urls)
		if err != nil {
			return nil, err
		}
		add(more)
	}

	// a host only cookie of another host can't be set from req's URL, a render on that host has it
	elsewhere := func(k cookieKey) bool {
		return !strings.HasPrefix(k.domain, ".") && k.domain != host
	}

	var changes []change
	for _, c := range current {
		k := keyOf(host, c)
		if elsewhere(k) {
			continue
		}

		if old, ok := s.cookies[k]; ok && old.browser.equal(stampOf(c)) {
			continue
		}

		changes = append(changes, change{
			key:     k,
			browser: c,
		})
	}

	deleted := slices.DeleteFunc(missing, func(k cookieKey) bool {
		_, ok := seen[k]
		return ok || elsewhere(k)
	})
	sortKeys(deleted)

	for _, k := range deleted {
		changes = append(changes, change{
			key: k,
		})
	}

	cookies := make([]*http.Cookie, 0, len(changes))
	for _, ch := range changes {
		cookies = append(cookies, ch.setCookie())
	}

	if !keep {
		return cookies, nil
	}

	// one the context has more copies of is set again, so it keeps the one the page changed and a page
	// sends one. It's agreed on once that's its only copy.
	var again []*http.Cookie
	for i, ch := range changes {
		if ch.browser != nil && twice[ch.key] {
			again = append(again, cookies[i])
		}
	}

	kept, err := keepOne(ctx, cs, req, host, again)
	if err != nil {
		return nil, err
	}

	for i, ch := range changes {
		if bc, ok := kept[ch.key]; ok {
			changes[i].browser = bc
			delete(twice, ch.key)
		}
	}

	jar, _ := core.ExtractCtxValue(req.Context(), "GOSCookieJar").(http.CookieJar)
	if jar == nil {
		// the response gives them to the jar
		for _, ch := range changes {
			switch {
			case ch.browser == nil:
				delete(s.cookies, ch.key)
			case !twice[ch.key]:
				s.cookies[ch.key] = synced{
					browser: stampOf(ch.browser),
				}
			}
		}
		return cookies, nil
	}

	// as the response has them, so the jar knows them there
	forJar := make([]*http.Cookie, len(changes))
	keys := make([]cookieKey, len(changes))
	for i, c := range cookies {
		forJar[i], _ = http.ParseSetCookie(c.String())
		keys[i] = changes[i].key
	}

	set := slices.DeleteFunc(slices.Clone(forJar), func(c *http.Cookie) bool {
		return c == nil
	})
	if len(set) > 0 {
		jar.SetCookies(req.URL, set)
	}

	// agreed on once the jar took it. One it didn't, e.g. another host's, keeps what was agreed, so a
	// page on that host gives it to the jar.
	has := jarHas(jar, keys)
	for i, ch := range changes {
		jc := has[ch.key]
		switch {
		case ch.browser == nil && jc == nil:
			delete(s.cookies, ch.key)
		case ch.browser != nil && jc != nil && forJar[i] != nil && stampOf(jc).equal(stampOf(forJar[i])) && !twice[ch.key]:
			s.cookies[ch.key] = synced{
				jar:     stampOf(jc),
				browser: stampOf(ch.browser),
				inJar:   true,
			}
		}
	}
	return cookies, nil
}

// pick is the copy of a cookie that counts when the context has two: the one the page changed, else the
// one that expires later, as one set again with the same Max-Age does, else a partitioned one, Chrome
// keeps one only when the site asks for it
func (s *cookieSync) pick(k cookieKey, a, b *http.Cookie) *http.Cookie {
	if old, ok := s.cookies[k]; ok {
		switch {
		case old.browser.equal(stampOf(a)):
			return b
		case old.browser.equal(stampOf(b)):
			return a
		}
	}

	switch {
	case !a.Expires.IsZero() && b.Expires.After(a.Expires):
		return b
	case !b.Expires.IsZero() && a.Expires.After(b.Expires):
		return a
	case b.Partitioned && !a.Partitioned:
		return b
	}
	return a
}

// keepOne sets cookies from req's page, so the context drops its other copies of them, and returns the
// ones it then has just once, as it has them. Like push, it wins over a page that changes one in between.
func keepOne(ctx context.Context, cs CookieSyncer, req *http.Request, host string, cookies []*http.Cookie) (map[cookieKey]*http.Cookie, error) {
	if len(cookies) == 0 {
		return nil, nil
	}

	if err := cs.SetCookies(ctx, req.URL.String(), cookies); err != nil {
		return nil, err
	}

	var urls []string
	for _, c := range cookies {
		if u := keyOf(host, c).url(); !slices.Contains(urls, u) {
			urls = append(urls, u)
		}
	}

	got, err := cs.CookiesFor(ctx, urls)
	if err != nil {
		return nil, err
	}

	kept := make(map[cookieKey]*http.Cookie)
	for _, c := range cookies {
		if bc := took(got, host, c); bc != nil {
			kept[keyOf(host, c)] = bc
		}
	}
	return kept, nil
}

// took is got's copy of c when the browser took c and has no other copy of it, else nil
func took(got []*http.Cookie, host string, c *http.Cookie) *http.Cookie {
	k := keyOf(host, c)

	var one *http.Cookie
	for _, g := range got {
		if keyOf(host, g) != k {
			continue
		}

		// another copy, not the same one listed twice
		if one != nil && !stampOf(one).equal(stampOf(g)) {
			return nil
		}
		one = g
	}

	if one == nil || one.Value != c.Value {
		return nil
	}
	return one
}

// change is a cookie the context changed, browser is nil for a deleted one
type change struct {
	key     cookieKey
	browser *http.Cookie
}

// setCookie is the change as Set-Cookie has it, a host only cookie without Domain
func (ch change) setCookie() *http.Cookie {
	c := &http.Cookie{
		Name:   ch.key.name,
		Domain: ch.key.domain,
		Path:   ch.key.path,
		MaxAge: -1,
	}
	if ch.browser != nil {
		cc := *ch.browser
		c = &cc
	}

	if !strings.HasPrefix(ch.key.domain, ".") {
		c.Domain = ""
	}
	return c
}

// ownCookies are the cookies of the Cookie header that aren't the jar's copies, host only on path /,
// and the names of the jar's copies a middleware after the jar took out
func ownCookies(req *http.Request, raw []string) (own []*http.Cookie, removed []string, err error) {
	copies, _ := core.ExtractCtxValue(req.Context(), "GOSCookies").([]*http.Cookie)
	copies = slices.Clone(copies)

	var sent []*http.Cookie
	if len(raw) > 0 {
		sent, err = http.ParseCookie(strings.Join(raw, "; "))
		if err != nil {
			return nil, nil, core.Permanent(fmt.Errorf("browser: %w", err))
		}
	}

	for _, c := range sent {
		i := slices.IndexFunc(copies, func(j *http.Cookie) bool {
			return j != nil && j.Name == c.Name && j.Value == c.Value
		})
		if i >= 0 {
			copies[i] = nil
			continue
		}

		own = append(own, &http.Cookie{
			Name:   c.Name,
			Value:  c.Value,
			Quoted: c.Quoted,
			Path:   "/",
		})
	}

	for _, c := range copies {
		if c != nil {
			removed = append(removed, c.Name)
		}
	}
	return own, removed, nil
}

// jarCookies are the cookie jar's cookies for req's URL as it has them now, with a leading dot for a
// domain cookie. Without the jar itself they're the ones it sent.
func jarCookies(req *http.Request) []*http.Cookie {
	var cookies []*http.Cookie
	if jar, ok := core.ExtractCtxValue(req.Context(), "GOSCookieJar").(http.CookieJar); ok {
		cookies = jar.Cookies(req.URL)
	} else {
		cookies, _ = core.ExtractCtxValue(req.Context(), "GOSCookies").([]*http.Cookie)
	}
	return dotted(cookies)
}

// jarHas returns the jar's cookies of keys, each looked up at its own URL
func jarHas(jar http.CookieJar, keys []cookieKey) map[cookieKey]*http.Cookie {
	has := make(map[cookieKey]*http.Cookie)
	if jar == nil {
		return has
	}

	looked := make(map[string]bool)
	for _, k := range keys {
		raw := k.url()
		if looked[raw] {
			continue
		}
		looked[raw] = true

		u, err := url.Parse(raw)
		if err != nil {
			continue
		}

		host := keyHost(u)
		for _, c := range dotted(jar.Cookies(u)) {
			has[keyOf(host, c)] = c
		}
	}
	return has
}

// dotted are copies of the jar's cookies with a leading dot for a domain cookie, as the browser has it
func dotted(cookies []*http.Cookie) []*http.Cookie {
	var out []*http.Cookie
	for _, c := range cookies {
		dc := *c
		if dc.Domain != "" {
			dc.Domain = "." + strings.TrimPrefix(dc.Domain, ".")
		}
		out = append(out, &dc)
	}
	return out
}

// keyHost is u's host as the browser keys cookies, lower case and in punycode
func keyHost(u *url.URL) string {
	host := strings.ToLower(u.Hostname())
	if ascii, err := idna.Lookup.ToASCII(host); err == nil {
		return ascii
	}
	return host
}

// keyOf is c's key, a host only cookie without Domain is host's
func keyOf(host string, c *http.Cookie) cookieKey {
	return cookieKey{
		domain: strings.ToLower(cmp.Or(c.Domain, host)),
		path:   cmp.Or(c.Path, "/"),
		name:   c.Name,
	}
}

// url is one the cookie is sent to, https gets the secure ones too
func (k cookieKey) url() string {
	host := strings.TrimPrefix(k.domain, ".")
	if ip, err := netip.ParseAddr(host); err == nil && ip.Is6() {
		host = "[" + host + "]"
	}
	return "https://" + host + k.path
}

func sortKeys(keys []cookieKey) {
	slices.SortFunc(keys, func(a, b cookieKey) int {
		return cmp.Or(
			strings.Compare(a.domain, b.domain),
			strings.Compare(a.path, b.path),
			strings.Compare(a.name, b.name),
		)
	})
}
