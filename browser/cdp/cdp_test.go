package cdp

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os/exec"
	"testing"
	"time"

	cdpbrowser "github.com/chromedp/cdproto/browser"
	cdproto "github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/remote"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tech-engine/goscrapy/browser"
	"github.com/tech-engine/goscrapy/browser/browsertest"
	"github.com/tech-engine/goscrapy/pkg/core"
)

func TestConformance(t *testing.T) {
	d, err := newLocal(&url.URL{Scheme: "cdp", Host: "local"})
	require.NoError(t, err)

	b, err := d.Open(t.Context())
	if core.IsPermanent(err) {
		t.Skipf("no browser: %v", err)
	}
	require.NoError(t, err)
	require.NoError(t, b.Close())

	browsertest.Run(t, "cdp://local")
}

// the suite connects with cdp+ws to a browser started with a debugging port
func TestConformanceRemote(t *testing.T) {
	// the address chrome prints, a profile dir to read it from can still be written to as the cleanup removes it
	var addr string
	dial := func(ctx context.Context, wsURL string) (chromedp.Transport, error) {
		addr = wsURL
		return remote.DialContext(ctx, wsURL)
	}
	opts := append(chromedp.DefaultExecAllocatorOptions[:], chromedp.WithDialer(dial))

	// cleanups and not defers, the parallel subtests run after this func returns
	allocCtx, allocCancel := chromedp.NewExecAllocator(context.Background(), opts...)
	t.Cleanup(allocCancel)
	ctx, cancel := chromedp.NewContext(allocCtx)
	t.Cleanup(cancel)

	if err := chromedp.Do(ctx); errors.Is(err, exec.ErrNotFound) {
		t.Skipf("no browser: %v", err)
	} else {
		require.NoError(t, err)
	}

	u, err := url.Parse(addr)
	require.NoError(t, err)

	// the bare address, so the driver finds the browser through /json/version
	browsertest.Run(t, "cdp+ws://"+u.Host)
}

func TestSandboxOff(t *testing.T) {
	d, err := newLocal(&url.URL{Scheme: "cdp", Host: "local", RawQuery: "sandbox=false"})
	require.NoError(t, err)

	b, err := d.Open(t.Context())
	if core.IsPermanent(err) {
		t.Skipf("no browser: %v", err)
	}
	require.NoError(t, err)
	defer b.Close()

	// the browser answers this as it runs with --enable-automation
	res, err := cdproto.Call(t.Context(), chromedp.FromContext(b.(*backend).ctx).Browser, cdpbrowser.GetBrowserCommandLine, cdproto.Empty{})
	require.NoError(t, err)
	assert.Contains(t, res.Arguments, "--no-sandbox")
}

// a cross-site iframe runs in a process of its own, so the page never sees its document finish
func TestWaitIdleCrossSiteFrame(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if r.URL.Path == "/frame" {
			fmt.Fprint(w, "<p>frame</p>")
			return
		}

		// localhost is another site than the page's 127.0.0.1
		u, _ := url.Parse(srv.URL)
		fmt.Fprintf(w, `<iframe src="http://localhost:%s/frame"></iframe>`, u.Port())
	}))
	defer srv.Close()

	d, err := newLocal(&url.URL{Scheme: "cdp", Host: "local"})
	require.NoError(t, err)

	b, err := d.Open(t.Context())
	if core.IsPermanent(err) {
		t.Skipf("no browser: %v", err)
	}
	require.NoError(t, err)
	defer b.Close()

	p, err := b.NewPage(t.Context(), browser.PageOptions{})
	require.NoError(t, err)
	defer p.Close()

	_, err = p.Navigate(t.Context(), http.MethodGet, srv.URL, nil, nil)
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	assert.NoError(t, p.WaitIdle(ctx, 500*time.Millisecond))
}

func TestMissingBrowser(t *testing.T) {
	d, err := newLocal(&url.URL{Scheme: "cdp", Host: "local", RawQuery: "exec_path=" + url.QueryEscape(t.TempDir()+"/missing")})
	require.NoError(t, err)

	_, err = d.Open(t.Context())
	assert.True(t, core.IsPermanent(err), "%v", err)
}

func TestForbiddenMethods(t *testing.T) {
	// refused before the page is used
	for _, method := range []string{"CONNECT", "TRACE", "track"} {
		_, err := (&page{}).Navigate(t.Context(), method, "http://example.com", nil, nil)
		assert.ErrorIs(t, err, browser.ErrUnsupported, method)
		assert.True(t, core.IsPermanent(err), method)
	}
}

func TestDSN(t *testing.T) {
	p, err := browser.Open("cdp+wss://production-sfo.browserless.io?token=abc&max_pages=2")
	require.NoError(t, err)
	require.NoError(t, p.Close())

	d, err := newRemote(&url.URL{Scheme: "cdp+wss", Host: "production-sfo.browserless.io", RawQuery: "token=abc"})
	require.NoError(t, err)
	assert.Equal(t, "wss://production-sfo.browserless.io?token=abc", d.(*driver).addr)

	d, err = newRemote(&url.URL{Scheme: "cdp+ws", Host: "127.0.0.1:9222"})
	require.NoError(t, err)
	assert.Equal(t, "ws://127.0.0.1:9222", d.(*driver).addr)

	for dsn, msg := range map[string]string{
		"cdp://local?headless=maybe": "cdp: invalid headless",
		"cdp://local?sandbox=maybe":  "cdp: invalid sandbox",
		"cdp://local?profile=x":      `cdp: unknown option "profile"`,
		"cdp://chrome":               "cdp: a local browser is cdp://local",
		"cdp:local":                  "cdp: a local browser is cdp://local",
		"cdp+ws://":                  "cdp: the dsn has no host",
	} {
		_, err := browser.Open(dsn)
		assert.ErrorContains(t, err, msg, dsn)
	}
}
