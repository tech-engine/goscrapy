package middlewares

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Noooste/azuretls-client"
	fhttp "github.com/Noooste/fhttp"
	"github.com/tech-engine/goscrapy/pkg/core"
	"github.com/tech-engine/goscrapy/pkg/middlewaremanager"
)

type Browser string

const (
	BrowserChrome  Browser = "chrome"
	BrowserFirefox Browser = "firefox"
	BrowserSafari  Browser = "safari"
	BrowserEdge    Browser = "edge"
)

type AzureTLSOptions struct {
	Browser    Browser
	Proxy      string
	SessionKey string
	JA3        string
}

type azureTLSCtxKey struct{}

// Deprecated: distributed queues don't save the context. Use req.Proxy, req.CookieJar
// and req.Hint with azuretls.profile or azuretls.ja3 instead.
func WithAzureTLSOptions(ctx context.Context, opts *AzureTLSOptions) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, azureTLSCtxKey{}, opts)
}

// same default as gos.DefaultHTTPClient
const azureTLSDefaultTimeout = 10 * time.Second

// sessions unused this long are closed when a new one is created
const azureTLSSessionIdleTimeout = 5 * time.Minute

type azureTLSSession struct {
	*azuretls.Session
	inflight atomic.Int32
	// unix nano
	lastUsed atomic.Int64
}

type azureTLS struct {
	globalOpts *AzureTLSOptions
	// keyed by all options, a session's options can't change once created
	sessions map[AzureTLSOptions]*azureTLSSession
	mu       sync.RWMutex
	timeout  time.Duration
}

func newAzureTLS(globalOpts *AzureTLSOptions) *azureTLS {
	timeout := azureTLSDefaultTimeout

	if value, ok := os.LookupEnv("MIDDLEWARE_HTTP_TIMEOUT_MS"); ok {
		if v, err := strconv.ParseUint(value, 10, 64); err == nil {
			timeout = time.Duration(v) * time.Millisecond
		}
	}

	return &azureTLS{
		globalOpts: globalOpts,
		sessions:   make(map[AzureTLSOptions]*azureTLSSession),
		timeout:    timeout,
	}
}

// getSession retrieves or provisions a session safely, it must be released after use
func (a *azureTLS) getSession(opts AzureTLSOptions) (*azureTLSSession, error) {
	a.mu.RLock()
	s, exists := a.sessions[opts]
	if exists {
		// under the lock, so evictIdle can't close it
		s.inflight.Add(1)
	}
	a.mu.RUnlock()
	if exists {
		return s, nil
	}

	a.mu.Lock()
	defer a.mu.Unlock()

	if s, exists := a.sessions[opts]; exists {
		s.inflight.Add(1)
		return s, nil
	}

	// only new sessions grow the map
	a.evictIdle()

	session := azuretls.NewSession()

	// per attempt like the native client, 0 keeps the azuretls default
	if a.timeout > 0 {
		session.SetTimeout(a.timeout)
	}

	switch opts.Browser {
	case BrowserFirefox:
		session.Browser = azuretls.Firefox
	case BrowserSafari:
		session.Browser = azuretls.Safari
	case BrowserEdge:
		session.Browser = azuretls.Edge
	default:
		session.Browser = azuretls.Chrome
	}

	// an invalid proxy would otherwise send the request directly
	if opts.Proxy != "" {
		if err := session.SetProxy(opts.Proxy); err != nil {
			session.Close()
			return nil, fmt.Errorf("failed to set proxy: %w", err)
		}
	}

	if opts.JA3 != "" {
		if err := session.ApplyJa3(opts.JA3, session.Browser); err != nil {
			session.Close()
			return nil, fmt.Errorf("failed to apply JA3 fingerprint: %w", err)
		}
	}

	s = &azureTLSSession{Session: session}
	s.inflight.Add(1)
	a.sessions[opts] = s
	return s, nil
}

func (a *azureTLS) release(s *azureTLSSession) {
	s.lastUsed.Store(time.Now().UnixNano())
	s.inflight.Add(-1)
}

// evictIdle closes idle sessions, a.mu must be held
func (a *azureTLS) evictIdle() {
	cutoff := time.Now().Add(-azureTLSSessionIdleTimeout).UnixNano()
	for opts, s := range a.sessions {
		// Close drops the transports, so skip sessions in flight
		if s.inflight.Load() == 0 && s.lastUsed.Load() < cutoff {
			s.Close()
			delete(a.sessions, opts)
		}
	}
}

func (a *azureTLS) roundTrip(req *http.Request) (*http.Response, error) {
	opts := *a.globalOpts

	if ctxOpts, ok := req.Context().Value(azureTLSCtxKey{}).(*AzureTLSOptions); ok {
		if ctxOpts.Browser != "" {
			opts.Browser = ctxOpts.Browser
		}
		if ctxOpts.Proxy != "" {
			opts.Proxy = ctxOpts.Proxy
		}
		if ctxOpts.SessionKey != "" {
			opts.SessionKey = ctxOpts.SessionKey
		}

		if ctxOpts.JA3 != "" {
			opts.JA3 = ctxOpts.JA3
		}
	}

	// request options win, they are set by the executor
	if proxy, ok := core.ExtractCtxValue(req.Context(), "GOSProxy").(string); ok && proxy != "" {
		opts.Proxy = proxy
	}

	if jarKey, ok := core.ExtractCtxValue(req.Context(), "GOSCookieJarKey").(string); ok && jarKey != "" {
		opts.SessionKey = jarKey
	}

	if hints, ok := core.ExtractCtxValue(req.Context(), "GOSHints").(map[string]string); ok {
		if profile := hints["azuretls.profile"]; profile != "" {
			opts.Browser = Browser(profile)
		}
		if ja3 := hints["azuretls.ja3"]; ja3 != "" {
			opts.JA3 = ja3
		}
	}

	tlsSession, err := a.getSession(opts)
	if err != nil {
		return nil, err
	}
	defer a.release(tlsSession)

	// map http.Header to fhttp.Header
	azureHeaders := make(fhttp.Header, len(req.Header))

	maps.Copy(azureHeaders, req.Header)

	azureReq := &azuretls.Request{
		Method: req.Method,
		Url:    req.URL.String(),
		Header: azureHeaders,
		Body:   req.Body,
		// IgnoreBody: true,
	}
	azureReq.SetContext(req.Context())

	azureResp, err := tlsSession.Do(azureReq)

	if err != nil {
		return nil, fmt.Errorf("AzureTLS failed: %w", err)
	}

	httpHeader := make(http.Header, len(azureResp.HttpResponse.Header))
	maps.Copy(httpHeader, azureResp.HttpResponse.Header)

	// map azuretls.Response to http.Response
	resp := &http.Response{
		Status:        azureResp.HttpResponse.Status,
		StatusCode:    azureResp.HttpResponse.StatusCode,
		Proto:         azureResp.HttpResponse.Proto,
		ProtoMajor:    azureResp.HttpResponse.ProtoMajor,
		ProtoMinor:    azureResp.HttpResponse.ProtoMinor,
		Header:        httpHeader,
		Body:          io.NopCloser(bytes.NewReader(azureResp.Body)),
		ContentLength: azureResp.HttpResponse.ContentLength,
		Uncompressed:  azureResp.HttpResponse.Uncompressed,
		Request:       req,
	}
	return resp, nil
}

// AzureTLS sends requests with a browser's TLS fingerprint. The profile doesn't change
// the User-Agent, so set a matching one on the request.
//
// Deprecated: use the github.com/tech-engine/goscrapy/downloader/azuretls downloader
// instead, AzureTLS will be removed before v1.
func AzureTLS(globalOpts *AzureTLSOptions) func(http.RoundTripper) http.RoundTripper {
	if globalOpts == nil {
		globalOpts = &AzureTLSOptions{Browser: BrowserChrome}
	}
	return func(next http.RoundTripper) http.RoundTripper {
		// read env when applied, settings.go sets it in init after package vars are built
		az := newAzureTLS(globalOpts)
		return middlewaremanager.MiddlewareFunc(func(req *http.Request) (*http.Response, error) {
			return az.roundTrip(req)
		})
	}
}
