package captcha_solving

import (
	"context"
	"time"

	"github.com/tech-engine/goscrapy/browser"
	"github.com/tech-engine/goscrapy/captcha"
	"github.com/tech-engine/goscrapy/pkg/core"
)

// the checkbox is in the page's markup, so Solve finds it without captcha.With. The form is then
// sent and the demo says whether it took the token. A solve can take a minute, more than the
// default 45s
var demoPage = browser.Steps().
	Run(captcha.Solve).
	Click("#recaptcha-demo-submit").
	WaitFor(".recaptcha-success, .recaptcha-error-message").
	Timeout(2 * time.Minute)

// open is auto-called by goscrapy during engine startup
func (s *Spider) Open(ctx context.Context) {
	req := s.Request(ctx).Url("https://www.google.com/recaptcha/api2/demo")
	s.Parse(demoPage.Render(req), s.parse)
}

// can be called when spider is about to close
func (s *Spider) Close(ctx context.Context) {
}

func (s *Spider) parse(ctx context.Context, resp core.IResponseReader) {
	s.Logger().Infof("GET: %d %s", resp.StatusCode(), resp.Request().URL)

	passed := resp.Css(".recaptcha-success").Get() != nil

	if err := captcha.Report(ctx, resp, passed); err != nil {
		s.Logger().Errorf("report: %v", err)
	}

	for _, solved := range captcha.SolvedFrom(resp) {
		s.Yield(&Record{
			Captcha: solved.Task.Kind(),
			Passed:  passed,
		})
	}
}
