package azuretls

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	az "github.com/Noooste/azuretls-client"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tech-engine/goscrapy/pkg/core"
	"github.com/tech-engine/goscrapy/pkg/downloader"
)

func TestRequestContext(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(10 * time.Second):
		}
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(t.Context())
	time.AfterFunc(100*time.Millisecond, cancel)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, nil)
	require.NoError(t, err)

	start := time.Now()
	_, err = New(nil).RoundTrip(req)
	assert.Error(t, err)
	assert.Less(t, time.Since(start), 5*time.Second, "cancelled request should stop")
}

func TestInvalidOptions(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
	}))
	defer srv.Close()

	for _, opts := range []*Options{
		{Proxy: "ftp://127.0.0.1:1"},
		{Proxy: "http://bad host:1"},
		{JA3: "bad"},
		{Profile: "firefx"},
	} {
		req, err := http.NewRequest(http.MethodGet, srv.URL, nil)
		require.NoError(t, err)

		_, err = New(opts).RoundTrip(req)
		assert.Error(t, err, opts)
		assert.True(t, core.IsPermanent(err), "retrying can't fix %v", opts)
	}
	assert.Zero(t, hits.Load(), "request must not be sent directly")
}

// countingProxy accepts and drops connections, counting them
func countingProxy(t *testing.T) (string, *atomic.Int32) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { ln.Close() })

	var n atomic.Int32
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			n.Add(1)
			conn.Close()
		}
	}()
	return "http://" + ln.Addr().String(), &n
}

func TestRequestOptions(t *testing.T) {
	optsProxy, optsHits := countingProxy(t)
	reqProxy, reqHits := countingProxy(t)
	a := New(&Options{Proxy: optsProxy}).(*azureTLS)

	// request options win over Options
	ctx := core.InjectCtxValue(t.Context(), "GOSProxy", reqProxy)
	ctx = core.InjectCtxValue(ctx, "GOSCookieJarKey", "jar")
	ctx = core.InjectCtxValue(ctx, "GOSHints", map[string]string{"azuretls.profile": "firefox"})

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://example.invalid", nil)
	require.NoError(t, err)

	// proxies drop the connection, only where it went matters
	a.RoundTrip(req)

	assert.Zero(t, optsHits.Load())
	assert.Equal(t, int32(1), reqHits.Load())
	assert.Contains(t, a.sessions, sessionKey{Options: Options{Profile: ProfileFirefox, Proxy: reqProxy}, jar: "jar"})

	ctx = core.InjectCtxValue(t.Context(), "GOSHints", map[string]string{"azuretls.profile": "firefx"})
	req, err = http.NewRequestWithContext(ctx, http.MethodGet, "http://example.invalid", nil)
	require.NoError(t, err)

	_, err = a.RoundTrip(req)
	assert.ErrorContains(t, err, `unknown profile "firefx"`)
	assert.True(t, core.IsPermanent(err))
}

func TestEvictIdle(t *testing.T) {
	a := New(nil).(*azureTLS)
	idleKey := sessionKey{jar: "idle"}
	recentKey := sessionKey{jar: "recent"}
	busyKey := sessionKey{jar: "busy"}

	idle, err := a.getSession(idleKey)
	require.NoError(t, err)
	a.release(idle)
	idle.lastUsed.Store(time.Now().Add(-sessionIdleTimeout - time.Second).UnixNano())

	recent, err := a.getSession(recentKey)
	require.NoError(t, err)
	a.release(recent)

	// never released, so still in flight
	_, err = a.getSession(busyKey)
	require.NoError(t, err)

	// eviction runs when a new session is created
	_, err = a.getSession(sessionKey{jar: "new"})
	require.NoError(t, err)

	assert.NotContains(t, a.sessions, idleKey)
	assert.Contains(t, a.sessions, recentKey)
	assert.Contains(t, a.sessions, busyKey, "in flight session must stay open")

	_, err = idle.Do(&az.Request{Method: http.MethodGet, Url: "http://example.invalid"})
	assert.ErrorContains(t, err, "session is closed")
}

func TestTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(10 * time.Second):
		}
	}))
	defer srv.Close()

	rt := New(nil)
	// read after New, a package var in settings.go is built before its init sets env
	t.Setenv("MIDDLEWARE_HTTP_TIMEOUT_MS", "200")

	req, err := http.NewRequest(http.MethodGet, srv.URL, nil)
	require.NoError(t, err)

	start := time.Now()
	_, err = rt.RoundTrip(req)
	assert.Error(t, err)
	assert.Less(t, time.Since(start), 5*time.Second, "attempt should time out")
}

func TestDSN(t *testing.T) {
	rt, err := downloader.Open("azuretls://?profile=firefox&proxy=http%3A%2F%2Fuser%3Apass%40127.0.0.1%3A8080&ja3=771,4865-4866,0-23,29-23,0")
	require.NoError(t, err)
	assert.Equal(t, Options{
		Profile: ProfileFirefox,
		Proxy:   "http://user:pass@127.0.0.1:8080",
		JA3:     "771,4865-4866,0-23,29-23,0",
	}, rt.(*azureTLS).opts)

	for dsn, msg := range map[string]string{
		"azuretls://?profile=firefx":        `unknown profile "firefx"`,
		"azuretls://?profle=firefox":        `unknown option "profle"`,
		"azuretls://?profile=fire%zzfox":    "invalid URL escape",
		"azuretls://?profile=firefox;ja3=x": "invalid semicolon separator",
		"azuretls://firefox":                "options go in the query",
		"azuretls:firefox":                  "options go in the query",
		"azuretls://user@?profile=firefox":  "options go in the query",
	} {
		_, err := downloader.Open(dsn)
		assert.ErrorContains(t, err, msg, dsn)
	}
}

func TestRouted(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer srv.Close()

	t.Setenv("DOWNLOADER_STEALTH", "azuretls://?profile=firefox")
	r, err := downloader.NewRouter(nil, nil)
	require.NoError(t, err)

	ctx := core.InjectCtxValue(t.Context(), "GOSDownloader", "stealth")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, nil)
	require.NoError(t, err)

	resp, err := r.RoundTrip(req)
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, resp.StatusCode)
}
