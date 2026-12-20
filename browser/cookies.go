package browser

import (
	"cmp"
	"context"
	"encoding/binary"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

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
	// a shared browser's, its own cookies win over the ones the jar loaded from its store and didn't
	// change since, until they're synced once, so a profile's login isn't replaced with an older saved one
	shared bool
	// a shared browser's cookies the jar and the context both deleted since it last closed cleanly, the
	// jar's loaded copy is compared no more
	deleted map[cookieKey]bool
	// the browser didn't close cleanly since, it may have lost what they agreed on
	unclean bool
}

// copies are the copies of cookies a context has, by key
type copies map[cookieKey][]stamp

// loadedJar is a cookie jar that tells the cookies it loaded from its store, as goscrapy's do
type loadedJar interface {
	Loaded(u *url.URL) []*http.Cookie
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
	// held back for the context's copy, a page gives it to the jar, so the jar's doesn't go in again
	held bool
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
		deleted: make(map[cookieKey]bool),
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
// and returns req's header without its cookies, on a shared browser also what the context has before
// the page. The jar's go with their attributes, the header's own host only on path /, and a jar cookie
// with the name of one of those isn't set.
func (s *cookieSync) push(ctx context.Context, cs CookieSyncer, req *http.Request) (http.Header, copies, error) {
	header := req.Header.Clone()
	if header == nil {
		header = make(http.Header)
	}
	raw := header.Values("Cookie")
	header.Del("Cookie")

	own, removed, err := ownCookies(req, raw)
	if err != nil {
		return nil, nil, err
	}

	jar, _ := core.ExtractCtxValue(req.Context(), "GOSCookieJar").(http.CookieJar)
	host := keyHost(req.URL)

	ownKeys := make(map[cookieKey]bool)
	for _, c := range own {
		ownKeys[keyOf(host, c)] = true
	}

	if err := s.lock(ctx); err != nil {
		return nil, nil, err
	}
	defer s.unlock()

	if err := s.restore(ctx, cs, jar); err != nil {
		return nil, nil, err
	}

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
	for _, c := range cookies {
		if old, ok := s.cookies[keyOf(host, c)]; ok && old.jar.equal(stampOf(c)) {
			continue
		}
		set = append(set, c)
	}

	var loaded []*http.Cookie
	if s.shared {
		if lj, ok := jar.(loadedJar); ok {
			loaded = dotted(lj.Loaded(req.URL))
		}

		if set, err = s.contextWins(ctx, cs, host, set, own, loaded); err != nil {
			return nil, nil, err
		}
	}

	var urls []string
	for _, c := range set {
		if u := keyOf(host, c).url(); !slices.Contains(urls, u) {
			urls = append(urls, u)
		}
	}

	dropped := s.dropped(host, jar, ownKeys, loaded)
	if len(set) == 0 && len(dropped) == 0 && !s.shared {
		return header, nil, nil
	}

	if len(set) > 0 {
		if err := cs.SetCookies(ctx, req.URL.String(), set); err != nil {
			return nil, nil, fmt.Errorf("browser: set cookies: %w", err)
		}
	}

	// each at its own URL, a host only cookie may be another host's
	for _, k := range dropped {
		if err := cs.SetCookies(ctx, k.url(), []*http.Cookie{k.deletion()}); err != nil {
			return nil, nil, fmt.Errorf("browser: set cookies: %w", err)
		}

		if u := k.url(); !slices.Contains(urls, u) {
			urls = append(urls, u)
		}
	}

	// the profile's cookies have no base, the page's copy of one is told apart from them by what was there
	if s.shared {
		urls = append(urls, req.URL.String())
	}

	got, err := cs.CookiesFor(ctx, urls)
	if err != nil {
		return nil, nil, fmt.Errorf("browser: cookies: %w", err)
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
			s.gone(k)
		}
	}

	if !s.shared {
		return header, nil, nil
	}

	had := make(copies)
	for _, g := range got {
		k := keyOf(host, g)
		had[k] = append(had[k], stampOf(g))
	}
	return header, had, nil
}

// contextWins takes out of set the cookies the jar has as it loaded them, the context has and they
// haven't synced yet, the context's may be newer. One it has as the jar does is agreed on, another counts
// as changed by the page, so the jar gets it wherever the page ends up. One it doesn't have goes in, a
// new profile can't be told from a logged out one. s must be locked.
func (s *cookieSync) contextWins(ctx context.Context, cs CookieSyncer, host string, set, own, loaded []*http.Cookie) ([]*http.Cookie, error) {
	unsynced := s.unsynced(host, loaded)
	older := func(c *http.Cookie) bool {
		if slices.Contains(own, c) {
			return false
		}

		return slices.ContainsFunc(unsynced, func(l *http.Cookie) bool {
			return keyOf(host, l) == keyOf(host, c) && stampOf(l).equal(stampOf(c))
		})
	}

	var urls []string
	for _, c := range set {
		if u := keyOf(host, c).url(); older(c) && !slices.Contains(urls, u) {
			urls = append(urls, u)
		}
	}

	if len(urls) == 0 {
		return set, nil
	}

	got, err := cs.CookiesFor(ctx, urls)
	if err != nil {
		return nil, fmt.Errorf("browser: cookies: %w", err)
	}

	var push []*http.Cookie
	for _, c := range set {
		if !older(c) {
			push = append(push, c)
			continue
		}

		k := keyOf(host, c)
		has := slices.ContainsFunc(got, func(g *http.Cookie) bool {
			return keyOf(host, g) == k
		})
		if !has {
			push = append(push, c)
			continue
		}

		browser := stampOf(c)
		bc := took(got, host, c)
		if bc != nil {
			browser = stampOf(bc)
		}

		s.cookies[k] = synced{
			jar:     stampOf(c),
			browser: browser,
			inJar:   true,
			held:    bc == nil,
		}
	}
	return push, nil
}

// restart is for the next browser of a profile, once this one closed. The profile keeps what they agreed
// on but for the session cookies and the expired ones, so the jar puts them back. When it didn't close
// cleanly it may have lost any, restore sets the jar's again then. A held one isn't agreed on, the next
// browser's copy is told apart again.
func (s *cookieSync) restart(clean bool) {
	s.turn <- struct{}{}
	defer s.unlock()

	// a clean one that didn't restore still misses what the one before lost
	unclean := !clean || s.unclean

	now := time.Now()
	for k, sc := range s.cookies {
		switch {
		case sc.held:
			delete(s.cookies, k)
		case unclean && sc.inJar:
			// restore sets the jar's again
		case !sc.browser.expires.After(now):
			delete(s.cookies, k)
		}
	}

	if unclean {
		s.unclean = true
		return
	}
	clear(s.deleted)
}

// restore makes the profile what they agreed on again after an unclean close, before a page can see
// what it lost. The jar's cookies are set again and the deleted ones deleted again, each at its own URL,
// over http when it isn't Secure, the browser makes one set over https Secure. An error that may pass is
// tried again at the next push. s must be locked.
func (s *cookieSync) restore(ctx context.Context, cs CookieSyncer, jar http.CookieJar) error {
	// it's left to a render with the jar
	if !s.unclean || jar == nil {
		return nil
	}

	var keys []cookieKey
	for k, sc := range s.cookies {
		if sc.inJar {
			keys = append(keys, k)
		}
	}
	for k := range s.deleted {
		if _, ok := s.cookies[k]; !ok {
			keys = append(keys, k)
		}
	}
	sortKeys(keys)
	has := jarHas(jar, keys)

	// dropped deletes the ones the jar dropped since
	keys = slices.DeleteFunc(keys, func(k cookieKey) bool {
		_, ok := s.cookies[k]
		return ok && has[k] == nil
	})

	at := func(k cookieKey) string {
		if c := has[k]; c != nil && !c.Secure {
			return "http://" + strings.TrimPrefix(k.url(), "https://")
		}
		return k.url()
	}

	sets := make(map[string][]*http.Cookie)
	var urls []string
	for _, k := range keys {
		c := has[k]
		if c == nil {
			c = k.deletion()
		}

		u := at(k)
		if _, ok := sets[u]; !ok {
			urls = append(urls, u)
		}
		sets[u] = append(sets[u], c)
	}

	// a URL the browser won't ever take isn't looked up
	failed := make(map[string]bool)
	for _, u := range urls {
		err := cs.SetCookies(ctx, u, sets[u])
		if err != nil && !core.IsPermanent(err) {
			return fmt.Errorf("browser: set cookies: %w", err)
		}
		failed[u] = err != nil
	}

	var lookups []string
	for _, k := range keys {
		if u := k.url(); has[k] != nil && !failed[at(k)] && !slices.Contains(lookups, u) {
			lookups = append(lookups, u)
		}
	}

	var got []*http.Cookie
	if len(lookups) > 0 {
		var err error
		if got, err = cs.CookiesFor(ctx, lookups); err != nil && !core.IsPermanent(err) {
			return fmt.Errorf("browser: cookies: %w", err)
		}
	}

	s.unclean = false
	for _, k := range keys {
		c := has[k]
		if c == nil {
			continue
		}

		sc := synced{
			jar:   stampOf(c),
			inJar: true,
		}

		// the copy it has of one it refused doesn't go to the jar, the jar's goes in when it's sent
		bc := took(got, k.domain, c)
		if bc == nil {
			i := slices.IndexFunc(got, func(g *http.Cookie) bool {
				return keyOf(k.domain, g) == k
			})
			if i < 0 {
				delete(s.cookies, k)
				continue
			}
			sc.jar, bc = s.cookies[k].jar, got[i]
		}

		sc.browser = stampOf(bc)
		s.cookies[k] = sc
	}
	return nil
}

// unsynced are the cookies of loaded that haven't synced since the jar loaded them. s must be locked.
func (s *cookieSync) unsynced(host string, loaded []*http.Cookie) []*http.Cookie {
	return slices.DeleteFunc(slices.Clone(loaded), func(c *http.Cookie) bool {
		k := keyOf(host, c)
		_, ok := s.cookies[k]
		_, gone := s.deleted[k]
		return ok || gone
	})
}

// gone is for a cookie the jar and the context both deleted. s must be locked.
func (s *cookieSync) gone(k cookieKey) {
	delete(s.cookies, k)
	if s.shared {
		s.deleted[k] = true
	}
}

// dropped are the cookies the jar had that it doesn't have anymore, e.g. after a plain request's
// logout, but for the request's own. On a shared browser also the ones of loaded it dropped before
// they synced. s must be locked.
func (s *cookieSync) dropped(host string, jar http.CookieJar, own map[cookieKey]bool, loaded []*http.Cookie) []cookieKey {
	if jar == nil {
		return nil
	}

	var keys []cookieKey
	for k, sc := range s.cookies {
		if sc.inJar && !own[k] {
			keys = append(keys, k)
		}
	}

	for _, c := range s.unsynced(host, loaded) {
		if k := keyOf(host, c); !own[k] {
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
// one expired, Domain as Set-Cookie has it. had is what push found before the page. keep gives them to
// the jar and agrees on them, a snapshot only looks.
func (s *cookieSync) pull(ctx context.Context, pd PageDriver, cs CookieSyncer, req *http.Request, had copies, keep bool) ([]*http.Cookie, error) {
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
			current[i] = s.pick(k, current[i], c, had[k])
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
			s.gone(ch.key)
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
// one that wasn't in had, the copies before the page, else the one that expires later, as one set again
// with the same Max-Age does, else a partitioned one, Chrome keeps one only when the site asks for it
func (s *cookieSync) pick(k cookieKey, a, b *http.Cookie, had []stamp) *http.Cookie {
	if old, ok := s.cookies[k]; ok {
		switch {
		case old.browser.equal(stampOf(a)):
			return b
		case old.browser.equal(stampOf(b)):
			return a
		}
	}

	hadA := slices.ContainsFunc(had, stampOf(a).equal)
	hadB := slices.ContainsFunc(had, stampOf(b).equal)

	switch {
	case hadA && !hadB:
		return b
	case hadB && !hadA:
		return a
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

// keyHost is u's host as the browser has it in a cookie's domain
func keyHost(u *url.URL) string {
	return keyDomain(u.Hostname())
}

// keyDomain is a cookie's domain as Chrome has it, lower case and in punycode, an IP as Chrome writes
// it, an IPv6 one in brackets, so a driver's other forms of a host key the same
func keyDomain(domain string) string {
	if isASCII(domain) && !strings.Contains(domain, ":") {
		return strings.ToLower(domain)
	}

	host, dotted := strings.CutPrefix(strings.ToLower(domain), ".")
	if ip, err := netip.ParseAddr(strings.Trim(host, "[]")); err == nil {
		switch {
		case ip.Is4In6():
			// Chrome has ::ffff:127.0.0.1 as ::ffff:7f00:1
			b := ip.As16()
			return fmt.Sprintf("[::ffff:%x:%x]", binary.BigEndian.Uint16(b[12:]), binary.BigEndian.Uint16(b[14:]))
		case ip.Is6():
			return "[" + ip.String() + "]"
		}
		return ip.String()
	}

	if ascii, err := hostNames.ToASCII(host); err == nil {
		host = ascii
	}

	if dotted {
		return "." + host
	}
	return host
}

func isASCII(s string) bool {
	for i := range len(s) {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}

	return true
}

// hostNames maps a host as Chrome does, an underscore and any hyphens allowed
var hostNames = idna.New(
	idna.MapForLookup(),
	idna.Transitional(false),
	idna.StrictDomainName(false),
	idna.CheckHyphens(false),
	idna.BidiRule(),
)

// keyOf is c's key, a host only cookie without Domain is host's
func keyOf(host string, c *http.Cookie) cookieKey {
	return cookieKey{
		domain: keyDomain(cmp.Or(c.Domain, host)),
		path:   cmp.Or(c.Path, "/"),
		name:   c.Name,
	}
}

// url is one the cookie is sent to, https gets the secure ones too
func (k cookieKey) url() string {
	return "https://" + strings.TrimPrefix(k.domain, ".") + k.path
}

// deletion is the cookie that deletes k's. It's Secure, a __Host- or __Secure- cookie isn't set without
// it.
func (k cookieKey) deletion() *http.Cookie {
	c := &http.Cookie{
		Name:   k.name,
		Path:   k.path,
		Secure: true,
		MaxAge: -1,
	}
	if strings.HasPrefix(k.domain, ".") {
		c.Domain = k.domain
	}
	return c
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
