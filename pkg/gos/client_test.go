package gos

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tech-engine/goscrapy/pkg/builtin/middlewares"
	"github.com/tech-engine/goscrapy/pkg/core"
	"github.com/tech-engine/goscrapy/pkg/middlewaremanager"
)

func TestRoundRobin(t *testing.T) {
	next := RoundRobin("http://a:1", " http://b:2 ")
	for _, want := range []string{"a:1", "b:2", "a:1"} {
		u, err := next(nil)
		require.NoError(t, err)
		assert.Equal(t, want, u.Host)
	}

	assert.Panics(t, func() { RoundRobin("://bad") })

	// no proxies means no proxy
	u, err := RoundRobin()(nil)
	require.NoError(t, err)
	assert.Nil(t, u)
}

func TestDefaultHTTPClient(t *testing.T) {
	// invalid values fall back to defaults
	for _, k := range []string{
		"MIDDLEWARE_HTTP_MAX_IDLE_CONN",
		"MIDDLEWARE_HTTP_MAX_CONN_PER_HOST",
		"MIDDLEWARE_HTTP_MAX_IDLE_CONN_PER_HOST",
		"MIDDLEWARE_HTTP_TIMEOUT_MS",
	} {
		t.Setenv(k, "x")
	}
	t.Setenv("PROXY_LIST", " , ")

	cli := DefaultHTTPClient()
	tt := cli.Transport.(*timeoutTransport)
	tr := tt.next.(*http.Transport)
	assert.Equal(t, MIDDLEWARE_DEFAULT_HTTP_MAX_IDLE_CONN, tr.MaxIdleConns)
	assert.Equal(t, MIDDLEWARE_DEFAULT_HTTP_MAX_CONN_PER_HOST, tr.MaxConnsPerHost)
	assert.Equal(t, MIDDLEWARE_DEFAULT_HTTP_MAX_IDLE_CONN_PER_HOST, tr.MaxIdleConnsPerHost)
	assert.Equal(t, MIDDLEWARE_DEFAULT_HTTP_TIMEOUT_MS*time.Millisecond, tt.timeout)
	assert.Zero(t, cli.Timeout)
}

func TestDefaultHTTPClientEnv(t *testing.T) {
	t.Setenv("MIDDLEWARE_HTTP_MAX_IDLE_CONN", "1")
	t.Setenv("MIDDLEWARE_HTTP_MAX_CONN_PER_HOST", "2")
	t.Setenv("MIDDLEWARE_HTTP_MAX_IDLE_CONN_PER_HOST", "3")
	t.Setenv("MIDDLEWARE_HTTP_TIMEOUT_MS", "4")
	t.Setenv("PROXY_LIST", "http://a:1, ,http://b:2")

	cli := DefaultHTTPClient()
	tt := cli.Transport.(*timeoutTransport)
	tr := tt.next.(*http.Transport)
	assert.Equal(t, 1, tr.MaxIdleConns)
	assert.Equal(t, 2, tr.MaxConnsPerHost)
	assert.Equal(t, 3, tr.MaxIdleConnsPerHost)
	assert.Equal(t, 4*time.Millisecond, tt.timeout)
	assert.Zero(t, cli.Timeout)

	for _, want := range []string{"a:1", "b:2"} {
		u, err := tr.Proxy(httptest.NewRequest(http.MethodGet, "http://example.com", nil))
		require.NoError(t, err)
		assert.Equal(t, want, u.Host)
	}
}

// proxyServer answers every request itself, with its name as the body
func proxyServer(t *testing.T, name string) string {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, name)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func TestDefaultHTTPClientRequestProxy(t *testing.T) {
	t.Setenv("PROXY_LIST", proxyServer(t, "list"))
	reqProxy := proxyServer(t, "request")
	cli := DefaultHTTPClient()

	get := func(ctx context.Context) string {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://example.invalid", nil)
		require.NoError(t, err)
		resp, err := cli.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		return string(b)
	}

	assert.Equal(t, "request", get(core.InjectCtxValue(t.Context(), "GOSProxy", reqProxy)))
	// falls back to PROXY_LIST
	assert.Equal(t, "list", get(t.Context()))
}

func TestDefaultHTTPClientInvalidRequestProxy(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
	}))
	defer srv.Close()
	cli := DefaultHTTPClient()

	for _, proxy := range []string{"ftp://127.0.0.1:1", "http://bad host:1", "127.0.0.1:1"} {
		ctx := core.InjectCtxValue(t.Context(), "GOSProxy", proxy)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, nil)
		require.NoError(t, err)

		_, err = cli.Do(req)
		assert.Error(t, err, proxy)
	}
	assert.Zero(t, hits.Load(), "request must not be sent directly")
}

func TestDefaultHTTPClientNoTimeout(t *testing.T) {
	t.Setenv("MIDDLEWARE_HTTP_TIMEOUT_MS", "0")

	cli := DefaultHTTPClient()
	assert.IsType(t, &http.Transport{}, cli.Transport)
	assert.Zero(t, cli.Timeout)
}

func TestDefaultHTTPClientTimeoutPerAttempt(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// first attempt hangs until the client gives up
		if hits.Add(1) == 1 {
			<-r.Context().Done()
			return
		}
		fmt.Fprint(w, "ok")
	}))
	defer srv.Close()

	t.Setenv("MIDDLEWARE_HTTP_TIMEOUT_MS", "100")
	cli := DefaultHTTPClient()
	middlewaremanager.New(cli).Add(middlewares.Retry(middlewares.RetryOpts{BaseDelay: 150 * time.Millisecond}))

	// takes longer than the timeout in total but each attempt fits
	resp, err := cli.Get(srv.URL)
	require.NoError(t, err)
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	assert.Equal(t, "ok", string(body))
	assert.EqualValues(t, 2, hits.Load())
}

func TestDefaultHTTPClientTimeoutCoversBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer srv.Close()

	t.Setenv("MIDDLEWARE_HTTP_TIMEOUT_MS", "100")
	resp, err := DefaultHTTPClient().Get(srv.URL)
	require.NoError(t, err)
	defer resp.Body.Close()

	_, err = io.ReadAll(resp.Body)
	assert.ErrorIs(t, err, context.DeadlineExceeded)
}
