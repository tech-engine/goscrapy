package browser

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/tech-engine/goscrapy/pkg/core"
	httpnative "github.com/tech-engine/goscrapy/pkg/executor_adapters/http_native"
	"github.com/tech-engine/goscrapy/pkg/worker"
)

// Page is the page a script drives. Its methods run at once, within the render's time.
type Page struct {
	ctx    context.Context
	req    *http.Request
	driver PageDriver
	res    *Result
	doc    *Document
	// keeps the context's cookies and the jar in step, nil when the driver can't
	cookies *cookieSync
	// a shared browser's cookies before the page, a pointer, so Page stays comparable
	had *copies
}

// WaitFor waits until sel is visible
func (p *Page) WaitFor(sel string) error {
	return p.driver.WaitVisible(p.ctx, sel)
}

// WaitReady waits until sel is in the DOM, visible or not
func (p *Page) WaitReady(sel string) error {
	return p.driver.WaitReady(p.ctx, sel)
}

// WaitIdle waits until no request is in flight for 500ms
func (p *Page) WaitIdle() error {
	return p.driver.WaitIdle(p.ctx, idleTime)
}

func (p *Page) Sleep(d time.Duration) error {
	select {
	case <-time.After(d):
		return nil
	case <-p.ctx.Done():
		return p.ctx.Err()
	}
}

// Click clicks sel once it's visible
func (p *Page) Click(sel string) error {
	return p.driver.Click(p.ctx, sel)
}

// ClickIfVisible clicks sel only if it's visible now
func (p *Page) ClickIfVisible(sel string) error {
	visible, err := p.driver.Visible(p.ctx, sel)
	if err != nil || !visible {
		return err
	}
	return p.driver.Click(p.ctx, sel)
}

func (p *Page) Type(sel, text string) error {
	return p.driver.Type(p.ctx, sel, text)
}

// Press presses a key, e.g. Enter
func (p *Page) Press(key string) error {
	return p.driver.Press(p.ctx, key)
}

// ScrollDown scrolls to the bottom n times, waiting for the page to go idle in between
func (p *Page) ScrollDown(n int) error {
	for range n {
		if _, err := p.driver.Eval(p.ctx, scrollJS); err != nil {
			return err
		}
		if err := p.WaitIdle(); err != nil {
			return err
		}
	}
	return nil
}

// Screenshot takes a full page PNG, Result.Screenshots keeps it
func (p *Page) Screenshot() error {
	png, err := p.driver.Screenshot(p.ctx)
	if err != nil {
		return err
	}
	p.res.Screenshots = append(p.res.Screenshots, png)
	return nil
}

// Visible reports whether sel is visible now, without waiting
func (p *Page) Visible(sel string) (bool, error) {
	return p.driver.Visible(p.ctx, sel)
}

// Eval runs js and decodes its result into out, a nil out ignores it
func (p *Page) Eval(js string, out any) error {
	raw, err := p.driver.Eval(p.ctx, js)
	if err != nil || out == nil || len(raw) == 0 {
		return err
	}
	return json.Unmarshal(raw, out)
}

// HTML returns the DOM as it is now
func (p *Page) HTML() ([]byte, error) {
	return p.driver.HTML(p.ctx)
}

// Snapshot returns the page as it is now as a response, like the one the render returns,
// so selectors and gosm work on it
func (p *Page) Snapshot() (core.IResponseReader, error) {
	resp, err := p.response(p.req.Context(), false)
	if err != nil {
		return nil, err
	}

	r := worker.NewResponse()
	r.WriteRequest(resp.Request)
	httpnative.HTTPRequestAdapterResponse(r, resp)
	return r, nil
}

// URL returns the page's URL now
func (p *Page) URL() (string, error) {
	return p.driver.URL(p.ctx)
}

// Navigate loads u, the response then has its status and headers
func (p *Page) Navigate(u string) error {
	doc, err := p.driver.Navigate(p.ctx, http.MethodGet, u, nil, nil)
	if err != nil {
		return err
	}
	p.doc = doc
	return nil
}

// Set keeps v in Result.Values under key
func (p *Page) Set(key string, v any) {
	if p.res.Values == nil {
		p.res.Values = make(map[string]any)
	}
	p.res.Values[key] = v
}

func (st step) run(p *Page) error {
	switch st.Do {
	case "wait_for":
		return p.WaitFor(st.Selector)
	case "wait_ready":
		return p.WaitReady(st.Selector)
	case "wait_idle":
		return p.WaitIdle()
	case "sleep":
		return p.Sleep(st.Duration)
	case "click":
		if st.Optional {
			return p.ClickIfVisible(st.Selector)
		}
		return p.Click(st.Selector)
	case "type":
		return p.Type(st.Selector, st.Text)
	case "press":
		return p.Press(st.Text)
	case "scroll_down":
		return p.ScrollDown(st.Times)
	case "eval":
		return p.Eval(st.Text, nil)
	case "screenshot":
		return p.Screenshot()
	case "run":
		if fn, ok := scripts.Load(st.Script); ok {
			return fn.(Script)(p.ctx, p)
		}
	}
	return fmt.Errorf("%w step %q", ErrUnsupported, st.Do)
}
