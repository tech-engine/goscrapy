// Package azuretls is a goscrapy downloader that sends requests with a browser's TLS fingerprint.
//
// Import it, bind it to a name and send requests with req.Downloader(name):
//
//	import _ "github.com/tech-engine/goscrapy/downloader/azuretls"
//
//	DOWNLOADER_STEALTH=azuretls://?profile=firefox
//
// The profile doesn't change the User-Agent, so set a matching one on the request.
package azuretls

import (
	"bytes"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	az "github.com/Noooste/azuretls-client"
	fhttp "github.com/Noooste/fhttp"
	"github.com/tech-engine/goscrapy/pkg/core"
	"github.com/tech-engine/goscrapy/pkg/downloader"
)

type Profile string

const (
	ProfileChrome  Profile = "chrome"
	ProfileFirefox Profile = "firefox"
	ProfileSafari  Profile = "safari"
	ProfileEdge    Profile = "edge"
)

func (p Profile) browser() (string, bool) {
	switch p {
	case "", ProfileChrome:
		return az.Chrome, true
	case ProfileFirefox:
		return az.Firefox, true
	case ProfileSafari:
		return az.Safari, true
	case ProfileEdge:
		return az.Edge, true
	}
	return "", false
}

// Options apply to every request. req.Proxy and the azuretls.profile and azuretls.ja3
// hints override them per request, and req.CookieJar picks the session.
type Options struct {
	Profile Profile
	Proxy   string
	JA3     string
}

// same default as gos.DefaultHTTPClient
const defaultTimeout = 10 * time.Second

// sessions unused this long are closed when a new one is created
const sessionIdleTimeout = 5 * time.Minute

func init() {
	downloader.Register("azuretls", func(dsn *url.URL) (http.RoundTripper, error) {
		opts, err := parseDSN(dsn)
		if err != nil {
			return nil, err
		}
		return New(opts), nil
	})
}

// parseDSN reads azuretls://?profile=firefox&ja3=...&proxy=..., the proxy url-encoded
func parseDSN(dsn *url.URL) (*Options, error) {
	if dsn.Opaque != "" || dsn.User != nil || dsn.Host != "" || dsn.Path != "" {
		return nil, fmt.Errorf("azuretls: options go in the query, e.g. azuretls://?profile=firefox")
	}

	// dsn.Query drops what it can't parse, so a typo would fall back to the defaults
	query, err := url.ParseQuery(dsn.RawQuery)
	if err != nil {
		return nil, fmt.Errorf("azuretls: %w", err)
	}

	opts := &Options{}
	for key, values := range query {
		value := values[len(values)-1]
		switch key {
		case "profile":
			opts.Profile = Profile(value)
		case "proxy":
			opts.Proxy = value
		case "ja3":
			opts.JA3 = value
		default:
			return nil, fmt.Errorf("azuretls: unknown option %q", key)
		}
	}

	if _, ok := opts.Profile.browser(); !ok {
		return nil, fmt.Errorf("azuretls: unknown profile %q", opts.Profile)
	}

	return opts, nil
}

type session struct {
	*az.Session
	inflight atomic.Int32
	// unix nano
	lastUsed atomic.Int64
}

// a session's settings can't change once created, so all of them are its key
type sessionKey struct {
	Options
	jar string
}

type azureTLS struct {
	opts     Options
	sessions map[sessionKey]*session
	mu       sync.RWMutex
}

// New creates the downloader, a nil opts uses the Chrome profile
func New(opts *Options) http.RoundTripper {
	a := &azureTLS{sessions: make(map[sessionKey]*session)}
	if opts != nil {
		a.opts = *opts
	}
	return a
}

// read when a session is created, settings.go sets env in init after package vars are built
func timeout() time.Duration {
	if value, ok := os.LookupEnv("MIDDLEWARE_HTTP_TIMEOUT_MS"); ok {
		if v, err := strconv.ParseUint(value, 10, 64); err == nil {
			return time.Duration(v) * time.Millisecond
		}
	}
	return defaultTimeout
}

// getSession retrieves or provisions a session safely, it must be released after use
func (a *azureTLS) getSession(key sessionKey) (*session, error) {
	a.mu.RLock()
	s, exists := a.sessions[key]
	if exists {
		// under the lock, so evictIdle can't close it
		s.inflight.Add(1)
	}
	a.mu.RUnlock()
	if exists {
		return s, nil
	}

	browser, ok := key.Profile.browser()
	if !ok {
		return nil, fmt.Errorf("azuretls: unknown profile %q", key.Profile)
	}

	a.mu.Lock()
	defer a.mu.Unlock()

	if s, exists := a.sessions[key]; exists {
		s.inflight.Add(1)
		return s, nil
	}

	// only new sessions grow the map
	a.evictIdle()

	azs := az.NewSession()
	azs.Browser = browser

	// per attempt like the native client, 0 keeps the azuretls default
	if t := timeout(); t > 0 {
		azs.SetTimeout(t)
	}

	// an invalid proxy would otherwise send the request directly
	if key.Proxy != "" {
		if err := azs.SetProxy(key.Proxy); err != nil {
			azs.Close()
			return nil, fmt.Errorf("azuretls: failed to set proxy: %w", err)
		}
	}

	if key.JA3 != "" {
		if err := azs.ApplyJa3(key.JA3, azs.Browser); err != nil {
			azs.Close()
			return nil, fmt.Errorf("azuretls: failed to apply JA3 fingerprint: %w", err)
		}
	}

	s = &session{Session: azs}
	s.inflight.Add(1)
	a.sessions[key] = s
	return s, nil
}

func (a *azureTLS) release(s *session) {
	s.lastUsed.Store(time.Now().UnixNano())
	s.inflight.Add(-1)
}

// evictIdle closes idle sessions, a.mu must be held
func (a *azureTLS) evictIdle() {
	cutoff := time.Now().Add(-sessionIdleTimeout).UnixNano()
	for key, s := range a.sessions {
		// Close drops the transports, so skip sessions in flight
		if s.inflight.Load() == 0 && s.lastUsed.Load() < cutoff {
			s.Close()
			delete(a.sessions, key)
		}
	}
}

func (a *azureTLS) RoundTrip(req *http.Request) (*http.Response, error) {
	key := sessionKey{Options: a.opts}

	// request options win, they are set by the executor
	if proxy, ok := core.ExtractCtxValue(req.Context(), "GOSProxy").(string); ok && proxy != "" {
		key.Proxy = proxy
	}

	if jar, ok := core.ExtractCtxValue(req.Context(), "GOSCookieJarKey").(string); ok {
		key.jar = jar
	}

	if hints, ok := core.ExtractCtxValue(req.Context(), "GOSHints").(map[string]string); ok {
		if profile := hints["azuretls.profile"]; profile != "" {
			key.Profile = Profile(profile)
		}
		if ja3 := hints["azuretls.ja3"]; ja3 != "" {
			key.JA3 = ja3
		}
	}

	s, err := a.getSession(key)
	if err != nil {
		if req.Body != nil {
			req.Body.Close()
		}
		// bad options, retrying won't fix them
		return nil, core.Permanent(err)
	}
	defer a.release(s)

	// map http.Header to fhttp.Header
	azureHeaders := make(fhttp.Header, len(req.Header))
	maps.Copy(azureHeaders, req.Header)

	azureReq := &az.Request{
		Method: req.Method,
		Url:    req.URL.String(),
		Header: azureHeaders,
		Body:   req.Body,
	}
	azureReq.SetContext(req.Context())

	azureResp, err := s.Do(azureReq)
	if err != nil {
		return nil, fmt.Errorf("azuretls: %w", err)
	}

	httpHeader := make(http.Header, len(azureResp.HttpResponse.Header))
	maps.Copy(httpHeader, azureResp.HttpResponse.Header)

	// map az.Response to http.Response
	return &http.Response{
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
	}, nil
}
