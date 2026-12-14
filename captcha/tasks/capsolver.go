package tasks

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/tech-engine/goscrapy/captcha"
)

// capSolver is CapSolver's API, docs.capsolver.com
type capSolver struct{}

type capSolverTurnstile struct {
	Type       string            `json:"type"`
	WebsiteURL string            `json:"websiteURL"`
	WebsiteKey string            `json:"websiteKey"`
	Metadata   turnstileMetadata `json:"metadata,omitzero"`
}

type turnstileMetadata struct {
	Action string `json:"action,omitzero"`
	CData  string `json:"cdata,omitzero"`
}

// the challenge tasks take the proxy as one string
type capSolverCloudflare struct {
	Type       string `json:"type"`
	WebsiteURL string `json:"websiteURL"`
	Proxy      string `json:"proxy"`
	UserAgent  string `json:"userAgent,omitzero"`
	HTML       string `json:"html,omitzero"`
}

type capSolverAWSWAF struct {
	Type           string `json:"type"`
	WebsiteURL     string `json:"websiteURL"`
	AWSKey         string `json:"awsKey,omitzero"`
	AWSIV          string `json:"awsIv,omitzero"`
	AWSContext     string `json:"awsContext,omitzero"`
	AWSChallengeJS string `json:"awsChallengeJS,omitzero"`
	Proxy          string `json:"proxy,omitzero"`
}

func (capSolver) Host() string {
	return "api.capsolver.com"
}

func (capSolver) Task(t captcha.Task, send bool) (any, error) {
	switch t := t.(type) {
	case captcha.RecaptchaV2:
		task := recaptcha{
			Type:        "ReCaptchaV2Task",
			WebsiteURL:  t.URL,
			WebsiteKey:  t.SiteKey,
			IsInvisible: t.Invisible,
			APIDomain:   apiURL(t.APIDomain),
		}

		// only Enterprise takes a proxy
		if t.Enterprise {
			p, err := proxyOf(t.Site, send)
			if err != nil {
				return nil, err
			}

			task.Type = "ReCaptchaV2EnterpriseTask"
			task.EnterprisePayload = payloadOf(t.S)
			task.proxy = p
		} else {
			task.RecaptchaDataSValue = t.S
		}

		if task.proxy == nil {
			task.Type += "ProxyLess"
		}

		return task, nil

	case captcha.RecaptchaV3:
		if t.MinScore > 0 {
			return nil, fmt.Errorf("%w min score", captcha.ErrUnsupported)
		}

		p, err := proxyOf(t.Site, send)
		if err != nil {
			return nil, err
		}

		task := recaptcha{
			Type:       "ReCaptchaV3Task",
			WebsiteURL: t.URL,
			WebsiteKey: t.SiteKey,
			PageAction: t.Action,
			APIDomain:  apiURL(t.APIDomain),
			proxy:      p,
		}

		if t.Enterprise {
			task.Type = "ReCaptchaV3EnterpriseTask"
		}

		if p == nil {
			task.Type += "ProxyLess"
		}

		return task, nil

	case captcha.Turnstile:
		if t.PageData != "" {
			return nil, fmt.Errorf("%w turnstile page data", captcha.ErrUnsupported)
		}

		// Turnstile takes no proxy
		return capSolverTurnstile{
			Type:       "AntiTurnstileTaskProxyLess",
			WebsiteURL: t.URL,
			WebsiteKey: t.SiteKey,
			Metadata: turnstileMetadata{
				Action: t.Action,
				CData:  t.CData,
			},
		}, nil

	case captcha.Image:
		return imageTask(t), nil

	case captcha.CloudflareChallenge:
		p, err := clearanceProxy(t.Site)
		if err != nil {
			return nil, err
		}

		return capSolverCloudflare{
			Type:       "AntiCloudflareTask",
			WebsiteURL: t.URL,
			Proxy:      p.url(),
			UserAgent:  t.UserAgent,
			HTML:       string(t.HTML),
		}, nil

	case captcha.AWSWAF:
		p, err := proxyOf(t.Site, send)
		if err != nil {
			return nil, err
		}

		// it can do with the URL alone, the rest helps
		task := capSolverAWSWAF{
			Type:           "AntiAwsWafTask",
			WebsiteURL:     t.URL,
			AWSKey:         t.Key,
			AWSIV:          t.IV,
			AWSContext:     t.Context,
			AWSChallengeJS: t.ChallengeScript,
		}

		if p == nil {
			task.Type += "ProxyLess"
		} else {
			task.Proxy = p.url()
		}

		return task, nil
	}

	return nil, unsupported(t)
}

// apiURL is a reCAPTCHA host as CapSolver takes it, e.g. http://www.recaptcha.net/
func apiURL(host string) string {
	if host == "" {
		return ""
	}

	return "http://" + host + "/"
}

func (capSolver) Solution(t captcha.Task, raw json.RawMessage) (captcha.Solution, error) {
	switch t.(type) {
	case captcha.CloudflareChallenge:
		var a struct {
			Cookies   map[string]string `json:"cookies"`
			UserAgent string            `json:"userAgent"`
		}

		if err := json.Unmarshal(raw, &a); err != nil {
			return captcha.Solution{}, fmt.Errorf("solution: %w", err)
		}

		return cookies(a.Cookies, a.UserAgent)

	case captcha.AWSWAF:
		var a struct {
			// the aws-waf-token
			Cookie string `json:"cookie"`
		}

		if err := json.Unmarshal(raw, &a); err != nil {
			return captcha.Solution{}, fmt.Errorf("solution: %w", err)
		}

		return cookies(map[string]string{
			awsWAFToken: a.Cookie,
		}, "")
	}

	return solution(t, raw)
}

func (capSolver) Err(code string) error {
	switch code {
	case "ERROR_KEY_DENIED_ACCESS":
		return captcha.ErrBadKey
	case "ERROR_INVALID_TASK_DATA", "ERROR_INVALID_IMAGE", "ERROR_PARSE_IMAGE_FAIL":
		return captcha.ErrInvalidTask
	case "ERROR_TASK_TIMEOUT":
		return captcha.ErrUnsolvable
	// spelled so in its docs
	case "ERROR_SERVICE_UNAVALIABLE", "ERROR_RATE_LIMIT":
		return captcha.ErrBusy
	}

	return nil
}

// every 3s, as its docs say
func (capSolver) Poll() (time.Duration, time.Duration) {
	return 3 * time.Second, 3 * time.Second
}

// CapSolver takes no reports
func (capSolver) Report(t captcha.Task, ok bool) string {
	return ""
}
