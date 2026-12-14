// Package browser renders pages in a browser for goscrapy, as a downloader.
//
// Import a driver, bind it to a name and render requests with a Spec:
//
//	import _ "github.com/tech-engine/goscrapy/browser/cdp"
//
//	DOWNLOADER_BROWSER=cdp://local
//
//	var quotesPage = browser.Steps().WaitFor(".quote").ScrollDown(3)
//
//	s.Parse(quotesPage.Render(req), s.parse)
//
// Selectors and gosm work on the rendered HTML, screenshots and captured responses come from ResultFrom.
package browser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/tech-engine/goscrapy/pkg/core"
)

// the hint the spec travels in
const specHint = "browser.spec"

// Render sends requests to it, unless req.Downloader picks another one
const defaultDownloader = "browser"

// waited for by WaitIdle and between scrolls
const idleTime = 500 * time.Millisecond

const scrollJS = "window.scrollTo(0, document.documentElement.scrollHeight)"

var blockTypes = []string{"image", "media", "font", "stylesheet"}

var ErrUnsupported = errors.New("browser: unsupported")

// Script is Go code that drives the page as a step, see Spec.Run
type Script func(ctx context.Context, p *Page) error

// scripts by name, a spec only carries the name
var scripts sync.Map

// a closure is named after the func it's in, e.g. pkg.f.func1, so two of them can share a name
var closureName = regexp.MustCompile(`\.func\d+(\.\d+)*$`)

// InitScript is js that runs in every document of a render before the document's own, see Spec.InitScript
type InitScript struct {
	name string
}

// init scripts by name, a spec only carries the name
var initScripts sync.Map

// NewInitScript registers js under name. The spec carries the name and the node that renders looks
// it up, so it must be registered on every node, e.g. as a package var. A name is registered once.
func NewInitScript(name, js string) InitScript {
	if name == "" || js == "" {
		panic("browser: NewInitScript needs a name and js")
	}

	if _, dup := initScripts.LoadOrStore(name, js); dup {
		panic("browser: NewInitScript called twice for " + name)
	}
	return InitScript{name: name}
}

// Spec is what a render does once the page has loaded. Every method returns a copy,
// so a Spec can be declared once, shared and extended.
type Spec struct {
	spec spec
}

type spec struct {
	V        int           `json:"v"`
	Init     []string      `json:"init,omitempty"`
	Steps    []step        `json:"steps,omitempty"`
	Capture  []string      `json:"capture,omitempty"`
	Block    []string      `json:"block,omitempty"`
	BlockURL []string      `json:"block_url,omitempty"`
	Timeout  time.Duration `json:"timeout,omitempty"`
}

type step struct {
	Do       string        `json:"do"`
	Selector string        `json:"sel,omitempty"`
	Text     string        `json:"text,omitempty"`
	Times    int           `json:"times,omitempty"`
	Duration time.Duration `json:"dur,omitempty"`
	Optional bool          `json:"optional,omitempty"`
	Script   string        `json:"script,omitempty"`
}

// Steps starts a Spec, its steps run in order once the page has loaded
func Steps() Spec {
	return Spec{}
}

func (s Spec) then(st step) Spec {
	// clipped, so specs extended from the same one don't share steps
	s.spec.Steps = append(slices.Clip(s.spec.Steps), st)
	return s
}

// WaitFor waits until sel is visible
func (s Spec) WaitFor(sel string) Spec {
	return s.then(step{Do: "wait_for", Selector: sel})
}

// WaitReady waits until sel is in the DOM, visible or not
func (s Spec) WaitReady(sel string) Spec {
	return s.then(step{Do: "wait_ready", Selector: sel})
}

// WaitIdle waits until no request is in flight for 500ms
func (s Spec) WaitIdle() Spec {
	return s.then(step{Do: "wait_idle"})
}

func (s Spec) Sleep(d time.Duration) Spec {
	return s.then(step{Do: "sleep", Duration: d})
}

// Click clicks sel once it's visible
func (s Spec) Click(sel string) Spec {
	return s.then(step{Do: "click", Selector: sel})
}

// ClickIfVisible clicks sel only if it's visible at that point, e.g. a cookie banner
func (s Spec) ClickIfVisible(sel string) Spec {
	return s.then(step{Do: "click", Selector: sel, Optional: true})
}

func (s Spec) Type(sel, text string) Spec {
	return s.then(step{Do: "type", Selector: sel, Text: text})
}

// Press presses a key, e.g. Enter
func (s Spec) Press(key string) Spec {
	return s.then(step{Do: "press", Text: key})
}

// ScrollDown scrolls to the bottom n times, waiting for the page to go idle in between
func (s Spec) ScrollDown(n int) Spec {
	return s.then(step{Do: "scroll_down", Times: n})
}

// Eval runs js in the page, its result is ignored
func (s Spec) Eval(js string) Spec {
	return s.then(step{Do: "eval", Text: js})
}

// Screenshot takes a full page PNG at that point, Result.Screenshots keeps them in order
func (s Spec) Screenshot() Spec {
	return s.then(step{Do: "screenshot"})
}

// Run runs fn at that point. The spec carries fn's name and the node that renders looks it up,
// so fn must be a named func or a method, and the spec built on every node, e.g. as a package var
// or in the spider's New. Its errors are retried unless wrapped with core.Permanent.
func (s Spec) Run(fn Script) Spec {
	name := runtime.FuncForPC(reflect.ValueOf(fn).Pointer()).Name()
	if name == "" || closureName.MatchString(name) {
		panic(fmt.Sprintf("browser: Run needs a named func or method, not %q", name))
	}

	scripts.Store(name, fn)
	return s.then(step{Do: "run", Script: name})
}

// InitScript runs is in every document the render loads, before the document's own scripts.
// It covers the whole render, wherever it is in the chain.
func (s Spec) InitScript(is InitScript) Spec {
	if is.name == "" {
		panic("browser: InitScript needs a script from NewInitScript")
	}

	if !slices.Contains(s.spec.Init, is.name) {
		s.spec.Init = append(slices.Clip(s.spec.Init), is.name)
	}
	return s
}

// Capture keeps the responses whose URL matches a glob, see Match.
// It covers the whole render, wherever it is in the chain.
func (s Spec) Capture(globs ...string) Spec {
	s.spec.Capture = append(slices.Clip(s.spec.Capture), globs...)
	return s
}

// Block stops the page from loading image, media, font or stylesheet resources, for the whole render
func (s Spec) Block(types ...string) Spec {
	s.spec.Block = append(slices.Clip(s.spec.Block), types...)
	return s
}

// BlockURL fails the page's requests whose URL matches a glob, see Match, for the whole render
func (s Spec) BlockURL(globs ...string) Spec {
	s.spec.BlockURL = append(slices.Clip(s.spec.BlockURL), globs...)
	return s
}

// Timeout limits the whole render, it overrides the pool's page_timeout
func (s Spec) Timeout(d time.Duration) Spec {
	s.spec.Timeout = d
	return s
}

// Render sends req to the downloader named browser with the steps, req.Downloader picks another one
func (s Spec) Render(req *core.Request) *core.Request {
	s.spec.V = 1
	// it can't fail, the spec only holds strings and numbers
	b, _ := json.Marshal(s.spec)
	req.Hint(specHint, string(b))

	if req.Downloader_ == "" {
		req.Downloader(defaultDownloader)
	}
	return req
}

// Render renders req with no steps
func Render(req *core.Request) *core.Request {
	return Steps().Render(req)
}

// specFrom reads the spec from the request's hints, without one the page is rendered with no steps
func specFrom(ctx context.Context) (spec, error) {
	hints, _ := core.ExtractCtxValue(ctx, "GOSHints").(map[string]string)
	raw, ok := hints[specHint]
	if !ok {
		return spec{V: 1}, nil
	}

	// unknown fields fail too, a spec from a newer version mustn't render as something else
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()

	var s spec
	if err := dec.Decode(&s); err != nil {
		return s, fmt.Errorf("%w spec: %w", ErrUnsupported, err)
	}
	return s, s.validate()
}

func (s *spec) validate() error {
	if s.V != 1 {
		return fmt.Errorf("%w spec version %d", ErrUnsupported, s.V)
	}

	for _, st := range s.Steps {
		ok := true
		switch st.Do {
		case "wait_for", "wait_ready", "click", "type":
			ok = st.Selector != ""
		case "press", "eval":
			ok = st.Text != ""
		case "scroll_down":
			ok = st.Times > 0
		case "sleep":
			ok = st.Duration > 0
		case "run":
			ok = st.Script != ""
			if _, known := scripts.Load(st.Script); ok && !known {
				return fmt.Errorf("browser: unknown script %s, build its spec on every node, e.g. as a package var or in New", st.Script)
			}
		case "wait_idle", "screenshot":
		default:
			return fmt.Errorf("%w step %q", ErrUnsupported, st.Do)
		}

		if !ok {
			return fmt.Errorf("browser: step %s is missing its argument", st.Do)
		}
	}

	for _, name := range s.Init {
		if _, ok := initScripts.Load(name); !ok {
			return fmt.Errorf("browser: unknown init script %s, register it on every node, e.g. as a package var", name)
		}
	}

	// a driver may take an empty pattern as one that matches everything
	if slices.Contains(s.BlockURL, "") {
		return errors.New("browser: empty block_url glob")
	}

	if s.Timeout < 0 {
		return fmt.Errorf("browser: negative timeout %s", s.Timeout)
	}
	return nil
}

func checkBlock(types []string) error {
	for _, t := range types {
		if !slices.Contains(blockTypes, t) {
			return fmt.Errorf("%w block type %q", ErrUnsupported, t)
		}
	}
	return nil
}

// Match reports whether s matches glob, where * matches any run of characters, / included,
// and nothing else is special. Capture and BlockURL match URLs with it.
func Match(glob, s string) bool {
	parts := strings.Split(glob, "*")
	if len(parts) == 1 {
		return glob == s
	}

	if !strings.HasPrefix(s, parts[0]) {
		return false
	}
	s = s[len(parts[0]):]

	last := parts[len(parts)-1]
	for _, part := range parts[1 : len(parts)-1] {
		i := strings.Index(s, part)
		if i < 0 {
			return false
		}
		s = s[i+len(part):]
	}
	return strings.HasSuffix(s, last)
}

// Result is what a render kept besides the HTML
type Result struct {
	// PNG, in the order of the Screenshot steps
	Screenshots [][]byte
	// responses kept by Capture
	Captured []Captured
	// set by scripts with Page.Set
	Values map[string]any
}

// Captured is a response the page received
type Captured struct {
	URL    string
	Status int
	Header http.Header
	Body   []byte
}

type resultKey struct{}

// ResultFrom returns what the render kept, ok is false for a response that wasn't rendered
func ResultFrom(resp core.IResponseReader) (*Result, bool) {
	return resultOf(resp.Request())
}

// Rendered reports whether resp is a render's, e.g. for a middleware that leaves renders alone
func Rendered(resp *http.Response) bool {
	_, ok := resultOf(resp.Request)
	return ok
}

func resultOf(req *http.Request) (*Result, bool) {
	if req == nil {
		return nil, false
	}

	r, ok := req.Context().Value(resultKey{}).(*Result)
	return r, ok
}
