package tasks

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/tech-engine/goscrapy/captcha"
)

// antiCaptcha is Anti-Captcha's API, anti-captcha.com/apidoc
type antiCaptcha struct{}

type antiCaptchaTurnstile struct {
	Type        string `json:"type"`
	WebsiteURL  string `json:"websiteURL"`
	WebsiteKey  string `json:"websiteKey"`
	Action      string `json:"action,omitzero"`
	CData       string `json:"cData,omitzero"`
	ChlPageData string `json:"chlPageData,omitzero"`
	*proxy
}

type antiCaptchaAmazon struct {
	Type            string `json:"type"`
	WebsiteURL      string `json:"websiteURL"`
	WebsiteKey      string `json:"websiteKey"`
	IV              string `json:"iv"`
	Context         string `json:"context"`
	CaptchaScript   string `json:"captchaScript,omitzero"`
	ChallengeScript string `json:"challengeScript,omitzero"`
	*proxy
}

func (antiCaptcha) Host() string {
	return "api.anti-captcha.com"
}

func (antiCaptcha) Task(t captcha.Task, send bool) (any, error) {
	switch t := t.(type) {
	case captcha.RecaptchaV2:
		p, err := proxyOf(t.Site, send)
		if err != nil {
			return nil, err
		}

		task := recaptcha{
			Type:        "RecaptchaV2Task",
			WebsiteURL:  t.URL,
			WebsiteKey:  t.SiteKey,
			IsInvisible: t.Invisible,
			proxy:       p,
		}

		if t.Enterprise {
			task.Type = "RecaptchaV2EnterpriseTask"
			task.EnterprisePayload = payloadOf(t.S)
			task.APIDomain = t.APIDomain
		} else {
			task.RecaptchaDataSValue = t.S
		}

		// a task with a proxy needs the user agent too
		if p == nil {
			task.Type += "Proxyless"
		} else {
			task.UserAgent = t.UserAgent
		}

		return task, nil

	case captcha.RecaptchaV3:
		score, err := minScore(t.MinScore, 0.3, 0.7, 0.9)
		if err != nil {
			return nil, err
		}

		// v3 takes no proxy
		return recaptcha{
			Type:         "RecaptchaV3TaskProxyless",
			WebsiteURL:   t.URL,
			WebsiteKey:   t.SiteKey,
			IsEnterprise: t.Enterprise,
			PageAction:   t.Action,
			MinScore:     score,
			APIDomain:    t.APIDomain,
		}, nil

	case captcha.Turnstile:
		p, err := proxyOf(t.Site, send)
		if err != nil {
			return nil, err
		}

		task := antiCaptchaTurnstile{
			Type:        "TurnstileTask",
			WebsiteURL:  t.URL,
			WebsiteKey:  t.SiteKey,
			Action:      t.Action,
			CData:       t.CData,
			ChlPageData: t.PageData,
			proxy:       p,
		}

		if p == nil {
			task.Type += "Proxyless"
		}

		return task, nil

	case captcha.Image:
		return imageTask(t), nil

	case captcha.AWSWAF:
		if t.Key == "" || t.IV == "" || t.Context == "" {
			return nil, fmt.Errorf("%w, AWS WAF needs the page's window.gokuProps", captcha.ErrInvalidTask)
		}

		p, err := proxyOf(t.Site, send)
		if err != nil {
			return nil, err
		}

		task := antiCaptchaAmazon{
			Type:            "AmazonTask",
			WebsiteURL:      t.URL,
			WebsiteKey:      t.Key,
			IV:              t.IV,
			Context:         t.Context,
			CaptchaScript:   t.CaptchaScript,
			ChallengeScript: t.ChallengeScript,
			proxy:           p,
		}

		if p == nil {
			task.Type += "Proxyless"
		}

		return task, nil
	}

	return nil, unsupported(t)
}

func (antiCaptcha) Solution(t captcha.Task, raw json.RawMessage) (captcha.Solution, error) {
	if _, ok := t.(captcha.AWSWAF); ok {
		var a struct {
			// the aws-waf-token
			Token     string `json:"token"`
			UserAgent string `json:"userAgent"`
		}

		if err := json.Unmarshal(raw, &a); err != nil {
			return captcha.Solution{}, fmt.Errorf("solution: %w", err)
		}

		return cookies(map[string]string{
			awsWAFToken: a.Token,
		}, a.UserAgent)
	}

	return solution(t, raw)
}

func (antiCaptcha) Err(code string) error {
	switch code {
	case "ERROR_INVALID_KEY_TYPE", "ERROR_VISIBLE_RECAPTCHA":
		return captcha.ErrInvalidTask
	case "ERROR_PROXY_CONNECT_TIMEOUT",
		"ERROR_PROXY_TRANSPARENT",
		"ERROR_PROXY_HAS_NO_IMAGE_SUPPORT",
		"ERROR_PROXY_INCOMPATIBLE_HTTP_VERSION":
		return captcha.ErrProxy
	}

	return nil
}

// as its own Go client waits, its docs don't say
func (antiCaptcha) Poll() (time.Duration, time.Duration) {
	return 5 * time.Second, 5 * time.Second
}

// it takes reports on reCAPTCHA and image answers, a good one counts for v3 and v2 Enterprise only
func (antiCaptcha) Report(t captcha.Task, ok bool) string {
	switch t := t.(type) {
	case captcha.RecaptchaV2:
		if !ok {
			return "reportIncorrectRecaptcha"
		}

		if t.Enterprise {
			return "reportCorrectRecaptcha"
		}

	case captcha.RecaptchaV3:
		if !ok {
			return "reportIncorrectRecaptcha"
		}

		return "reportCorrectRecaptcha"

	case captcha.Image:
		if !ok {
			return "reportIncorrectImageCaptcha"
		}
	}

	return ""
}
