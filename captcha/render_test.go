package captcha

import (
	"context"
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tech-engine/goscrapy/browser"
	"github.com/tech-engine/goscrapy/browser/browsertest"
	_ "github.com/tech-engine/goscrapy/browser/cdp"
	"github.com/tech-engine/goscrapy/pkg/core"
	"github.com/tech-engine/goscrapy/pkg/executor"
	httpnative "github.com/tech-engine/goscrapy/pkg/executor_adapters/http_native"
	"github.com/tech-engine/goscrapy/pkg/worker"
)

// the vendors' hosts, the tests don't reach them
var vendors = []string{
	"https://www.google.com/*",
	"https://www.recaptcha.net/*",
	"https://js.hcaptcha.com/*",
	"https://challenges.cloudflare.com/*",
}

// fakes of the widgets' scripts, with the documented api and the timing of the real ones
var fakes = map[string]string{
	// a loader that adds the main script, as reCAPTCHA's
	"/fake/recaptcha.js": `(() => {
  const url = new URL(document.currentScript.src);
  const g = window.grecaptcha = window.grecaptcha || {};
  const api = url.searchParams.has('enterprise') ? (g.enterprise = g.enterprise || {}) : g;
  window.__ready = [];
  api.ready = f => window.__ready.push(f);
  const s = document.createElement('script');
  s.src = '/fake/recaptcha-main.js' + url.search;
  document.head.append(s);
})()`,

	// it calls the page back while it runs, before its load event. Without render=explicit it renders
	// the widgets in the markup, a button gets its field in a div before it.
	"/fake/recaptcha-main.js": `(() => {
  const url = new URL(document.currentScript.src);
  const api = url.searchParams.has('enterprise') ? window.grecaptcha.enterprise : window.grecaptcha;
  let n = 0;
  api.render = c => {
    const el = typeof c === 'string' ? document.getElementById(c) : c;
    const f = document.createElement('textarea');
    f.name = 'g-recaptcha-response';
    f.style.display = 'none';
    if (el.matches('button, input')) {
      const div = document.createElement('div');
      div.append(f);
      el.before(div);
    } else {
      el.append(f);
    }
    return n++;
  };
  if ((url.searchParams.get('render') ?? 'onload') === 'onload') {
    document.querySelectorAll('.g-recaptcha').forEach(el => api.render(el));
  }
  api.execute = () => Promise.resolve('real-token');
  api.getResponse = () => '';
  api.reset = () => {};
  api.ready = f => f();
  window.__ready.splice(0).forEach(f => f());
  const onload = url.searchParams.get('onload');
  if (onload) window[onload]();
})()`,

	// its grecaptcha is the hcaptcha object, it calls the page back after its load event. Without
	// render=explicit it renders the widgets in the markup, a button in a copy of it before it.
	"/fake/hcaptcha.js": `(() => {
  const url = new URL(document.currentScript.src);
  let n = 0;
  const api = {
    render(c) {
      const id = 'hc' + n++;
      let el = typeof c === 'string' ? document.getElementById(c) : c;
      if (el.matches('button, input')) {
        const copy = document.createElement('div');
        copy.className = 'h-captcha';
        copy.dataset.sitekey = el.dataset.sitekey;
        copy.dataset.hcaptchaSourceId = "button[data-hcaptcha-widget-id='" + id + "']";
        el.dataset.hcaptchaWidgetId = id;
        el.before(copy);
        el = copy;
      }
      for (const name of ['g-recaptcha-response', 'h-captcha-response']) {
        const f = document.createElement('textarea');
        f.name = name;
        f.style.display = 'none';
        el.append(f);
      }
      return id;
    },
    execute: (id, opts) => opts && opts.async ? new Promise(() => {}) : undefined,
    getResponse: () => '',
    reset() {},
    remove() {},
  };
  window.hcaptcha = api;
  if (!window.grecaptcha) window.grecaptcha = api;
  if ((url.searchParams.get('render') ?? 'onload') === 'onload') {
    document.querySelectorAll('.h-captcha').forEach(el => api.render(el));
  }
  const onload = url.searchParams.get('onload');
  if (onload) setTimeout(() => window[onload]());
})()`,

	// it won't load if its global is there before it, it calls the page back after its load event
	"/fake/turnstile.js": `(() => {
  if ('turnstile' in window) return;
  const url = new URL(document.currentScript.src);
  let n = 0;
  const tokens = {};
  window.turnstile = {
    render(c, p) {
      const id = 'cf-chl-widget-' + n++;
      const f = document.createElement('input');
      f.type = 'hidden';
      f.name = p['response-field-name'] || 'cf-turnstile-response';
      document.querySelector(c).append(f);
      tokens[id] = '';
      // a widget that passes by itself, at once or when the page says
      if (p.sitekey === 'ts-self') {
        tokens[id] = 'real-ts';
        p.callback('real-ts');
      }
      window.pass = token => {
        tokens[id] = token;
        p.callback(token);
      };
      return id;
    },
    execute() {},
    getResponse: id => tokens[id],
    reset() {},
    remove() {},
  };
  const onload = url.searchParams.get('onload');
  if (onload) setTimeout(() => window[onload]());
})()`,
}

// each page in a form that posts to /submit. The callback done puts the token in #cb and shows
// #solved, submitForm also submits the form.
var pages = map[string]string{
	"/recaptcha": `<div class="g-recaptcha" data-sitekey="rc" data-callback="done"></div>
<script src="https://www.google.com/recaptcha/api.js" async defer></script>`,

	"/recaptcha-v3-bound": `<button id="bound" class="g-recaptcha" data-sitekey="rc-v3-bound" data-callback="submitForm" data-action="submit">submit</button>
<script src="https://www.google.com/recaptcha/api.js"></script>`,

	// its script renders it, the field goes next to the button
	"/recaptcha-bound": `<button class="g-recaptcha" data-sitekey="rc-bound" data-callback="submitForm">submit</button>
<script src="/fake/recaptcha.js" async defer></script>`,

	// it adds the script after its load event, as an app does, enterprise.js is there for Find
	"/recaptcha-late": `<div class="g-recaptcha" data-sitekey="rc-late" data-callback="done"></div>
<script>addEventListener("load", () => setTimeout(() => {
	for (const src of ["https://www.google.com/recaptcha/enterprise.js", "/fake/recaptcha.js?enterprise"]) {
		const s = document.createElement("script")
		s.src = src
		document.head.append(s)
	}
}, 500))</script>`,

	"/hcaptcha": `<div class="h-captcha" data-sitekey="hc" data-callback="done"></div>
<script src="https://js.hcaptcha.com/1/api.js" async defer></script>`,

	// its script renders it in a copy of the button, it's solved once
	"/hcaptcha-bound": `<button class="h-captcha" data-sitekey="hc-bound" data-callback="submitForm">submit</button>
<script src="/fake/hcaptcha.js" async defer></script>`,

	"/turnstile": `<div class="cf-turnstile" data-sitekey="ts" data-action="login" data-cdata="session" data-response-field-name="ts" data-callback="done"></div>
<script src="https://challenges.cloudflare.com/turnstile/v0/api.js" async defer></script>`,

	// the page reads it with getResponse, or in its callback
	"/turnstile-no-field": `<div class="cf-turnstile" data-sitekey="ts-no-field" data-response-field="false" data-callback="done"></div>
<script src="https://challenges.cloudflare.com/turnstile/v0/api.js" async defer></script>`,

	// a widget that passed by itself, and a v3 token the page asks for later
	"/self-and-v3": `<div class="cf-turnstile" data-sitekey="ts-self-v3"><input type="hidden" name="cf-turnstile-response" value="real-ts"></div>
<script src="https://www.google.com/recaptcha/api.js?render=rc-later"></script>
<script src="/fake/recaptcha.js?render=rc-later"></script>
<script>grecaptcha.ready(() => setTimeout(() => grecaptcha.execute("rc-later", {action: "later"}).then(done), 500))</script>`,

	"/recaptcha-explicit": `<div id="box"></div>
<script>function onLoad() {
	grecaptcha.render("box", {sitekey: "rc-explicit", callback: t => {
		document.getElementById("resp").value = grecaptcha.getResponse()
		done(t)
	}})
}</script>
<script src="/fake/recaptcha.js?onload=onLoad&render=explicit" async defer></script>`,

	// rendered from its container's data-*
	"/recaptcha-data": `<div id="box" data-sitekey="rc-data" data-callback="done"></div>
<script>function onLoad() { grecaptcha.render("box") }</script>
<script src="/fake/recaptcha.js?onload=onLoad&render=explicit" async defer></script>`,

	// a global the page set to something else doesn't break the hooks
	"/odd-globals": `<div id="box"></div>
<script>window.hcaptcha = 1</script>
<script>function onLoad() { grecaptcha.render("box", {sitekey: "rc-odd", callback: done}) }</script>
<script src="/fake/recaptcha.js?onload=onLoad&render=explicit" async defer></script>`,

	// it asks twice for the same token, it's solved once
	"/recaptcha-v3-twice": `<script src="/fake/recaptcha.js?render=rc-twice"></script>
<script>grecaptcha.ready(async () => {
	const [a, b] = await Promise.all([grecaptcha.execute("rc-twice", {action: "a"}), grecaptcha.execute("rc-twice", {action: "a"})])
	done(a === b ? a : "differ")
})</script>`,

	"/recaptcha-v3": `<script src="/fake/recaptcha.js?render=rc-v3"></script>
<script>grecaptcha.ready(() => grecaptcha.execute("rc-v3", {action: "login"}).then(done))</script>`,

	"/recaptcha-enterprise": `<script src="/fake/recaptcha.js?render=rc-enterprise&enterprise"></script>
<script>grecaptcha.enterprise.ready(async () => done(await grecaptcha.enterprise.execute("rc-enterprise", {action: "LOGIN"})))</script>`,

	// its markup is rendered in js too, later, it's solved once
	"/recaptcha-markup": `<div id="box" class="g-recaptcha" data-sitekey="rc-markup"></div>
<script>function onLoad() { setTimeout(() => grecaptcha.render("box", {sitekey: "rc-markup", callback: done}), 1500) }</script>
<script src="/fake/recaptcha.js?onload=onLoad&render=explicit" async defer></script>`,

	"/hcaptcha-async": `<div id="box"></div>
<script>function onLoad() {
	const id = hcaptcha.render("box", {sitekey: "hc-async", size: "invisible"})
	hcaptcha.execute(id, {async: true}).then(({response}) => done(response))
}</script>
<script src="/fake/hcaptcha.js?onload=onLoad&render=explicit" async defer></script>`,

	"/turnstile-explicit": `<div id="box"></div>
<script>function onLoad() {
	turnstile.render("#box", {sitekey: "ts-explicit", action: "a", cData: "c", chlPageData: "pd", callback: done})
}</script>
<script src="/fake/turnstile.js?onload=onLoad&render=explicit" async defer></script>`,

	"/turnstile-self": `<div id="box"></div>
<script>function onLoad() { turnstile.render("#box", {sitekey: "ts-self", callback: done}) }</script>
<script src="/fake/turnstile.js?onload=onLoad&render=explicit" async defer></script>`,

	// it passes by itself once the page has Solve's token
	"/turnstile-late": `<div id="box"></div>
<script>function onLoad() {
	turnstile.render("#box", {sitekey: "ts-late", callback: t => {
		done(t)
		if (t !== "real-late") setTimeout(() => pass("real-late"), 100)
	}})
}</script>
<script src="/fake/turnstile.js?onload=onLoad&render=explicit" async defer></script>`,

	// its widget passed by itself, its field holds the token
	"/turnstile-self-markup": `<div class="cf-turnstile" data-sitekey="ts-self-markup" data-callback="done">
<input type="hidden" name="cf-turnstile-response" value="real-ts"></div>`,

	// it passes by itself while it's solved
	"/turnstile-race": `<div class="cf-turnstile" data-sitekey="ts-race" data-callback="done"><input type="hidden" name="cf-turnstile-response"></div>
<script>const timer = setInterval(async () => {
	if (await (await fetch("/signal?key=ts-race")).text() !== "1") return
	clearInterval(timer)
	document.querySelector("[name=cf-turnstile-response]").value = "real-race"
	done("real-race")
}, 50)</script>`,

	// it leaves while it's solved, for a page with a widget in the same place
	"/nav-away": `<div class="cf-turnstile" data-sitekey="ts-nav" data-callback="done"></div>
<script src="https://challenges.cloudflare.com/turnstile/v0/api.js" async defer></script>
<script>const timer = setInterval(async () => {
	if (await (await fetch("/signal?key=ts-nav")).text() !== "1") return
	clearInterval(timer)
	location.href = "/nav-target"
}, 50)</script>`,

	"/nav-target": `<div class="cf-turnstile" data-sitekey="ts-target" data-callback="done"></div>
<script src="https://challenges.cloudflare.com/turnstile/v0/api.js" async defer></script>`,

	// a click brings a second captcha
	"/two-solves": `<div class="h-captcha" data-sitekey="hc-first" data-callback="done"></div>
<script src="https://js.hcaptcha.com/1/api.js" async defer></script>
<div id="box2"></div>
<input type="hidden" id="second" name="second">
<button id="next" type="button" onclick="setTimeout(() => turnstile.render('#box2', {sitekey: 'ts-second', callback: t => document.getElementById('second').value = t}), 300)">next</button>
<script src="/fake/turnstile.js" async defer></script>`,

	"/v3-script": `<script src="https://www.google.com/recaptcha/api.js?render=rc-v3-script"></script>`,

	"/slow": `<div class="cf-turnstile" data-sitekey="slow"></div>
<script src="https://challenges.cloudflare.com/turnstile/v0/api.js" async defer></script>`,

	"/plain": `<p>no captcha</p>`,
}

// the site keys whose solve tells the page it's being solved, see /signal, and takes a while
var signal = map[string]bool{
	"ts-race": true,
	"ts-nav":  true,
}

// the site keys being solved
var signaled sync.Map

// fakeSolver answers with tok-<site key> and keeps each task without its user agent, which varies.
// The site key slow blocks until the solve is canceled.
type fakeSolver struct {
	mu    sync.Mutex
	tasks map[string]Task
}

func (s *fakeSolver) Solve(ctx context.Context, t Task) (Solution, error) {
	var key, ua string
	switch v := t.(type) {
	case RecaptchaV2:
		key, ua, v.UserAgent = v.SiteKey, v.UserAgent, ""
		t = v
	case RecaptchaV3:
		key, ua, v.UserAgent = v.SiteKey, v.UserAgent, ""
		t = v
	case Hcaptcha:
		key, ua, v.UserAgent = v.SiteKey, v.UserAgent, ""
		t = v
	case Turnstile:
		key, ua, v.UserAgent = v.SiteKey, v.UserAgent, ""
		t = v
	default:
		return Solution{}, fmt.Errorf("%w %s", ErrUnsupported, t.Kind())
	}

	if ua == "" {
		return Solution{}, fmt.Errorf("%w, no user agent", ErrInvalidTask)
	}

	if key == "slow" {
		<-ctx.Done()
		return Solution{}, ctx.Err()
	}

	if signal[key] {
		signaled.Store(key, true)

		select {
		case <-ctx.Done():
			return Solution{}, ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}

	s.mu.Lock()
	s.tasks[key] = t
	s.mu.Unlock()

	return Solution{
		ID:    "id-" + key,
		Token: "tok-" + key,
	}, nil
}

func (s *fakeSolver) task(key string) Task {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.tasks[key]
}

type renderer struct {
	exec *executor.Executor
	srv  *httptest.Server
}

func newRenderer(t *testing.T) *renderer {
	p, err := browser.Open("cdp://local")
	require.NoError(t, err)
	t.Cleanup(func() {
		p.Close()
	})

	adapter, err := httpnative.NewAdapter(&httpnative.Config{
		Client: &http.Client{
			Transport: p,
		},
	})
	require.NoError(t, err)

	exec, err := executor.New(&executor.Config{
		Adapter: adapter,
	})
	require.NoError(t, err)

	r := &renderer{
		exec: exec,
		srv:  browsertest.NewServer(http.HandlerFunc(serve)),
	}
	t.Cleanup(r.srv.Close)

	return r
}

func (r *renderer) render(t *testing.T, spec browser.Spec, path string) (core.IResponseReader, error) {
	req := (&core.Request{}).Url(r.srv.URL + path).Context(t.Context())
	resp := worker.NewResponse()

	return resp, r.exec.Execute(spec.BlockURL(vendors...).Render(req), resp)
}

func serve(w http.ResponseWriter, r *http.Request) {
	if js, ok := fakes[r.URL.Path]; ok {
		w.Header().Set("Content-Type", "text/javascript")
		fmt.Fprint(w, js)

		return
	}

	// 1 while the solver solves the site key
	if r.URL.Path == "/signal" {
		if _, ok := signaled.Load(r.URL.Query().Get("key")); ok {
			fmt.Fprint(w, "1")
		}

		return
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")

	// the posted fields, each in an element with its name as id
	if r.URL.Path == "/submit" {
		r.ParseForm()
		fmt.Fprint(w, `<p id="posted">posted</p>`)

		for name, values := range r.PostForm {
			fmt.Fprintf(w, `<p id="%s">%s</p>`,
				html.EscapeString(name),
				html.EscapeString(strings.Join(values, ",")),
			)
		}

		return
	}

	page, ok := pages[r.URL.Path]
	if !ok {
		http.NotFound(w, r)
		return
	}

	fmt.Fprintf(w, `<!doctype html><html><head><script>
function done(t) { document.getElementById("cb").value = t; document.getElementById("solved").hidden = false }
function submitForm(t) { document.getElementById("cb").value = t; document.getElementById("f").submit() }
</script></head><body><p id="solved" hidden>solved</p>
<form id="f" method="POST" action="/submit"><input type="hidden" id="cb" name="cb"><input type="hidden" id="resp" name="resp">%s
<button id="go">go</button></form></body></html>`, page)
}

func TestSolve(t *testing.T) {
	solver := &fakeSolver{
		tasks: make(map[string]Task),
	}
	Bind(defaultName, solver)
	signaled.Clear()

	r := newRenderer(t)

	// open the browser first, else the parallel renders below spend their time waiting for it
	_, err := r.render(t, browser.Steps(), "/plain")
	require.NoError(t, err)

	// solved, then submitted
	submit := browser.Steps().Run(Solve).WaitFor("#solved").Click("#go").WaitFor("#posted")
	// the page submits from its callback
	bound := browser.Steps().Run(Solve).WaitFor("#posted")

	site := func(path string) Site {
		return Site{
			URL: r.srv.URL + path,
		}
	}

	tests := []struct {
		path string
		spec browser.Spec
		key  string
		want Task
		// the posted fields that hold the token, besides cb
		fields []string
	}{
		{
			path: "/recaptcha",
			spec: submit,
			key:  "rc",
			want: RecaptchaV2{
				Site:    site("/recaptcha"),
				SiteKey: "rc",
			},
			fields: []string{"g-recaptcha-response"},
		},
		{
			path: "/recaptcha-v3-bound",
			spec: bound,
			key:  "rc-v3-bound",
			want: RecaptchaV3{
				Site:    site("/recaptcha-v3-bound"),
				SiteKey: "rc-v3-bound",
				Action:  "submit",
			},
			fields: []string{"g-recaptcha-response"},
		},
		{
			path: "/recaptcha-bound",
			spec: bound,
			key:  "rc-bound",
			want: RecaptchaV2{
				Site:      site("/recaptcha-bound"),
				SiteKey:   "rc-bound",
				Invisible: true,
			},
			fields: []string{"g-recaptcha-response"},
		},
		{
			path: "/recaptcha-late",
			spec: submit,
			key:  "rc-late",
			want: RecaptchaV2{
				Site:       site("/recaptcha-late"),
				SiteKey:    "rc-late",
				Enterprise: true,
			},
			fields: []string{"g-recaptcha-response"},
		},
		{
			path: "/hcaptcha",
			spec: submit,
			key:  "hc",
			want: Hcaptcha{
				Site:    site("/hcaptcha"),
				SiteKey: "hc",
			},
			fields: []string{"h-captcha-response"},
		},
		{
			path: "/hcaptcha-bound",
			spec: bound,
			key:  "hc-bound",
			want: Hcaptcha{
				Site:      site("/hcaptcha-bound"),
				SiteKey:   "hc-bound",
				Invisible: true,
			},
			fields: []string{"h-captcha-response", "g-recaptcha-response"},
		},
		{
			path: "/turnstile",
			spec: submit,
			key:  "ts",
			want: Turnstile{
				Site:    site("/turnstile"),
				SiteKey: "ts",
				Action:  "login",
				CData:   "session",
			},
			fields: []string{"ts"},
		},
		{
			path: "/turnstile-no-field",
			spec: submit,
			key:  "ts-no-field",
			want: Turnstile{
				Site:    site("/turnstile-no-field"),
				SiteKey: "ts-no-field",
			},
		},
		{
			path: "/self-and-v3",
			spec: With(submit),
			key:  "rc-later",
			want: RecaptchaV3{
				Site:    site("/self-and-v3"),
				SiteKey: "rc-later",
				Action:  "later",
			},
		},
		{
			path: "/recaptcha-explicit",
			spec: With(submit),
			key:  "rc-explicit",
			want: RecaptchaV2{
				Site:    site("/recaptcha-explicit"),
				SiteKey: "rc-explicit",
			},
			fields: []string{"g-recaptcha-response", "resp"},
		},
		{
			path: "/recaptcha-v3",
			spec: With(submit),
			key:  "rc-v3",
			want: RecaptchaV3{
				Site:    site("/recaptcha-v3"),
				SiteKey: "rc-v3",
				Action:  "login",
			},
		},
		{
			path: "/recaptcha-enterprise",
			spec: With(submit),
			key:  "rc-enterprise",
			want: RecaptchaV3{
				Site:       site("/recaptcha-enterprise"),
				SiteKey:    "rc-enterprise",
				Action:     "LOGIN",
				Enterprise: true,
			},
		},
		{
			path: "/recaptcha-markup",
			spec: With(submit),
			key:  "rc-markup",
			want: RecaptchaV2{
				Site:    site("/recaptcha-markup"),
				SiteKey: "rc-markup",
			},
			fields: []string{"g-recaptcha-response"},
		},
		{
			path: "/recaptcha-data",
			spec: With(submit),
			key:  "rc-data",
			want: RecaptchaV2{
				Site:    site("/recaptcha-data"),
				SiteKey: "rc-data",
			},
			fields: []string{"g-recaptcha-response"},
		},
		{
			path: "/odd-globals",
			spec: With(submit),
			key:  "rc-odd",
			want: RecaptchaV2{
				Site:    site("/odd-globals"),
				SiteKey: "rc-odd",
			},
			fields: []string{"g-recaptcha-response"},
		},
		{
			path: "/recaptcha-v3-twice",
			spec: With(submit),
			key:  "rc-twice",
			want: RecaptchaV3{
				Site:    site("/recaptcha-v3-twice"),
				SiteKey: "rc-twice",
				Action:  "a",
			},
		},
		{
			path: "/hcaptcha-async",
			spec: With(submit),
			key:  "hc-async",
			want: Hcaptcha{
				Site:      site("/hcaptcha-async"),
				SiteKey:   "hc-async",
				Invisible: true,
			},
			fields: []string{"h-captcha-response", "g-recaptcha-response"},
		},
		{
			path: "/turnstile-explicit",
			spec: With(submit),
			key:  "ts-explicit",
			want: Turnstile{
				Site:     site("/turnstile-explicit"),
				SiteKey:  "ts-explicit",
				Action:   "a",
				CData:    "c",
				PageData: "pd",
			},
			fields: []string{"cf-turnstile-response"},
		},
	}

	for _, tt := range tests {
		t.Run(strings.TrimPrefix(tt.path, "/"), func(t *testing.T) {
			t.Parallel()

			resp, err := r.render(t, tt.spec, tt.path)
			require.NoError(t, err)

			token := "tok-" + tt.key
			assert.Equal(t, tt.want, solver.task(tt.key))

			for _, name := range append([]string{"cb"}, tt.fields...) {
				assert.Equal(t, token, text(resp, "#"+name), name)
			}

			solved := SolvedFrom(resp)
			require.Len(t, solved, 1)
			assert.Equal(t, Solved{
				Solver: defaultName,
				Task:   solved[0].Task,
				Solution: Solution{
					ID:    "id-" + tt.key,
					Token: token,
				},
			}, solved[0])
		})
	}

	t.Run("OwnStep", func(t *testing.T) {
		t.Parallel()

		resp, err := r.render(t, browser.Steps().Run(ownStep).WaitFor("#solved").Click("#go").WaitFor("#posted"), "/recaptcha")
		require.NoError(t, err)
		assert.Equal(t, "own", text(resp, "#g-recaptcha-response"))
		assert.Equal(t, "own", text(resp, "#cb"))
	})

	t.Run("SolvedItself", func(t *testing.T) {
		t.Parallel()

		resp, err := r.render(t, With(browser.Steps()).Run(Solve).WaitFor("#solved").Click("#go").WaitFor("#posted"), "/turnstile-self")
		require.NoError(t, err)
		assert.Equal(t, "real-ts", text(resp, "#cb"))
		assert.Nil(t, solver.task("ts-self"))
		assert.Empty(t, SolvedFrom(resp))
	})

	t.Run("SolvedItselfMarkup", func(t *testing.T) {
		t.Parallel()

		resp, err := r.render(t, browser.Steps().Run(Solve).Click("#go").WaitFor("#posted"), "/turnstile-self-markup")
		require.NoError(t, err)
		assert.Equal(t, "real-ts", text(resp, "#cf-turnstile-response"))
		assert.Nil(t, solver.task("ts-self-markup"))
		assert.Empty(t, SolvedFrom(resp))
	})

	t.Run("PassedMeanwhile", func(t *testing.T) {
		t.Parallel()

		resp, err := r.render(t, submit, "/turnstile-race")
		require.NoError(t, err)
		assert.Equal(t, "real-race", text(resp, "#cb"))
		assert.Equal(t, "real-race", text(resp, "#cf-turnstile-response"))
		assert.NotNil(t, solver.task("ts-race"))
		assert.Empty(t, SolvedFrom(resp))
	})

	// the page isn't called back again
	t.Run("PassedLate", func(t *testing.T) {
		t.Parallel()

		resp, err := r.render(t, With(browser.Steps()).Run(Solve).WaitFor("#solved").Sleep(500*time.Millisecond).Click("#go").WaitFor("#posted"), "/turnstile-late")
		require.NoError(t, err)
		assert.Equal(t, "tok-ts-late", text(resp, "#cb"))
		require.Len(t, SolvedFrom(resp), 1)
	})

	t.Run("LeftMeanwhile", func(t *testing.T) {
		t.Parallel()

		_, err := r.render(t, browser.Steps().Run(Solve), "/nav-away")
		assert.ErrorContains(t, err, "dropped its turnstile widget")
	})

	// the second Solve waits for the captcha the click brings
	t.Run("TwoSolves", func(t *testing.T) {
		t.Parallel()

		spec := With(browser.Steps()).Run(Solve).WaitFor("#solved").Click("#next").Run(Solve).Click("#go").WaitFor("#posted")
		resp, err := r.render(t, spec, "/two-solves")
		require.NoError(t, err)
		assert.Equal(t, "tok-hc-first", text(resp, "#h-captcha-response"))
		assert.Equal(t, "tok-ts-second", text(resp, "#second"))

		solved := SolvedFrom(resp)
		require.Len(t, solved, 1)
		assert.Equal(t, "tok-ts-second", solved[0].Solution.Token)
	})

	t.Run("NoWith", func(t *testing.T) {
		t.Parallel()

		_, err := r.render(t, browser.Steps().Run(Solve), "/v3-script")
		assert.ErrorContains(t, err, "captcha.With")
		assert.True(t, core.IsPermanent(err))
	})

	// not parallel, so the page loads within its short Timeout while the others wait
	t.Run("Timeout", func(t *testing.T) {
		_, err := r.render(t, browser.Steps().Run(Solve).Timeout(3*time.Second), "/slow")
		assert.ErrorContains(t, err, "raise its Timeout")
		assert.True(t, core.IsPermanent(err))
	})

	t.Run("NoCaptcha", func(t *testing.T) {
		_, err := r.render(t, With(browser.Steps()).Run(Solve).Timeout(2*time.Second), "/plain")
		assert.ErrorContains(t, err, "no captcha on the page")
	})
}

// ownStep is a spider's own step, it answers with a token of its own
func ownStep(ctx context.Context, p *browser.Page) error {
	found, err := FindPage(ctx, p)
	if err != nil {
		return err
	}

	if len(found) != 1 {
		return fmt.Errorf("found %d widgets", len(found))
	}

	return Answer(p, found[0], "own")
}

func text(resp core.IResponseReader, sel string) string {
	return strings.Join(resp.Css(sel).Text(), "")
}

func TestWith(t *testing.T) {
	req := With(browser.Steps()).Render(&core.Request{})
	assert.Contains(t, req.Hints_["browser.spec"], `"init":["captcha"]`)
}
