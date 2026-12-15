package tasks

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/tech-engine/goscrapy/captcha"
)

// twoCaptcha is 2Captcha's API v2, 2captcha.com/api-docs
type twoCaptcha struct{}

type twoCaptchaTurnstile struct {
	Type       string `json:"type"`
	WebsiteURL string `json:"websiteURL"`
	WebsiteKey string `json:"websiteKey"`
	Action     string `json:"action,omitzero"`
	// cData
	Data string `json:"data,omitzero"`
	// chlPageData
	PageData string `json:"pagedata,omitzero"`
	*proxy
}

func (twoCaptcha) Host() string {
	return "api.2captcha.com"
}

func (twoCaptcha) Task(t captcha.Task, send bool) (any, error) {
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
			// google.com or recaptcha.net
			APIDomain: strings.TrimPrefix(t.APIDomain, "www."),
			UserAgent: t.UserAgent,
			proxy:     p,
		}

		if t.Enterprise {
			task.Type = "RecaptchaV2EnterpriseTask"
			task.EnterprisePayload = payloadOf(t.S)
		} else {
			task.RecaptchaDataSValue = t.S
		}

		if p == nil {
			task.Type += "Proxyless"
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
			APIDomain:    strings.TrimPrefix(t.APIDomain, "www."),
		}, nil

	case captcha.Turnstile:
		p, err := proxyOf(t.Site, send)
		if err != nil {
			return nil, err
		}

		task := twoCaptchaTurnstile{
			Type:       "TurnstileTask",
			WebsiteURL: t.URL,
			WebsiteKey: t.SiteKey,
			Action:     t.Action,
			Data:       t.CData,
			PageData:   t.PageData,
			proxy:      p,
		}

		if p == nil {
			task.Type += "Proxyless"
		}

		return task, nil

	case captcha.Image:
		return imageTask(t), nil
	}

	return nil, unsupported(t)
}

func (twoCaptcha) Solution(t captcha.Task, raw json.RawMessage) (captcha.Solution, error) {
	return solution(t, raw)
}

func (twoCaptcha) Err(code string) error {
	switch code {
	case "ERROR_PAGEURL", "ERROR_BAD_PARAMETERS":
		return captcha.ErrInvalidTask
	case "ERROR_BAD_PROXY":
		return captcha.ErrProxy
	}

	return nil
}

// wait 1-2s for the first result, then 5s, as its docs say
func (twoCaptcha) Poll() (time.Duration, time.Duration) {
	return 2 * time.Second, 5 * time.Second
}

func (twoCaptcha) Report(t captcha.Task, ok bool) string {
	if ok {
		return "reportCorrect"
	}

	return "reportIncorrect"
}
