package captcha_solving

import (
	"context"
	"errors"
	"maps"
	"slices"

	"github.com/tech-engine/goscrapy/captcha"
	"github.com/tech-engine/goscrapy/pkg/core"
)

// the ways to solve a captcha, each in a file of its own
var scenarios = map[string]func(*Spider, context.Context){
	"recaptcha-v2": (*Spider).recaptchaV2,
	"recaptcha-v3": (*Spider).recaptchaV3,
	"turnstile":    (*Spider).turnstile,
	"plain-http":   (*Spider).plainHTTP,
	"image":        (*Spider).image,
	"cloudflare":   (*Spider).cloudflare,
}

// Scenarios are the names main takes
func Scenarios() []string {
	return slices.Sorted(maps.Keys(scenarios))
}

// open is auto-called by goscrapy during engine startup
func (s *Spider) Open(ctx context.Context) {
	scenarios[s.scenario](s, ctx)
}

// can be called when spider is about to close
func (s *Spider) Close(ctx context.Context) {
}

// reported tells the solvers whether the render's answers worked, once the page behind the
// captcha says so
func (s *Spider) reported(ctx context.Context, resp core.IResponseReader, passed bool) {
	if err := captcha.Report(ctx, resp, passed); err != nil {
		s.Logger().Errorf("report: %v", err)
	}

	solved := captcha.SolvedFrom(resp)
	if len(solved) == 0 {
		s.Logger().Infof("%s: the captcha passed by itself, nothing was solved", s.scenario)
	}

	for _, sol := range solved {
		s.keep(sol.Task.Kind(), passed)
	}
}

// solve solves t with the solver named solver, for a page that isn't rendered
func solve(ctx context.Context, t captcha.Task) (captcha.Solved, error) {
	solver, err := captcha.Get("solver")
	if err != nil {
		return captcha.Solved{}, err
	}

	sol, err := solver.Solve(ctx, t)
	if err != nil {
		return captcha.Solved{}, err
	}

	return captcha.Solved{
		Solver:   "solver",
		Task:     t,
		Solution: sol,
	}, nil
}

// reportedPlain is reported for a solve of the spider's own, captcha.Report reads renders only
func (s *Spider) reportedPlain(ctx context.Context, solved captcha.Solved, passed bool) {
	solver, err := captcha.Get(solved.Solver)
	if err != nil {
		s.Logger().Errorf("report: %v", err)
		return
	}

	// a service that takes no reports answers ErrUnsupported
	if r, ok := solver.(captcha.Reporter); ok {
		err := r.Report(ctx, solved.Task, solved.Solution, passed)
		if err != nil && !errors.Is(err, captcha.ErrUnsupported) {
			s.Logger().Errorf("report: %v", err)
		}
	}

	s.keep(solved.Task.Kind(), passed)
}

func (s *Spider) keep(kind string, passed bool) {
	s.Logger().Infof("%s: %s passed %v", s.scenario, kind, passed)

	s.Yield(&Record{
		Scenario: s.scenario,
		Captcha:  kind,
		Passed:   passed,
	})
}
