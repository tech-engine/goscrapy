package middlewares

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Noooste/azuretls-client"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tech-engine/goscrapy/pkg/core"
)

func TestAzureTLSRequestContext(t *testing.T) {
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
	_, err = AzureTLS(nil)(nil).RoundTrip(req)
	assert.Error(t, err)
	assert.Less(t, time.Since(start), 5*time.Second, "cancelled request should stop")
}

func TestAzureTLSInvalidProxy(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
	}))
	defer srv.Close()

	for _, proxy := range []string{"ftp://127.0.0.1:1", "http://bad host:1"} {
		ctx := WithAzureTLSOptions(t.Context(), &AzureTLSOptions{Proxy: proxy})
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, nil)
		require.NoError(t, err)

		_, err = AzureTLS(nil)(nil).RoundTrip(req)
		assert.Error(t, err, proxy)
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

func TestAzureTLSProxyPerRequest(t *testing.T) {
	proxy1, hits1 := countingProxy(t)
	proxy2, hits2 := countingProxy(t)
	rt := AzureTLS(nil)(nil)

	for _, proxy := range []string{proxy1, proxy2} {
		ctx := WithAzureTLSOptions(t.Context(), &AzureTLSOptions{Proxy: proxy})
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://example.invalid", nil)
		require.NoError(t, err)

		// proxies drop the connection, only where it went matters
		rt.RoundTrip(req)
	}
	assert.Equal(t, int32(1), hits1.Load())
	assert.Equal(t, int32(1), hits2.Load(), "second proxy should be used")
}

func TestAzureTLSRequestOptions(t *testing.T) {
	ctxProxy, ctxHits := countingProxy(t)
	reqProxy, reqHits := countingProxy(t)
	az := newAzureTLS(&AzureTLSOptions{Browser: BrowserChrome})

	// request options win over WithAzureTLSOptions
	ctx := WithAzureTLSOptions(t.Context(), &AzureTLSOptions{Proxy: ctxProxy, SessionKey: "ctx"})
	ctx = core.InjectCtxValue(ctx, "GOSProxy", reqProxy)
	ctx = core.InjectCtxValue(ctx, "GOSCookieJarKey", "jar")
	ctx = core.InjectCtxValue(ctx, "GOSHints", map[string]string{"azuretls.profile": "firefox"})

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://example.invalid", nil)
	require.NoError(t, err)
	az.roundTrip(req)

	assert.Zero(t, ctxHits.Load())
	assert.Equal(t, int32(1), reqHits.Load())
	assert.Contains(t, az.sessions, AzureTLSOptions{Browser: BrowserFirefox, Proxy: reqProxy, SessionKey: "jar"})

	ctx = core.InjectCtxValue(t.Context(), "GOSHints", map[string]string{"azuretls.ja3": "bad"})
	req, err = http.NewRequestWithContext(ctx, http.MethodGet, "http://example.invalid", nil)
	require.NoError(t, err)
	_, err = az.roundTrip(req)
	assert.ErrorContains(t, err, "JA3")
}

func TestAzureTLSEvictIdle(t *testing.T) {
	az := newAzureTLS(&AzureTLSOptions{})
	idleKey := AzureTLSOptions{SessionKey: "idle"}
	recentKey := AzureTLSOptions{SessionKey: "recent"}
	busyKey := AzureTLSOptions{SessionKey: "busy"}

	idle, err := az.getSession(idleKey)
	require.NoError(t, err)
	az.release(idle)
	idle.lastUsed.Store(time.Now().Add(-azureTLSSessionIdleTimeout - time.Second).UnixNano())

	recent, err := az.getSession(recentKey)
	require.NoError(t, err)
	az.release(recent)

	// never released, so still in flight
	_, err = az.getSession(busyKey)
	require.NoError(t, err)

	// eviction runs when a new session is created
	_, err = az.getSession(AzureTLSOptions{SessionKey: "new"})
	require.NoError(t, err)

	assert.NotContains(t, az.sessions, idleKey)
	assert.Contains(t, az.sessions, recentKey)
	assert.Contains(t, az.sessions, busyKey, "in flight session must stay open")

	_, err = idle.Do(&azuretls.Request{Method: http.MethodGet, Url: "http://example.invalid"})
	assert.ErrorContains(t, err, "session is closed")
}

func TestAzureTLSTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(10 * time.Second):
		}
	}))
	defer srv.Close()

	mw := AzureTLS(nil)
	// read when applied, like the settings.go env
	t.Setenv("MIDDLEWARE_HTTP_TIMEOUT_MS", "200")

	req, err := http.NewRequest(http.MethodGet, srv.URL, nil)
	require.NoError(t, err)

	start := time.Now()
	_, err = mw(nil).RoundTrip(req)
	assert.Error(t, err)
	assert.Less(t, time.Since(start), 5*time.Second, "attempt should time out")
}
