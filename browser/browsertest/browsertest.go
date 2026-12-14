// Package browsertest checks a browser driver against what the browser package relies on.
//
//	func TestConformance(t *testing.T) {
//		browsertest.Run(t, "cdp://local")
//	}
package browsertest

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tech-engine/goscrapy/browser"
	"github.com/tech-engine/goscrapy/pkg/core"
	"github.com/tech-engine/goscrapy/pkg/executor"
	httpnative "github.com/tech-engine/goscrapy/pkg/executor_adapters/http_native"
	"github.com/tech-engine/goscrapy/pkg/worker"
)

// proxy credentials the fixture server asks for
const proxyAuth = "user:pass"

var pages = map[string]string{
	"/script": `<div id="out"></div>
<script>document.getElementById("out").innerHTML = '<p class="item">from script</p>'</script>`,

	"/xhr": `<div id="out"></div>
<script>setTimeout(() => fetch("/api/items").then(r => r.json()).then(d => {
	document.getElementById("out").innerHTML = '<p class="late">' + d.items.join(",") + '</p>'
}), 200)</script>`,

	"/ready": `<div id="out"></div>
<script>setTimeout(() => document.getElementById("out").innerHTML = '<p id="ready" style="display:none">ready</p>', 200)</script>`,

	"/click": `<button id="more" onclick="document.getElementById('out').innerHTML = '<p class=clicked>clicked</p>'">more</button>
<div id="out"></div>`,

	"/optional": `<button id="hidden" style="display:none" onclick="document.body.dataset.clicked = 'yes'">hidden</button>`,

	"/form": `<input id="q" oninput="document.getElementById('echo').textContent = this.value">
<p id="echo"></p><p id="key"></p>
<script>document.addEventListener("keydown", e => { if (e.key === "Enter") document.getElementById("key").textContent = "enter" })</script>`,

	"/scroll": `<div id="items"><div class="item" style="height:2000px">1</div></div>
<script>let loading = false
window.addEventListener("scroll", () => {
	if (loading || innerHeight + scrollY < document.documentElement.scrollHeight - 10) return
	loading = true
	fetch("/api/items").then(r => r.text()).then(() => {
		const item = document.createElement("div")
		item.className = "item"
		item.style.height = "2000px"
		document.getElementById("items").append(item)
		loading = false
	})
})</script>`,

	"/image": `<img src="/image.svg">`,

	"/eval": `<p>eval</p>`,

	"/cookie": `<script>document.cookie = "leak=1; path=/"</script>`,

	"/init": `<p id="main"></p><p id="frame"></p>
<script>document.getElementById("main").textContent = "" + window.gosInit</script>
<iframe src="/init-frame"></iframe>`,

	"/init-frame": `<script>parent.document.getElementById("frame").textContent = "" + window.gosInit</script>`,

	"/block-url": `<p id="out"></p>
<script src="/blocked.js?v=1" onerror="document.getElementById('out').textContent = 'blocked'"></script>`,
}

// the second sees the first ran
var (
	initA = browser.NewInitScript("browsertest.a", `window.gosInit = "a"`)
	initB = browser.NewInitScript("browsertest.b", `window.gosInit += "b"`)
)

type suite struct {
	exec    *executor.Executor
	srv     *httptest.Server
	images  atomic.Int32
	scripts atomic.Int32
	proxied atomic.Int32
}

// Run renders fixture pages with the driver behind dsn, served by httptest. Requests sent through
// a proxy hit the same server, so a page at http://fixture.test only loads through req.Proxy.
func Run(t *testing.T, dsn string) {
	p, err := browser.Open(dsn)
	if err != nil {
		t.Fatalf("browser.Open: %v", err)
	}
	t.Cleanup(func() {
		if err := p.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})

	adapter, err := httpnative.NewAdapter(&httpnative.Config{Client: &http.Client{Transport: p}})
	if err != nil {
		t.Fatal(err)
	}

	exec, err := executor.New(&executor.Config{Adapter: adapter})
	if err != nil {
		t.Fatal(err)
	}

	s := &suite{exec: exec}
	s.srv = httptest.NewServer(s)
	t.Cleanup(s.srv.Close)

	t.Run("Script", func(t *testing.T) {
		t.Parallel()
		resp, _ := s.render(t, browser.Steps(), s.request("/script"))
		s.expect(t, resp, ".item", "from script")
	})

	t.Run("WaitFor", func(t *testing.T) {
		t.Parallel()
		resp, _ := s.render(t, browser.Steps().WaitFor(".late"), s.request("/xhr"))
		s.expect(t, resp, ".late", "a,b")
	})

	t.Run("WaitReady", func(t *testing.T) {
		t.Parallel()
		resp, _ := s.render(t, browser.Steps().WaitReady("#ready"), s.request("/ready"))
		s.expect(t, resp, "#ready", "ready")
	})

	t.Run("WaitIdle", func(t *testing.T) {
		t.Parallel()
		resp, _ := s.render(t, browser.Steps().WaitIdle(), s.request("/xhr"))
		s.expect(t, resp, ".late", "a,b")
	})

	t.Run("Click", func(t *testing.T) {
		t.Parallel()
		resp, _ := s.render(t, browser.Steps().Click("#more").WaitFor(".clicked"), s.request("/click"))
		s.expect(t, resp, ".clicked", "clicked")
	})

	t.Run("ClickIfVisible", func(t *testing.T) {
		t.Parallel()
		resp, _ := s.render(t, browser.Steps().ClickIfVisible("#absent").ClickIfVisible("#hidden"), s.request("/optional"))
		if got := resp.Css("body").Attr("data-clicked"); len(got) != 0 {
			t.Errorf("a hidden button was clicked")
		}
	})

	t.Run("TypeAndPress", func(t *testing.T) {
		t.Parallel()
		resp, _ := s.render(t, browser.Steps().Type("#q", "goscrapy").Press("Enter"), s.request("/form"))
		s.expect(t, resp, "#echo", "goscrapy")
		s.expect(t, resp, "#key", "enter")
	})

	t.Run("ScrollDown", func(t *testing.T) {
		t.Parallel()
		resp, _ := s.render(t, browser.Steps().ScrollDown(3), s.request("/scroll"))
		if got := len(resp.Css(".item").GetAll()); got != 4 {
			t.Errorf("got %d items after 3 scrolls, want 4", got)
		}
	})

	t.Run("Eval", func(t *testing.T) {
		t.Parallel()
		resp, _ := s.render(t, browser.Steps().Eval(`document.body.dataset.done = "yes"`), s.request("/eval"))
		if got := resp.Css("body").Attr("data-done"); len(got) != 1 || got[0] != "yes" {
			t.Errorf("body data-done is %q, want yes", got)
		}
	})

	t.Run("Screenshot", func(t *testing.T) {
		t.Parallel()
		_, res := s.render(t, browser.Steps().Screenshot().Screenshot(), s.request("/script"))
		if len(res.Screenshots) != 2 {
			t.Fatalf("got %d screenshots, want 2", len(res.Screenshots))
		}
		for _, png := range res.Screenshots {
			if !bytes.HasPrefix(png, []byte("\x89PNG\r\n\x1a\n")) {
				t.Errorf("a screenshot isn't a PNG")
			}
		}
	})

	t.Run("Capture", func(t *testing.T) {
		t.Parallel()
		_, res := s.render(t, browser.Steps().WaitFor(".late").Capture("*/api/*"), s.request("/xhr"))
		if len(res.Captured) != 1 {
			t.Fatalf("got %d captured responses, want 1", len(res.Captured))
		}

		c := res.Captured[0]
		if !strings.HasSuffix(c.URL, "/api/items") || c.Status != http.StatusOK {
			t.Errorf("captured %s %d, want /api/items 200", c.URL, c.Status)
		}
		if got := c.Header.Get("Content-Type"); got != "application/json" {
			t.Errorf("captured Content-Type %q, want application/json", got)
		}
		if string(c.Body) != `{"items":["a","b"]}` {
			t.Errorf("captured body %q", c.Body)
		}
	})

	t.Run("Redirect", func(t *testing.T) {
		t.Parallel()
		resp, _ := s.render(t, browser.Steps(), s.request("/redirect"))
		if resp.StatusCode() != http.StatusOK || resp.Request().URL.Path != "/script" {
			t.Errorf("got %d %s, want 200 /script", resp.StatusCode(), resp.Request().URL.Path)
		}
		s.expect(t, resp, ".item", "from script")
	})

	t.Run("NotFound", func(t *testing.T) {
		t.Parallel()
		resp, _ := s.render(t, browser.Steps(), s.request("/missing"))
		if resp.StatusCode() != http.StatusNotFound {
			t.Errorf("got status %d, want 404", resp.StatusCode())
		}
		s.expect(t, resp, ".status", "not found")
	})

	t.Run("SelfNavigation", func(t *testing.T) {
		t.Parallel()
		// the status and headers of the page it ends on, not of the first
		resp, _ := s.render(t, browser.Steps().WaitFor("#method"), s.request("/challenge"))
		challenge := resp.Header().Get("X-Challenge")
		if resp.StatusCode() != http.StatusOK || challenge != "" {
			t.Errorf("got %d with X-Challenge %q, want 200 without", resp.StatusCode(), challenge)
		}
		s.expect(t, resp, "#method", http.MethodGet)
	})

	t.Run("Timeout", func(t *testing.T) {
		t.Parallel()
		start := time.Now()
		req := browser.Steps().Timeout(500 * time.Millisecond).Render(s.request("/slow").Context(t.Context()))
		err := s.exec.Execute(req, worker.NewResponse())
		if !errors.Is(err, context.DeadlineExceeded) || core.IsPermanent(err) {
			t.Errorf("got %v, want a deadline that can be retried", err)
		}
		if took := time.Since(start); took > 5*time.Second {
			t.Errorf("took %s with a 500ms timeout", took)
		}
	})

	t.Run("Block", func(t *testing.T) {
		t.Parallel()
		s.render(t, browser.Steps().Block("image"), s.request("/image"))
		if got := s.images.Load(); got != 0 {
			t.Fatalf("a blocked image was loaded %d times", got)
		}

		s.render(t, browser.Steps(), s.request("/image"))
		if s.images.Load() == 0 {
			t.Errorf("the image wasn't loaded without blocking")
		}
	})

	t.Run("InitScript", func(t *testing.T) {
		t.Parallel()
		resp, _ := s.renderOptional(t, browser.Steps().InitScript(initA).InitScript(initB), s.request("/init"))
		s.expect(t, resp, "#main", "ab")
		s.expect(t, resp, "#frame", "ab")
	})

	t.Run("BlockURL", func(t *testing.T) {
		t.Parallel()
		resp, _ := s.renderOptional(t, browser.Steps().BlockURL("*/blocked.js?v=*"), s.request("/block-url"))
		s.expect(t, resp, "#out", "blocked")

		// with proxy credentials, where a driver may pause every request
		host := strings.TrimPrefix(s.srv.URL, "http://")
		req := (&core.Request{}).Url("http://fixture.test/block-url").Proxy("http://" + proxyAuth + "@" + host)
		resp, _ = s.render(t, browser.Steps().BlockURL("*/blocked.js?v=*"), req)
		s.expect(t, resp, "#out", "blocked")

		if got := s.scripts.Load(); got != 0 {
			t.Fatalf("a blocked script was loaded %d times", got)
		}

		// only * is special, ? is a character
		resp, _ = s.render(t, browser.Steps().BlockURL("*/blocked?js*"), s.request("/block-url"))
		s.expect(t, resp, "#out", "loaded")

		resp, _ = s.render(t, browser.Steps(), s.request("/block-url"))
		s.expect(t, resp, "#out", "loaded")
	})

	t.Run("Headers", func(t *testing.T) {
		t.Parallel()
		req := s.request("/headers").
			SetHeader("User-Agent", "goscrapy-test").
			SetHeader("X-Test", "yes").
			SetHeader("Cookie", "session=abc")

		resp, _ := s.render(t, browser.Steps(), req)
		s.expect(t, resp, "#ua", "goscrapy-test")
		s.expect(t, resp, "#navigator-ua", "goscrapy-test")
		s.expect(t, resp, "#x-test", "yes")
		s.expect(t, resp, "#cookie", "session=abc")
	})

	t.Run("Methods", func(t *testing.T) {
		t.Parallel()
		for _, c := range []struct {
			name, method, path, ctype, body string
			// the method /echo got
			want string
		}{
			{"Post", http.MethodPost, "/echo", "application/x-www-form-urlencoded", "q=go+scraping", http.MethodPost},
			{"Put", http.MethodPut, "/echo", "application/json", `{"q":"go"}`, http.MethodPut},
			{"Delete", http.MethodDelete, "/echo", "", "", http.MethodDelete},
			// a 303 makes it a GET
			{"SeeOther", http.MethodPost, "/see-other", "application/x-www-form-urlencoded", "q=go", http.MethodGet},
			// a 307 keeps the method, the body and the headers
			{"TemporaryRedirect", http.MethodPost, "/temporary", "application/json", `{"q":"go"}`, http.MethodPost},
		} {
			t.Run(c.name, func(t *testing.T) {
				t.Parallel()
				req := s.request(c.path).Method(c.method).Body(c.body)
				if c.ctype != "" {
					req.SetHeader("Content-Type", c.ctype)
				}

				resp := worker.NewResponse()
				err := s.exec.Execute(browser.Render(req.Context(t.Context())), resp)
				if errors.Is(err, browser.ErrUnsupported) && core.IsPermanent(err) {
					t.Skipf("the driver can't send %s: %v", c.method, err)
				}
				if err != nil {
					t.Fatalf("render %s %s: %v", c.method, c.path, err)
				}

				if resp.Request().URL.Path != "/echo" {
					t.Errorf("got %s, want /echo", resp.Request().URL.Path)
				}
				s.expect(t, resp, "#method", c.want)
				s.expect(t, resp, "#script", "ran")

				ctype, body, origin := c.ctype, c.body, s.srv.URL
				if c.want == http.MethodGet {
					ctype, body, origin = "", "", ""
				}
				s.expect(t, resp, "#type", ctype)
				s.expect(t, resp, "#body", body)
				// a form on the site would send it
				s.expect(t, resp, "#origin", origin)
			})
		}
	})

	t.Run("Isolation", func(t *testing.T) {
		t.Parallel()
		s.render(t, browser.Steps(), s.request("/cookie"))
		resp, _ := s.render(t, browser.Steps(), s.request("/headers"))
		s.expect(t, resp, "#cookie", "")
	})

	t.Run("RunScript", func(t *testing.T) {
		t.Parallel()
		resp, res := s.render(t, browser.Steps().Run(formScript), s.request("/form"))
		if got := res.Values["echo"]; got != "goscrapy" {
			t.Errorf("the script set echo to %v, want goscrapy", got)
		}
		// the page the script went to
		if resp.Request().URL.Path != "/script" {
			t.Errorf("got %s, want /script", resp.Request().URL.Path)
		}
		s.expect(t, resp, ".item", "from script")
	})

	t.Run("Snapshot", func(t *testing.T) {
		t.Parallel()
		_, res := s.render(t, browser.Steps().Run(snapshotScript), s.request("/click"))
		before, _ := res.Values["before"].(core.IResponseReader)
		after, _ := res.Values["after"].(core.IResponseReader)
		if before == nil || after == nil {
			t.Fatalf("the script kept no snapshots")
		}
		s.expect(t, before, ".clicked", "")
		s.expect(t, after, ".clicked", "clicked")
		if after.StatusCode() != http.StatusOK || after.Request().URL.Path != "/click" {
			t.Errorf("got %d %s, want 200 /click", after.StatusCode(), after.Request().URL.Path)
		}
	})

	t.Run("Session", func(t *testing.T) {
		t.Parallel()
		s.render(t, browser.Steps(), s.request("/cookie").CookieJar("browsertest-a"))

		resp, _ := s.render(t, browser.Steps(), s.request("/headers").CookieJar("browsertest-a"))
		s.expect(t, resp, "#cookie", "leak=1")

		resp, _ = s.render(t, browser.Steps(), s.request("/headers").CookieJar("browsertest-b"))
		s.expect(t, resp, "#cookie", "")
	})

	t.Run("CookieBridge", func(t *testing.T) {
		t.Parallel()
		resp, _ := s.render(t, browser.Steps(), s.request("/cookie"))
		if !slices.ContainsFunc(resp.Cookies(), func(c *http.Cookie) bool { return c.Name == "leak" && c.Value == "1" }) {
			t.Errorf("the cookie the page set isn't in Set-Cookie: %v", resp.Header().Values("Set-Cookie"))
		}
	})

	t.Run("Proxy", func(t *testing.T) {
		t.Parallel()
		host := strings.TrimPrefix(s.srv.URL, "http://")
		req := (&core.Request{}).Url("http://fixture.test/script").Proxy("http://" + proxyAuth + "@" + host)

		resp, _ := s.render(t, browser.Steps(), req)
		s.expect(t, resp, ".item", "from script")
		if s.proxied.Load() == 0 {
			t.Errorf("the page didn't load through the proxy")
		}

		// the body is sent again with the credentials
		req = (&core.Request{}).Url("http://fixture.test/echo").Proxy("http://" + proxyAuth + "@" + host).Method(http.MethodPost).Body("q=go")
		resp, _ = s.render(t, browser.Steps(), req)
		s.expect(t, resp, "#method", http.MethodPost)
		s.expect(t, resp, "#body", "q=go")
	})
}

// formScript types, reads the echo back and goes to /script
func formScript(ctx context.Context, p *browser.Page) error {
	if err := p.Type("#q", "goscrapy"); err != nil {
		return err
	}

	var echo string
	if err := p.Eval(`document.getElementById("echo").textContent`, &echo); err != nil {
		return err
	}
	p.Set("echo", echo)

	if ok, err := p.Visible("#echo"); err != nil || !ok {
		return fmt.Errorf("the echo isn't visible: %v", err)
	}

	u, err := p.URL()
	if err != nil {
		return err
	}
	return p.Navigate(strings.Replace(u, "/form", "/script", 1))
}

// snapshotScript keeps the page before and after a click
func snapshotScript(ctx context.Context, p *browser.Page) error {
	before, err := p.Snapshot()
	if err != nil {
		return err
	}
	p.Set("before", before)

	if err := p.Click("#more"); err != nil {
		return err
	}
	if err := p.WaitFor(".clicked"); err != nil {
		return err
	}

	after, err := p.Snapshot()
	if err != nil {
		return err
	}
	p.Set("after", after)
	return nil
}

func (s *suite) request(path string) *core.Request {
	return (&core.Request{}).Url(s.srv.URL + path)
}

// render renders req with spec like a spider would, through the executor
func (s *suite) render(t *testing.T, spec browser.Spec, req *core.Request) (core.IResponseReader, *browser.Result) {
	t.Helper()

	resp := worker.NewResponse()
	if err := s.exec.Execute(spec.Render(req.Context(t.Context())), resp); err != nil {
		t.Fatalf("render %s: %v", req.URL, err)
	}

	res, ok := browser.ResultFrom(resp)
	if !ok {
		t.Fatalf("render %s: no result", req.URL)
	}
	return resp, res
}

// renderOptional is render for what a driver may not do, it skips the test if the driver can't
func (s *suite) renderOptional(t *testing.T, spec browser.Spec, req *core.Request) (core.IResponseReader, *browser.Result) {
	t.Helper()

	resp := worker.NewResponse()
	err := s.exec.Execute(spec.Render(req.Context(t.Context())), resp)
	if errors.Is(err, browser.ErrUnsupported) && core.IsPermanent(err) {
		t.Skipf("the driver can't: %v", err)
	}
	if err != nil {
		t.Fatalf("render %s: %v", req.URL, err)
	}

	res, ok := browser.ResultFrom(resp)
	if !ok {
		t.Fatalf("render %s: no result", req.URL)
	}
	return resp, res
}

func (s *suite) expect(t *testing.T, resp core.IResponseReader, sel, want string) {
	t.Helper()
	if got := strings.Join(resp.Css(sel).Text(), ""); got != want {
		t.Errorf("%s is %q, want %q", sel, got, want)
	}
}

func (s *suite) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// an absolute url came through the proxy
	if r.URL.IsAbs() {
		if r.Header.Get("Proxy-Authorization") != "Basic "+base64.StdEncoding.EncodeToString([]byte(proxyAuth)) {
			w.Header().Set("Proxy-Authenticate", `Basic realm="browsertest"`)
			w.WriteHeader(http.StatusProxyAuthRequired)
			return
		}
		s.proxied.Add(1)
	}

	w.Header().Set("Cache-Control", "no-store")

	switch r.URL.Path {
	case "/api/items":
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"items":["a","b"]}`)
	case "/image.svg":
		s.images.Add(1)
		w.Header().Set("Content-Type", "image/svg+xml")
		fmt.Fprint(w, `<svg xmlns="http://www.w3.org/2000/svg" width="1" height="1"/>`)
	case "/blocked.js":
		s.scripts.Add(1)
		w.Header().Set("Content-Type", "text/javascript")
		fmt.Fprint(w, `document.getElementById("out").textContent = "loaded"`)
	case "/redirect":
		http.Redirect(w, r, "/script", http.StatusFound)
	case "/see-other":
		http.Redirect(w, r, "/echo", http.StatusSeeOther)
	case "/temporary":
		http.Redirect(w, r, "/echo", http.StatusTemporaryRedirect)
	case "/echo":
		body, _ := io.ReadAll(r.Body)
		writePage(w, http.StatusOK, fmt.Sprintf(`<p id="method">%s</p><p id="type">%s</p><p id="origin">%s</p><p id="body">%s</p><p id="script"></p>
<script>document.getElementById("script").textContent = "ran"</script>`,
			html.EscapeString(r.Method), html.EscapeString(r.Header.Get("Content-Type")), html.EscapeString(r.Header.Get("Origin")), html.EscapeString(string(body))))
	case "/missing":
		writePage(w, http.StatusNotFound, `<p class="status">not found</p>`)
	case "/challenge":
		// sends a form once loaded, as a challenge page does once passed
		w.Header().Set("X-Challenge", "1")
		writePage(w, http.StatusForbidden, `<form id="pass" method="post" action="/see-other"></form>
<script>setTimeout(() => document.getElementById("pass").submit(), 100)</script>`)
	case "/slow":
		select {
		case <-r.Context().Done():
		case <-time.After(10 * time.Second):
		}
	case "/headers":
		writePage(w, http.StatusOK, fmt.Sprintf(`<p id="ua">%s</p><p id="x-test">%s</p><p id="cookie">%s</p><p id="navigator-ua"></p>
<script>document.getElementById("navigator-ua").textContent = navigator.userAgent</script>`,
			html.EscapeString(r.UserAgent()), html.EscapeString(r.Header.Get("X-Test")), html.EscapeString(r.Header.Get("Cookie"))))
	default:
		page, ok := pages[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		writePage(w, http.StatusOK, page)
	}
}

func writePage(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	fmt.Fprintf(w, "<!doctype html><html><head><title>browsertest</title></head><body>%s</body></html>", body)
}
