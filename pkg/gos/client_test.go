package gos

import (
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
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
	tr := cli.Transport.(*http.Transport)
	assert.Equal(t, MIDDLEWARE_DEFAULT_HTTP_MAX_IDLE_CONN, tr.MaxIdleConns)
	assert.Equal(t, MIDDLEWARE_DEFAULT_HTTP_MAX_CONN_PER_HOST, tr.MaxConnsPerHost)
	assert.Equal(t, MIDDLEWARE_DEFAULT_HTTP_MAX_IDLE_CONN_PER_HOST, tr.MaxIdleConnsPerHost)
	assert.Equal(t, MIDDLEWARE_DEFAULT_HTTP_TIMEOUT_MS*time.Millisecond, cli.Timeout)
}

func TestDefaultHTTPClientEnv(t *testing.T) {
	t.Setenv("MIDDLEWARE_HTTP_MAX_IDLE_CONN", "1")
	t.Setenv("MIDDLEWARE_HTTP_MAX_CONN_PER_HOST", "2")
	t.Setenv("MIDDLEWARE_HTTP_MAX_IDLE_CONN_PER_HOST", "3")
	t.Setenv("MIDDLEWARE_HTTP_TIMEOUT_MS", "4")
	t.Setenv("PROXY_LIST", "http://a:1, ,http://b:2")

	cli := DefaultHTTPClient()
	tr := cli.Transport.(*http.Transport)
	assert.Equal(t, 1, tr.MaxIdleConns)
	assert.Equal(t, 2, tr.MaxConnsPerHost)
	assert.Equal(t, 3, tr.MaxIdleConnsPerHost)
	assert.Equal(t, 4*time.Millisecond, cli.Timeout)

	for _, want := range []string{"a:1", "b:2"} {
		u, err := tr.Proxy(nil)
		require.NoError(t, err)
		assert.Equal(t, want, u.Host)
	}
}
