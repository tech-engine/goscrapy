package captcha_solving

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/tech-engine/goscrapy/browser"
	"github.com/tech-engine/goscrapy/captcha"
	"github.com/tech-engine/goscrapy/pkg/core"
)

// reCAPTCHA v3 has no widget in the markup, the page asks for a token in its own js. captcha.With
// hooks that js, so the page waits for Solve to answer it. The demo then shows its backend's
// verdict
var recaptchaV3Page = captcha.With(browser.Steps()).
	Run(captcha.Solve).
	WaitFor(".step3:not(.hidden)").
	Timeout(2 * time.Minute)

func (s *Spider) recaptchaV3(ctx context.Context) {
	req := s.Request(ctx).Url("https://recaptcha-demo.appspot.com/recaptcha-v3-request-scores.php")
	s.Parse(recaptchaV3Page.Render(req), s.parseRecaptchaV3)
}

func (s *Spider) parseRecaptchaV3(ctx context.Context, resp core.IResponseReader) {
	// what the demo's backend got from Google, e.g. {"success": true, "score": 0.9}
	var verdict struct {
		Success bool    `json:"success"`
		Score   float64 `json:"score"`
	}

	text := strings.Join(resp.Css(".response").Text(), "")
	if err := json.Unmarshal([]byte(text), &verdict); err != nil {
		s.Logger().Errorf("verdict: %v", err)
	}

	s.Logger().Infof("recaptcha-v3: score %v", verdict.Score)
	s.reported(ctx, resp, verdict.Success)
}
