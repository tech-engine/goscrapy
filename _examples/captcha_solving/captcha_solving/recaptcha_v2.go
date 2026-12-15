package captcha_solving

import (
	"context"
	"time"

	"github.com/tech-engine/goscrapy/browser"
	"github.com/tech-engine/goscrapy/captcha"
	"github.com/tech-engine/goscrapy/pkg/core"
)

// Google's reCAPTCHA demo, its form posts the token back to the page
const recaptchaDemo = "https://www.google.com/recaptcha/api2/demo"

// the checkbox is in the page's markup, so Solve finds it without captcha.With. The form is then
// sent and the demo says whether it took the token. A solve can take a minute, more than the
// default 45s
var recaptchaV2Page = browser.Steps().
	Run(captcha.Solve).
	Click("#recaptcha-demo-submit").
	WaitFor(".recaptcha-success, .recaptcha-error-message").
	Timeout(2 * time.Minute)

func (s *Spider) recaptchaV2(ctx context.Context) {
	req := s.Request(ctx).Url(recaptchaDemo)
	s.Parse(recaptchaV2Page.Render(req), s.parseRecaptchaV2)
}

func (s *Spider) parseRecaptchaV2(ctx context.Context, resp core.IResponseReader) {
	s.reported(ctx, resp, resp.Css(".recaptcha-success").Get() != nil)
}
