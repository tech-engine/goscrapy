package gos

import (
	"context"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/tech-engine/goscrapy/internal/transport"
	"github.com/tech-engine/goscrapy/pkg/core"
)

// round robin algo for proxy rotation
func RoundRobin(proxies ...string) func(*http.Request) (*url.URL, error) {
	proxyUrls := make([]*url.URL, 0, len(proxies))

	for _, proxy := range proxies {
		u, err := url.Parse(strings.TrimSpace(proxy))
		if err != nil {
			log.Panic(err)
			return nil
		}
		proxyUrls = append(proxyUrls, u)
	}

	if len(proxyUrls) == 0 {
		return func(*http.Request) (*url.URL, error) { return nil, nil }
	}

	var index atomic.Uint32
	n := uint32(len(proxyUrls))
	return func(*http.Request) (*url.URL, error) {
		idx := index.Add(1)
		// modulus is fine for now as it's not a bottleneck
		u := proxyUrls[(idx-1)%n]
		return u, nil
	}
}

// DefaultHTTPClient creates a default http client with defaults.
// If default values are set in the env it will pick the defaults from the env.
func DefaultHTTPClient() *http.Client {
	t := transport.New()

	t.MaxIdleConns = MIDDLEWARE_DEFAULT_HTTP_MAX_IDLE_CONN
	t.MaxConnsPerHost = MIDDLEWARE_DEFAULT_HTTP_MAX_CONN_PER_HOST
	t.MaxIdleConnsPerHost = MIDDLEWARE_DEFAULT_HTTP_MAX_IDLE_CONN_PER_HOST

	if value, ok := os.LookupEnv("MIDDLEWARE_HTTP_MAX_IDLE_CONN"); ok {
		if v, err := strconv.ParseUint(value, 10, 64); err == nil {
			t.MaxIdleConns = int(v)
		}
	}

	if value, ok := os.LookupEnv("MIDDLEWARE_HTTP_MAX_CONN_PER_HOST"); ok {
		if v, err := strconv.ParseUint(value, 10, 64); err == nil {
			t.MaxConnsPerHost = int(v)
		}
	}

	if value, ok := os.LookupEnv("MIDDLEWARE_HTTP_MAX_IDLE_CONN_PER_HOST"); ok {
		if v, err := strconv.ParseUint(value, 10, 64); err == nil {
			t.MaxIdleConnsPerHost = int(v)
		}
	}

	if value, ok := os.LookupEnv("PROXY_LIST"); ok {
		proxies := strings.Split(value, ",")
		var cleanProxies []string
		for _, p := range proxies {
			if tp := strings.TrimSpace(p); tp != "" {
				cleanProxies = append(cleanProxies, tp)
			}
		}
		if len(cleanProxies) > 0 {
			t.Proxy = RoundRobin(cleanProxies...)
		}
	}

	t.Proxy = requestProxy(t.Proxy)

	timeout := MIDDLEWARE_DEFAULT_HTTP_TIMEOUT_MS * time.Millisecond

	if value, ok := os.LookupEnv("MIDDLEWARE_HTTP_TIMEOUT_MS"); ok {
		if v, err := strconv.ParseUint(value, 10, 64); err == nil {
			timeout = time.Duration(v) * time.Millisecond
		}
	}

	// 0 means no timeout
	if timeout == 0 {
		return &http.Client{Transport: t}
	}

	// timeout is per attempt, so each retry gets its own
	return &http.Client{
		Transport: &timeoutTransport{next: t, timeout: timeout},
	}
}

// requestProxy uses the proxy set with req.Proxy, otherwise next
func requestProxy(next func(*http.Request) (*url.URL, error)) func(*http.Request) (*url.URL, error) {
	return func(req *http.Request) (*url.URL, error) {
		if proxy, ok := core.ExtractCtxValue(req.Context(), "GOSProxy").(string); ok && proxy != "" {
			return url.Parse(proxy)
		}
		if next == nil {
			return nil, nil
		}
		return next(req)
	}
}

// timeoutTransport applies the timeout to each round trip, it lasts until the body is closed
type timeoutTransport struct {
	next    http.RoundTripper
	timeout time.Duration
}

func (t *timeoutTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	ctx, cancel := context.WithTimeout(req.Context(), t.timeout)

	resp, err := t.next.RoundTrip(req.WithContext(ctx))
	if err != nil {
		cancel()
		return nil, err
	}

	resp.Body = &cancelBody{ReadCloser: resp.Body, cancel: cancel}
	return resp, nil
}

type cancelBody struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (b *cancelBody) Close() error {
	err := b.ReadCloser.Close()
	b.cancel()
	return err
}
