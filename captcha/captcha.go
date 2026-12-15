// Package captcha solves captchas for goscrapy with any solver service.
//
// Import a driver and point CAPTCHA_SOLVER at your solver service:
//
//	import _ "github.com/tech-engine/goscrapy/captcha/tasks"
//
//	CAPTCHA_SOLVER=capsolver://?key=XXX
//
// Find reads a page's captchas from the markup their vendors document. In plain HTTP the spider
// solves one and posts the token in its field:
//
//	w := captcha.Find(resp)[0]
//	s, err := captcha.Get("solver")
//	sol, err := s.Solve(ctx, w.Task)
//	form.Set(w.Fields[0], sol.Token)
//
// In a render Solve does it all, With also hooks the captchas a page sets up in its own js:
//
//	var loginPage = captcha.With(browser.Steps()).Type("#user", "me").Run(captcha.Solve).Click("#login")
//
// Clearance is a middleware that passes Cloudflare and AWS WAF challenges in plain HTTP, add it first:
//
//	var MIDDLEWARES = []middlewaremanager.Middleware{
//		captcha.Clearance(),
//		middlewares.Retry(),
//	}
package captcha

import (
	"context"
	"errors"
	"net/http"
)

// Errors a solver returns, wrapped with the service's own message. The first five are permanent,
// a retry won't fix them so the request isn't retried.
var (
	// the solver doesn't take this task
	ErrUnsupported = errors.New("captcha: unsupported")
	ErrBadKey      = errors.New("captcha: bad key")
	ErrNoBalance   = errors.New("captcha: no balance")
	// the service refused the task, e.g. for a wrong site key
	ErrInvalidTask = errors.New("captcha: invalid task")
	// the service can't use the page's proxy, e.g. it refused the connection, a retry sends the same one
	ErrProxy      = errors.New("captcha: proxy")
	ErrUnsolvable = errors.New("captcha: unsolvable")
	// the service has no free worker right now
	ErrBusy = errors.New("captcha: busy")
)

// Task is a captcha to solve, e.g. Turnstile
type Task interface {
	// Kind names the captcha in errors, e.g. turnstile
	Kind() string
}

// Site is the page a captcha is on
type Site struct {
	URL       string
	UserAgent string
	// the page's proxy, sent to the service only when the solver's DSN asks for it
	Proxy string
}

// RecaptchaV2 is reCAPTCHA's checkbox, or its invisible widget
type RecaptchaV2 struct {
	Site
	SiteKey    string
	Invisible  bool
	Enterprise bool
	// the data-s value some of Google's own pages have
	S string
	// the host the page loads reCAPTCHA from, empty for www.google.com
	APIDomain string
}

// RecaptchaV3 is reCAPTCHA v3, the page asks it for a token for an action and the user sees nothing
type RecaptchaV3 struct {
	Site
	SiteKey string
	Action  string
	// the lowest score to accept, 0 leaves it to the service
	MinScore   float64
	Enterprise bool
	// the host the page loads reCAPTCHA from, empty for www.google.com
	APIDomain string
}

// Turnstile is Cloudflare's captcha widget
type Turnstile struct {
	Site
	SiteKey string
	Action  string
	CData   string
	// chlPageData, from a Cloudflare challenge page
	PageData string
}

// Hcaptcha is hCaptcha's checkbox, or its invisible widget
type Hcaptcha struct {
	Site
	SiteKey   string
	Invisible bool
}

// Image is an image captcha, the solver reads its text
type Image struct {
	Body []byte
}

// CloudflareChallenge is a Cloudflare challenge page, solved for a cf_clearance cookie. The cookie
// only works from the IP it was solved from, so it's always solved through the page's proxy.
type CloudflareChallenge struct {
	Site
	// the page's html, some services need it
	HTML []byte
}

// AWSWAF is an AWS WAF challenge or captcha, solved for an aws-waf-token cookie
type AWSWAF struct {
	Site
	// from the page's window.gokuProps
	Key     string
	IV      string
	Context string
	// the URLs of the page's challenge.js and captcha.js
	ChallengeScript string
	CaptchaScript   string
}

func (RecaptchaV2) Kind() string {
	return "recaptcha_v2"
}

func (RecaptchaV3) Kind() string {
	return "recaptcha_v3"
}

func (Turnstile) Kind() string {
	return "turnstile"
}

func (Hcaptcha) Kind() string {
	return "hcaptcha"
}

func (Image) Kind() string {
	return "image"
}

func (CloudflareChallenge) Kind() string {
	return "cloudflare_challenge"
}

func (AWSWAF) Kind() string {
	return "aws_waf"
}

// Solution is what a solver answered
type Solution struct {
	// the service's id for the task, Report sends it back
	ID string
	// the token for reCAPTCHA, hCaptcha or Turnstile
	Token string
	// the text read from an Image
	Text string
	// the user agent the service solved with, if it says
	UserAgent string
	// the cookies that pass a challenge, e.g. cf_clearance
	Cookies []*http.Cookie
	// the answer to a task of another kind, e.g. a third party's
	Answer any
}

// Solver solves tasks with a service, a driver makes one available with Register
type Solver interface {
	// Solve returns ErrUnsupported for a task it doesn't know, and wraps the service's
	// errors with the ones above
	Solve(ctx context.Context, t Task) (Solution, error)
}

// Reporter is a Solver that can tell its service whether its answer to t worked
type Reporter interface {
	Report(ctx context.Context, t Task, s Solution, ok bool) error
}
