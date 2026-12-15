package tasks

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"time"

	"github.com/tech-engine/goscrapy/captcha"
)

// capMonster is CapMonster Cloud's API, docs.capmonster.cloud
type capMonster struct{}

type capMonsterTurnstile struct {
	Type       string `json:"type"`
	WebsiteURL string `json:"websiteURL"`
	WebsiteKey string `json:"websiteKey"`
	PageAction string `json:"pageAction,omitzero"`
	// cData
	Data string `json:"data,omitzero"`
	// token on a challenge page, with its chlPageData, or cf_clearance with the page
	CloudflareTaskType string `json:"cloudflareTaskType,omitzero"`
	PageData           string `json:"pageData,omitzero"`
	HTMLPageBase64     string `json:"htmlPageBase64,omitzero"`
	UserAgent          string `json:"userAgent,omitzero"`
	*proxy
}

type capMonsterAmazon struct {
	Type       string `json:"type"`
	WebsiteURL string `json:"websiteURL"`
	WebsiteKey string `json:"websiteKey,omitzero"`
	// sent empty without gokuProps, as its docs say
	Context         string `json:"context"`
	IV              string `json:"iv"`
	ChallengeScript string `json:"challengeScript"`
	CaptchaScript   string `json:"captchaScript,omitzero"`
	// answers the aws-waf-token cookie
	CookieSolution bool `json:"cookieSolution"`
	*proxy
}

func (capMonster) Host() string {
	return "api.capmonster.cloud"
}

// its tasks take a proxy in the same type
func (capMonster) Task(t captcha.Task, send bool) (any, error) {
	switch t := t.(type) {
	case captcha.RecaptchaV2:
		p, err := proxyOf(t.Site, send)
		if err != nil {
			return nil, err
		}

		task := recaptcha{
			Type:       "RecaptchaV2Task",
			WebsiteURL: t.URL,
			WebsiteKey: t.SiteKey,
			UserAgent:  t.UserAgent,
			proxy:      p,
		}

		if t.Enterprise {
			task.Type = "RecaptchaV2EnterpriseTask"
			task.EnterprisePayload = payloadOf(t.S)
			task.APIDomain = t.APIDomain
		} else {
			task.RecaptchaDataSValue = t.S
			task.IsInvisible = t.Invisible
		}

		return task, nil

	case captcha.RecaptchaV3:
		// it takes 0.1 to 0.9
		if t.MinScore > 0.9 {
			return nil, fmt.Errorf("%w min score %v, the highest is 0.9", captcha.ErrUnsupported, t.MinScore)
		}

		task := recaptcha{
			Type:       "RecaptchaV3TaskProxyless",
			WebsiteURL: t.URL,
			WebsiteKey: t.SiteKey,
			PageAction: t.Action,
		}

		if t.MinScore > 0 {
			task.MinScore = max(t.MinScore, 0.1)
		}

		if t.Enterprise {
			task.Type = "RecaptchaV3EnterpriseTask"
		}

		return task, nil

	case captcha.Turnstile:
		p, err := proxyOf(t.Site, send)
		if err != nil {
			return nil, err
		}

		task := capMonsterTurnstile{
			Type:       "TurnstileTask",
			WebsiteURL: t.URL,
			WebsiteKey: t.SiteKey,
			PageAction: t.Action,
			Data:       t.CData,
			UserAgent:  t.UserAgent,
			proxy:      p,
		}

		if t.PageData != "" {
			task.CloudflareTaskType = "token"
			task.PageData = t.PageData
		}

		return task, nil

	case captcha.Image:
		return imageTask(t), nil

	case captcha.CloudflareChallenge:
		p, err := clearanceProxy(t.Site)
		if err != nil {
			return nil, err
		}

		if len(t.HTML) == 0 {
			return nil, fmt.Errorf("%w, a Cloudflare challenge needs the page", captcha.ErrInvalidTask)
		}

		// the one the page was loaded with
		if t.UserAgent == "" {
			return nil, fmt.Errorf("%w, a Cloudflare challenge needs the page's user agent", captcha.ErrInvalidTask)
		}

		return capMonsterTurnstile{
			Type:       "TurnstileTask",
			WebsiteURL: t.URL,
			// any string, as its docs say
			WebsiteKey:         "xxxxxx",
			CloudflareTaskType: "cf_clearance",
			HTMLPageBase64:     base64.StdEncoding.EncodeToString(t.HTML),
			UserAgent:          t.UserAgent,
			proxy:              p,
		}, nil

	case captcha.AWSWAF:
		if t.ChallengeScript == "" {
			return nil, fmt.Errorf("%w, AWS WAF needs the page's challenge.js", captcha.ErrInvalidTask)
		}

		p, err := proxyOf(t.Site, send)
		if err != nil {
			return nil, err
		}

		return capMonsterAmazon{
			Type:            "AmazonTask",
			WebsiteURL:      t.URL,
			WebsiteKey:      t.Key,
			Context:         t.Context,
			IV:              t.IV,
			ChallengeScript: t.ChallengeScript,
			CaptchaScript:   t.CaptchaScript,
			CookieSolution:  true,
			proxy:           p,
		}, nil
	}

	return nil, unsupported(t)
}

func (capMonster) Solution(t captcha.Task, raw json.RawMessage) (captcha.Solution, error) {
	switch t.(type) {
	case captcha.CloudflareChallenge:
		var a struct {
			CfClearance string `json:"cf_clearance"`
			// not in its docs, but it answers it
			UserAgent string `json:"userAgent"`
		}

		if err := json.Unmarshal(raw, &a); err != nil {
			return captcha.Solution{}, fmt.Errorf("solution: %w", err)
		}

		return cookies(map[string]string{
			cfClearance: a.CfClearance,
		}, a.UserAgent)

	case captcha.AWSWAF:
		var a struct {
			Cookies   map[string]string `json:"cookies"`
			UserAgent string            `json:"userAgent"`
		}

		if err := json.Unmarshal(raw, &a); err != nil {
			return captcha.Solution{}, fmt.Errorf("solution: %w", err)
		}

		return cookies(a.Cookies, a.UserAgent)
	}

	return solution(t, raw)
}

func (capMonster) Err(code string) error {
	switch code {
	case "CAPTCHA_NOT_READY":
		return errNotReady
	// a task type it doesn't know
	case "ERROR_NO_SUCH_METHOD":
		return captcha.ErrUnsupported
	case "ERROR_INVALID_TASK", "ERROR_DOMAIN_NOT_ALLOWED", "ERROR_PROXY_MISSING":
		return captcha.ErrInvalidTask
	case "ERROR_PROXY_CREDENTIALS_INVALID_CHARACTER":
		return captcha.ErrProxy
	case "ERROR_SERVICE_NOT_AVAILABLE", "ERROR_TOO_MUCH_REQUESTS":
		return captcha.ErrBusy
	}

	return nil
}

// at most every 2s, as its docs say
func (capMonster) Poll() (time.Duration, time.Duration) {
	return 2 * time.Second, 2 * time.Second
}

// it takes reports of bad answers only
func (capMonster) Report(t captcha.Task, ok bool) string {
	if ok {
		return ""
	}

	switch t.(type) {
	case captcha.RecaptchaV2, captcha.RecaptchaV3, captcha.Turnstile:
		return "reportIncorrectTokenCaptcha"
	case captcha.Image:
		return "reportIncorrectImageCaptcha"
	}

	return ""
}
