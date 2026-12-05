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
	"time"

	"github.com/Noooste/azuretls-client"
	fhttp "github.com/Noooste/fhttp"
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

func WithAzureTLSOptions(ctx context.Context, opts *AzureTLSOptions) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, azureTLSCtxKey{}, opts)
}

// same default as gos.DefaultHTTPClient
const azureTLSDefaultTimeout = 10 * time.Second

type azureTLS struct {
	globalOpts *AzureTLSOptions
	sessions   map[string]*azuretls.Session
	mu         sync.RWMutex
	timeout    time.Duration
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
		sessions:   make(map[string]*azuretls.Session),
		timeout:    timeout,
	}
}

// getSession retrieves or provisions a session safely
func (a *azureTLS) getSession(opts *AzureTLSOptions) (*azuretls.Session, error) {
	a.mu.RLock()
	sessionKey := opts.SessionKey
	if sessionKey == "" {
		sessionKey = "default"
	}

	if session, exists := a.sessions[sessionKey]; exists {
		a.mu.RUnlock()
		return session, nil
	}
	a.mu.RUnlock()

	a.mu.Lock()
	defer a.mu.Unlock()

	if session, exists := a.sessions[sessionKey]; exists {
		return session, nil
	}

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

	a.sessions[sessionKey] = session
	return session, nil
}

func (a *azureTLS) roundTrip(req *http.Request) (*http.Response, error) {
	opts := a.globalOpts

	if ctxOpts, ok := req.Context().Value(azureTLSCtxKey{}).(*AzureTLSOptions); ok {
		opts = new(AzureTLSOptions)
		*opts = *a.globalOpts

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

	tlsSession, err := a.getSession(opts)
	if err != nil {
		return nil, err
	}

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
