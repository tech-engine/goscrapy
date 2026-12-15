package captcha_solving

import (
	"context"
	"time"

	"github.com/tech-engine/goscrapy/browser"
	"github.com/tech-engine/goscrapy/captcha"
	"github.com/tech-engine/goscrapy/pkg/core"
)

// Turnstile on a login form, with the demo's own credentials. A real browser often passes Turnstile
// by itself, then Solve leaves it and nothing is paid for
var turnstilePage = browser.Steps().
	Type("#email", "admin@example.com").
	Type("#password", "password").
	Run(captcha.Solve).
	Click("#submit-button").
	WaitIdle().
	Timeout(2 * time.Minute)

func (s *Spider) turnstile(ctx context.Context) {
	req := s.Request(ctx).Url("https://www.scrapingcourse.com/login/cf-turnstile")
	s.Parse(turnstilePage.Render(req), s.parseTurnstile)
}

func (s *Spider) parseTurnstile(ctx context.Context, resp core.IResponseReader) {
	// a render's request holds the page's final url, a login lands on the dashboard
	s.reported(ctx, resp, resp.Request().URL.Path == "/dashboard")
}
