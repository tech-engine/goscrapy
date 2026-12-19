package middlewares

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tech-engine/goscrapy/pkg/core"
	"github.com/tech-engine/goscrapy/pkg/middlewaremanager"
)

// memStore keeps jars in memory and counts the saves
type memStore struct {
	mu      sync.Mutex
	data    map[string][]byte
	saves   int
	loadErr error
	saveErr error
}

func newMemStore() *memStore {
	return &memStore{
		data: make(map[string][]byte),
	}
}

func (s *memStore) Load(_ context.Context, jar string) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.loadErr != nil {
		return nil, s.loadErr
	}

	return s.data[jar], nil
}

func (s *memStore) Save(_ context.Context, jar string, data []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.saveErr != nil {
		return s.saveErr
	}

	s.data[jar] = data
	s.saves++
	return nil
}

func (s *memStore) set(f func(s *memStore)) {
	s.mu.Lock()
	defer s.mu.Unlock()

	f(s)
}

func (s *memStore) savesDone() int {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.saves
}

// cookieSite sets the cookies in the query's set and echoes the Cookie header it got
var cookieSite = middlewaremanager.MiddlewareFunc(func(req *http.Request) (*http.Response, error) {
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{},
		Body:       http.NoBody,
		Request:    req,
	}

	for _, c := range req.URL.Query()["set"] {
		resp.Header.Add("Set-Cookie", c)
	}
	resp.Header.Set("X-Cookie", req.Header.Get("Cookie"))
	return resp, nil
})

// jarGet gets rawURL with the named jar, setting the cookies in set
func jarGet(t *testing.T, rt http.RoundTripper, jar, rawURL string, set ...string) (*http.Response, error) {
	t.Helper()

	u, err := url.Parse(rawURL)
	require.NoError(t, err)

	u.RawQuery = url.Values{
		"set": set,
	}.Encode()

	req, err := http.NewRequest(http.MethodGet, u.String(), nil)
	require.NoError(t, err)

	req = req.WithContext(core.InjectCtxValue(req.Context(), "GOSCookieJarKey", jar))
	return rt.RoundTrip(req)
}

// sentCookie returns the Cookie header jar sends to rawURL
func sentCookie(t *testing.T, rt http.RoundTripper, jar, rawURL string) string {
	t.Helper()

	resp, err := jarGet(t, rt, jar, rawURL)
	require.NoError(t, err)
	return resp.Header.Get("X-Cookie")
}

func closeJar(t *testing.T, rt http.RoundTripper) error {
	t.Helper()

	c, ok := rt.(interface{ Close() error })
	require.True(t, ok, "the jar is an io.Closer")
	return c.Close()
}

func TestPersistentCookieJar(t *testing.T) {
	dir := t.TempDir()
	newJar := func(opts ...CookieJarOpts) http.RoundTripper {
		return PersistentCookieJar(NewFileCookieStore(dir), opts...)(cookieSite)
	}

	rt := newJar()
	_, err := jarGet(t, rt, "acc1", "http://www.example.com/login", "sid=1; Domain=example.com; Max-Age=3600; HttpOnly", "pref=a")
	require.NoError(t, err)
	require.NoError(t, closeJar(t, rt))
	assert.FileExists(t, filepath.Join(dir, "acc1.json"))

	rt = newJar()
	assert.Equal(t, "sid=1; pref=a", sentCookie(t, rt, "acc1", "http://www.example.com/"), "loaded")
	assert.Equal(t, "sid=1", sentCookie(t, rt, "acc1", "http://api.example.com/"), "still a domain cookie")
	assert.Empty(t, sentCookie(t, rt, "acc2", "http://www.example.com/"), "jars are apart")

	// the attributes survive for the browser
	req, err := http.NewRequest(http.MethodGet, "http://api.example.com/", nil)
	require.NoError(t, err)

	var got []*http.Cookie
	browser := PersistentCookieJar(NewFileCookieStore(dir))(middlewaremanager.MiddlewareFunc(func(req *http.Request) (*http.Response, error) {
		got, _ = core.ExtractCtxValue(req.Context(), "GOSCookies").([]*http.Cookie)
		return cookieSite(req)
	}))
	_, err = browser.RoundTrip(req.WithContext(core.InjectCtxValue(req.Context(), "GOSCookieJarKey", "acc1")))
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, "example.com", got[0].Domain)
	assert.True(t, got[0].HttpOnly)
	assert.WithinDuration(t, time.Now().Add(time.Hour), got[0].Expires, time.Minute)

	require.NoError(t, closeJar(t, browser))
	require.NoError(t, closeJar(t, rt))

	rt = newJar(CookieJarOpts{
		DropSession: true,
	})
	_, err = jarGet(t, rt, "acc1", "http://www.example.com/", "pref=b")
	require.NoError(t, err)
	require.NoError(t, closeJar(t, rt))

	rt = newJar()
	assert.Equal(t, "sid=1", sentCookie(t, rt, "acc1", "http://www.example.com/"), "session cookies dropped")
	require.NoError(t, closeJar(t, rt))
}

func TestPersistentCookieJarLoaded(t *testing.T) {
	store := newMemStore()

	rt := PersistentCookieJar(store)(cookieSite)
	_, err := jarGet(t, rt, "acc1", "http://www.example.com/", "sid=1; Max-Age=3600", "pref=a; Max-Age=3600")
	require.NoError(t, err)
	require.NoError(t, closeJar(t, rt))

	// a browser asks the jar what it loaded, to tell what it got in this run
	var loaded []*http.Cookie
	browser := middlewaremanager.MiddlewareFunc(func(req *http.Request) (*http.Response, error) {
		jar, ok := core.ExtractCtxValue(req.Context(), "GOSCookieJar").(interface {
			Loaded(u *url.URL) []*http.Cookie
		})
		require.True(t, ok)

		loaded = jar.Loaded(req.URL)
		return cookieSite(req)
	})

	rt = PersistentCookieJar(store)(browser)
	defer closeJar(t, rt)

	_, err = jarGet(t, rt, "acc1", "http://www.example.com/", "sid=2; Max-Age=3600")
	require.NoError(t, err)

	assert.Equal(t, "sid=2; pref=a", sentCookie(t, rt, "acc1", "http://www.example.com/"))
	require.Len(t, loaded, 2)
	assert.Equal(t, "sid", loaded[0].Name)
	assert.Equal(t, "1", loaded[0].Value)
	assert.Equal(t, "pref", loaded[1].Name)

	// a jar of this run only has none
	_, err = jarGet(t, MultiCookieJar(browser), "acc1", "http://www.example.com/", "sid=1")
	require.NoError(t, err)
	assert.Empty(t, loaded)
}

func TestPersistentCookieJarSaves(t *testing.T) {
	store := newMemStore()
	rt := PersistentCookieJar(store, CookieJarOpts{
		SaveEvery: 10 * time.Millisecond,
	})(cookieSite)

	_, err := jarGet(t, rt, "acc1", "http://www.example.com/", "sid=1")
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		return store.savesDone() == 1
	}, 5*time.Second, 5*time.Millisecond, "saved while running")

	_, err = jarGet(t, rt, "acc1", "http://www.example.com/", "sid=1")
	require.NoError(t, err)
	time.Sleep(50 * time.Millisecond)
	assert.Equal(t, 1, store.savesDone(), "the same cookie again isn't saved")

	require.NoError(t, closeJar(t, rt))
	assert.Equal(t, 1, store.savesDone(), "nothing left to save")

	rt = PersistentCookieJar(store, CookieJarOpts{
		SaveEvery: -1,
	})(cookieSite)
	_, err = jarGet(t, rt, "acc1", "http://www.example.com/", "sid=2")
	require.NoError(t, err)
	time.Sleep(50 * time.Millisecond)
	assert.Equal(t, 1, store.savesDone(), "only saved on close")

	require.NoError(t, closeJar(t, rt))
	assert.Equal(t, 2, store.savesDone())
}

func TestPersistentCookieJarLoadError(t *testing.T) {
	store := newMemStore()
	errDown := errors.New("store down")
	store.set(func(s *memStore) {
		s.loadErr = errDown
	})

	rt := PersistentCookieJar(store)(cookieSite)
	_, err := jarGet(t, rt, "acc1", "http://www.example.com/", "sid=1")
	require.ErrorIs(t, err, errDown)
	assert.ErrorContains(t, err, `cookie jar "acc1"`)

	store.set(func(s *memStore) {
		s.loadErr = nil
		s.data["acc2"] = []byte("{")
	})

	_, err = jarGet(t, rt, "acc1", "http://www.example.com/", "sid=1")
	require.NoError(t, err, "loaded again on the next request")

	_, err = jarGet(t, rt, "acc2", "http://www.example.com/", "sid=1")
	assert.ErrorContains(t, err, `cookie jar "acc2"`)

	require.NoError(t, closeJar(t, rt))
	assert.Equal(t, "{", string(store.data["acc2"]), "a jar that failed to load isn't saved over")
	assert.Equal(t, 1, store.saves)
}

func TestPersistentCookieJarSaveError(t *testing.T) {
	store := newMemStore()
	errFull := errors.New("disk full")
	store.set(func(s *memStore) {
		s.saveErr = errFull
	})

	rt := PersistentCookieJar(store)(cookieSite)
	_, err := jarGet(t, rt, "acc1", "http://www.example.com/", "sid=1")
	require.NoError(t, err)

	err = closeJar(t, rt)
	require.ErrorIs(t, err, errFull)
	assert.ErrorContains(t, err, `cookie jar "acc1"`)

	store.set(func(s *memStore) {
		s.saveErr = nil
	})
	require.NoError(t, closeJar(t, rt))
	assert.Equal(t, 1, store.savesDone(), "saved once the store is back")
}

func TestPersistentCookieJarConcurrent(t *testing.T) {
	store := newMemStore()
	rt := PersistentCookieJar(store, CookieJarOpts{
		SaveEvery: time.Millisecond,
	})(cookieSite)

	var wg sync.WaitGroup
	for i := range 8 {
		for j := range 20 {
			wg.Go(func() {
				_, err := jarGet(t, rt, fmt.Sprintf("acc%d", i), "http://www.example.com/", fmt.Sprintf("c%d=%d", j, i))
				assert.NoError(t, err)
			})
		}
	}
	wg.Wait()
	require.NoError(t, closeJar(t, rt))

	rt = PersistentCookieJar(store)(cookieSite)
	for i := range 8 {
		header := sentCookie(t, rt, fmt.Sprintf("acc%d", i), "http://www.example.com/")
		for j := range 20 {
			assert.Contains(t, header, fmt.Sprintf("c%d=%d", j, i))
		}
	}
	require.NoError(t, closeJar(t, rt))
}

func TestCookieFileName(t *testing.T) {
	tests := map[string]string{
		"":         "_default.json",
		"acc1":     "acc1.json",
		"Acc1":     "%41cc1.json",
		"_default": "%5Fdefault.json",
		"a b/c\\d": "a%20b%2Fc%5Cd.json",
		"..":       "...json",
		"50%":      "50%25.json",
		"con":      "%63on.json",
		"con.x":    "%63on.x.json",
		"lpt1":     "%6Cpt1.json",
		"console":  "console.json",
		"ü":        "%C3%BC.json",
	}

	for jar, want := range tests {
		assert.Equal(t, want, cookieFileName(jar), "%q", jar)
	}

	long := strings.Repeat("A", 100)
	names := map[string]bool{}
	for _, jar := range []string{
		long,
		long + "B",
		long + "C",
		strings.Repeat("a", maxCookieFileName),
		strings.Repeat("a", maxCookieFileName+1),
		strings.Repeat("a", maxCookieFileName+2),
	} {
		name := cookieFileName(jar)
		assert.LessOrEqual(t, len(name), maxCookieFileName+len(".json"), "%q", jar)
		assert.False(t, names[name], "%q got the name of another jar", jar)
		names[name] = true
	}

	assert.Equal(t, strings.Repeat("a", maxCookieFileName)+".json", cookieFileName(strings.Repeat("a", maxCookieFileName)), "fits, not cut")
}

func TestFileCookieStore(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "cookies")
	store := NewFileCookieStore(dir)

	data, err := store.Load(t.Context(), "acc1")
	require.NoError(t, err)
	assert.Nil(t, data, "no dir yet")

	require.NoError(t, store.Save(t.Context(), "acc1", []byte("one")))
	require.NoError(t, store.Save(t.Context(), "acc1", []byte("two")))
	require.NoError(t, store.Save(t.Context(), "Acc1", []byte("three")))

	data, err = store.Load(t.Context(), "acc1")
	require.NoError(t, err)
	assert.Equal(t, "two", string(data))

	data, err = store.Load(t.Context(), "Acc1")
	require.NoError(t, err)
	assert.Equal(t, "three", string(data))

	data, err = store.Load(t.Context(), "acc2")
	require.NoError(t, err)
	assert.Nil(t, data)

	// escaped, the name is too long for the file system
	long := strings.Repeat("@", 100)
	require.NoError(t, store.Save(t.Context(), long, []byte("four")))

	data, err = store.Load(t.Context(), long)
	require.NoError(t, err)
	assert.Equal(t, "four", string(data))

	entries, err := os.ReadDir(dir)
	require.NoError(t, err)

	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	assert.ElementsMatch(t, []string{"acc1.json", "%41cc1.json", cookieFileName(long)}, names, "no temp files left")

	if runtime.GOOS != "windows" {
		fi, err := os.Stat(dir)
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o700), fi.Mode().Perm())

		fi, err = os.Stat(filepath.Join(dir, "acc1.json"))
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o600), fi.Mode().Perm())
	}
}
