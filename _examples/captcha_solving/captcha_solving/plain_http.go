package captcha_solving

import (
	"context"
	"net/http"
	"net/url"

	"github.com/tech-engine/goscrapy/captcha"
	"github.com/tech-engine/goscrapy/pkg/core"
)

// the recaptcha-v2 demo without a browser. Find reads the widget from the markup, the solver
// answers its task and the token is posted in the field the widget names. A callback that solves
// holds one of the engine's result handlers, ENGINE_RESULT_HANDLERS, until the token comes
func (s *Spider) plainHTTP(ctx context.Context) {
	req := s.Request(ctx).Url(recaptchaDemo)
	s.Parse(req, s.solveForm)
}

func (s *Spider) solveForm(ctx context.Context, resp core.IResponseReader) {
	widgets := captcha.Find(resp)
	if len(widgets) == 0 || len(widgets[0].Fields) == 0 {
		s.Logger().Errorf("plain-http: no captcha with a form field on the page")
		return
	}

	solved, err := solve(ctx, widgets[0].Task)
	if err != nil {
		s.Logger().Errorf("plain-http: %v", err)
		return
	}

	// the demo's other fields are disabled, so the token is all its form posts
	form := url.Values{}
	form.Set(widgets[0].Fields[0], solved.Solution.Token)

	req := s.Request(ctx).
		Url(recaptchaDemo).
		Method(http.MethodPost).
		SetHeader("Content-Type", "application/x-www-form-urlencoded").
		Body(form.Encode()).
		Meta("solved", solved)

	s.Parse(req, s.parseForm)
}

func (s *Spider) parseForm(ctx context.Context, resp core.IResponseReader) {
	solved, ok := resp.Meta("solved")
	if !ok {
		return
	}

	s.reportedPlain(ctx, solved.(captcha.Solved), resp.Css(".recaptcha-success").Get() != nil)
}
