package captcha

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/tech-engine/goscrapy/browser"
	"github.com/tech-engine/goscrapy/pkg/core"
)

// how often Solve checks the page for a captcha
const pollEvery = 250 * time.Millisecond

// the Result.Values key Solve keeps its solutions under, see SolvedFrom
const valuesKey = "captcha"

//go:embed hooks.js
var hooksJS string

var hooks = browser.NewInitScript("captcha", hooksJS)

//go:embed page.js
var pageJS string

// With hooks the captcha widgets' js api in the renders of spec, so Solve also finds the captchas a
// page sets up in its own js. The page then waits for Solve to give each token it asks for, so
// Solve goes after the step that makes it ask. Without With Solve finds the captchas in the page's
// markup only, the spider can answer the rest in a step of its own.
func With(spec browser.Spec) browser.Spec {
	return spec.InitScript(hooks)
}

// Solve waits for a captcha on the page, gets its token from the solver named solver and gives it
// to the page the way the page takes it. A widget that passes by itself is left as it is. The
// spec's Timeout needs to leave time for the solver.
func Solve(ctx context.Context, p *browser.Page) error {
	return SolveWith(ctx, p, defaultName)
}

// SolveWith is Solve with the solver named name, for a Run func of the spider's own
func SolveWith(ctx context.Context, p *browser.Page, name string) error {
	s, err := Get(name)
	if err != nil {
		return core.Permanent(err)
	}

	widgets, err := wait(ctx, p)
	if err != nil {
		return err
	}

	solved := make([]Solved, len(widgets))
	errs := make([]error, len(widgets))
	var wg sync.WaitGroup

	for i, w := range widgets {
		wg.Go(func() {
			solved[i], errs[i] = solve(ctx, s, name, w.Task)
		})
	}
	wg.Wait()

	if err := errors.Join(errs...); err != nil {
		return err
	}

	var given []Solved
	for i, w := range widgets {
		ok, err := answer(p, w, solved[i].Solution.Token)
		if err != nil {
			return err
		}

		if ok {
			given = append(given, solved[i])
		}
	}

	p.Set(valuesKey, given)

	return nil
}

// FindPage finds the captchas on the page waiting for a token, and the ones it set up in its own js
// when the spec has With
func FindPage(ctx context.Context, p *browser.Page) ([]Widget, error) {
	found, _, err := findPage(ctx, p)
	return found, err
}

// what findPage saw besides the captchas to solve
type pageState struct {
	// the spec has With
	hooked bool
	// the widgets that passed by themselves
	solved int
	// the widgets their script didn't render yet
	loading []Widget
	// Find's widgets as page.js takes them
	args []byte
}

// a captcha the page set up in its js, as the hooks list it
type hooked struct {
	ID      int
	Kind    string
	Data    params
	Element string
	Status  string
}

func findPage(ctx context.Context, p *browser.Page) ([]Widget, pageState, error) {
	var st pageState

	var page struct {
		URL string
		UA  string
		Doc float64
	}
	if err := p.Eval("({url: location.href, ua: navigator.userAgent, doc: performance.timeOrigin})", &page); err != nil {
		return nil, st, err
	}

	site := Site{
		URL:       page.URL,
		UserAgent: page.UA,
	}
	site.Proxy, _ = core.ExtractCtxValue(ctx, "GOSProxy").(string)

	snap, err := p.Snapshot()
	if err != nil {
		return nil, st, err
	}

	rc := recaptchaScripts(snap.Css("script[src]").Attr("src"))
	markup := find(snap, site, rc)

	args := make([][]any, 0, len(markup))
	for _, w := range markup {
		args = append(args, []any{
			w.Element,
			w.Fields,
			vendor(w.Task),
		})
	}

	// they're strings, it can't fail
	st.args, _ = json.Marshal(args)

	var state struct {
		Doc     float64
		Scripts []string
		Widgets []string
		Hooked  *[]hooked
	}
	if err := p.Eval(fmt.Sprintf("(%s).state(%s)", pageJS, st.args), &state); err != nil {
		return nil, st, err
	}

	// the page left or added a reCAPTCHA script meanwhile, the next check sees it
	if state.Doc != page.Doc || recaptchaScripts(state.Scripts) != rc {
		return nil, pageState{}, nil
	}

	var found []Widget

	// the hooks know a widget better than its markup
	twins := make(map[string]bool)
	if state.Hooked != nil {
		st.hooked = true

		for _, h := range *state.Hooked {
			twins[h.Element] = true

			switch h.Status {
			case "solved":
				st.solved++
				continue
			case "done":
				continue
			}

			if h.Data.SiteKey == "" {
				continue
			}

			w := Widget{
				Task:    newTask(h.Kind, site, h.Data, rc.domain),
				Element: h.Element,
				doc:     page.Doc,
				hook:    h.ID,
			}

			if h.Element != "" {
				w.Fields = fieldsOf(h.Kind, h.Data)
			}

			found = append(found, w)
		}
	}

	for i, w := range markup {
		if twins[w.Element] || i >= len(state.Widgets) {
			continue
		}

		w.doc = page.Doc

		switch state.Widgets[i] {
		case "solved":
			st.solved++
		case "loading":
			st.loading = append(st.loading, w)
		case "":
			found = append(found, w)
		}
	}

	return found, st, nil
}

// vendor is the widget script t's captcha comes from
func vendor(t Task) string {
	switch t.(type) {
	case RecaptchaV2, RecaptchaV3:
		return "recaptcha"
	case Hcaptcha:
		return "hcaptcha"
	case Turnstile:
		return "turnstile"
	}

	return ""
}

// wait checks the page until it has a captcha to answer, or the render runs out of time
func wait(ctx context.Context, p *browser.Page) ([]Widget, error) {
	var found, loading []Widget
	for {
		now, st, err := findPage(ctx, p)
		if err != nil {
			if ctx.Err() != nil {
				return nil, outOfTime(found, loading, ctx.Err())
			}

			return nil, err
		}

		found, loading = now, st.loading

		answerable := slices.DeleteFunc(slices.Clone(found), func(w Widget) bool {
			return !w.answerable()
		})
		if len(answerable) > 0 {
			return answerable, nil
		}

		if len(loading) == 0 {
			// it won't change without the hooks
			if len(found) > 0 && !st.hooked {
				return nil, core.Permanent(fmt.Errorf("captcha: the page takes its %s token in its js, build the spec with captcha.With or answer it in a step of your own", found[0].Task.Kind()))
			}

			// the page passed them all itself, a later Solve on it waits for new ones
			if len(found) == 0 && st.solved > 0 {
				return nil, p.Eval(fmt.Sprintf("(%s).mark(%s)", pageJS, st.args), nil)
			}
		}

		if err := p.Sleep(pollEvery); err != nil {
			return nil, outOfTime(found, loading, err)
		}
	}
}

// outOfTime says what the page had when the render ran out of time
func outOfTime(found, loading []Widget, err error) error {
	if len(found) > 0 {
		return fmt.Errorf("captcha: the page didn't ask for its %s token: %w", found[0].Task.Kind(), err)
	}

	if len(loading) > 0 {
		return fmt.Errorf("captcha: the page didn't render its %s widget: %w", loading[0].Task.Kind(), err)
	}

	return fmt.Errorf("captcha: no captcha on the page: %w", err)
}

// answerable says Answer has somewhere to give the token
func (w Widget) answerable() bool {
	return w.hook != 0 || len(w.Fields) > 0 || w.Callback != ""
}

// Answer gives the page token for w the way the page takes it, in its fields, its callback or the
// js that asked for it, for a step of the spider's own. A widget that passed by itself meanwhile
// keeps its own token.
func Answer(p *browser.Page, w Widget, token string) error {
	_, err := answer(p, w, token)
	return err
}

// answer is Answer, it says whether the page took the token
func answer(p *browser.Page, w Widget, token string) (bool, error) {
	if !w.answerable() {
		return false, core.Permanent(fmt.Errorf("captcha: the page takes its %s token in its js, build the spec with captcha.With", w.Task.Kind()))
	}

	// they're strings and numbers, it can't fail
	args, _ := json.Marshal([]any{w.doc, w.Element, w.Fields, w.Callback, w.hook, token})

	var did string
	if err := p.Eval(fmt.Sprintf("(%s).answer(...%s)", pageJS, args), &did); err != nil {
		return false, fmt.Errorf("captcha: answer: %w", err)
	}

	switch did {
	case "given":
		return true, nil
	case "solved":
		return false, nil
	case "gone":
		return false, fmt.Errorf("captcha: the page dropped its %s widget before its token came", w.Task.Kind())
	}

	return false, fmt.Errorf("captcha: the page has no %s widget to give the token to", w.Task.Kind())
}

func solve(ctx context.Context, s Solver, name string, t Task) (Solved, error) {
	sol, err := s.Solve(ctx, t)
	if err != nil {
		// a retry would run out of time the same way
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return Solved{}, core.Permanent(fmt.Errorf("captcha: the render ran out of time solving %s, raise its Timeout: %w", t.Kind(), err))
		}

		return Solved{}, fmt.Errorf("%s: %w", t.Kind(), err)
	}

	return Solved{
		Solver:   name,
		Task:     t,
		Solution: sol,
	}, nil
}

// Solved is a captcha Solve answered
type Solved struct {
	// the name of the solver that solved it
	Solver   string
	Task     Task
	Solution Solution
}

// SolvedFrom returns what the render's last Solve answered
func SolvedFrom(resp core.IResponseReader) []Solved {
	res, ok := browser.ResultFrom(resp)
	if !ok {
		return nil
	}

	solved, _ := res.Values[valuesKey].([]Solved)

	return solved
}

// Report tells the solvers whether the answers of the render's last Solve worked, e.g. once
// the callback sees the page behind the captcha. Solvers that take no reports are left out.
func Report(ctx context.Context, resp core.IResponseReader, ok bool) error {
	var errs []error
	for _, s := range SolvedFrom(resp) {
		solver, err := Get(s.Solver)
		if err != nil {
			errs = append(errs, err)
			continue
		}

		r, reports := solver.(Reporter)
		if !reports {
			continue
		}

		if err := r.Report(ctx, s.Task, s.Solution, ok); err != nil && !errors.Is(err, ErrUnsupported) {
			errs = append(errs, err)
		}
	}

	return errors.Join(errs...)
}
