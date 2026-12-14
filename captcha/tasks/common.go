package tasks

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"

	"github.com/tech-engine/goscrapy/captcha"
)

// the cookies that pass a challenge
const (
	cfClearance = "cf_clearance"
	awsWAFToken = "aws-waf-token"
)

// recaptcha is a reCAPTCHA task, the four services name its fields alike
type recaptcha struct {
	Type                string   `json:"type"`
	WebsiteURL          string   `json:"websiteURL"`
	WebsiteKey          string   `json:"websiteKey"`
	RecaptchaDataSValue string   `json:"recaptchaDataSValue,omitzero"`
	EnterprisePayload   *payload `json:"enterprisePayload,omitzero"`
	IsInvisible         bool     `json:"isInvisible,omitzero"`
	IsEnterprise        bool     `json:"isEnterprise,omitzero"`
	PageAction          string   `json:"pageAction,omitzero"`
	MinScore            float64  `json:"minScore,omitzero"`
	APIDomain           string   `json:"apiDomain,omitzero"`
	UserAgent           string   `json:"userAgent,omitzero"`
	*proxy
}

// payload is what reCAPTCHA Enterprise renders with
type payload struct {
	S string `json:"s"`
}

func payloadOf(s string) *payload {
	if s == "" {
		return nil
	}

	return &payload{
		S: s,
	}
}

type image struct {
	Type string `json:"type"`
	// base64, without a data: prefix
	Body string `json:"body"`
}

func imageTask(t captcha.Image) image {
	return image{
		Type: "ImageToTextTask",
		Body: base64.StdEncoding.EncodeToString(t.Body),
	}
}

// proxy is the page's proxy, in the fields the services take it in
type proxy struct {
	Type     string `json:"proxyType"`
	Address  string `json:"proxyAddress"`
	Port     int    `json:"proxyPort"`
	Login    string `json:"proxyLogin,omitzero"`
	Password string `json:"proxyPassword,omitzero"`
}

// proxyOf is the page's proxy to send, nil when there's none to send
func proxyOf(site captcha.Site, send bool) (*proxy, error) {
	if !send || site.Proxy == "" {
		return nil, nil
	}

	// the proxy is left out of errors as it holds a password, without a scheme its login
	// parses as one
	u, err := url.Parse(site.Proxy)
	if err != nil || u.Opaque != "" || u.Hostname() == "" {
		return nil, fmt.Errorf("%w, the page's proxy isn't scheme://host:port", captcha.ErrInvalidTask)
	}

	typ := u.Scheme
	// socks5h is socks5 with host names resolved by the proxy
	if typ == "socks5h" {
		typ = "socks5"
	}

	port := u.Port()
	// the ports net/http uses
	if port == "" {
		switch typ {
		case "http":
			port = "80"
		case "https":
			port = "443"
		case "socks5":
			port = "1080"
		}
	}

	p, err := strconv.Atoi(port)
	if err != nil {
		return nil, fmt.Errorf("%w, the page's proxy has no port", captcha.ErrInvalidTask)
	}

	password, _ := u.User.Password()

	return &proxy{
		Type:     typ,
		Address:  u.Hostname(),
		Port:     p,
		Login:    u.User.Username(),
		Password: password,
	}, nil
}

// clearanceProxy is the page's proxy for a CloudflareChallenge, always sent, its cookie only works
// from the IP it was solved from
func clearanceProxy(site captcha.Site) (*proxy, error) {
	p, err := proxyOf(site, true)
	if err != nil {
		return nil, err
	}

	if p == nil {
		return nil, fmt.Errorf("%w, a Cloudflare challenge needs the page's proxy", captcha.ErrInvalidTask)
	}

	return p, nil
}

// url is p as one string, e.g. http://user:pass@1.2.3.4:8080
func (p *proxy) url() string {
	u := url.URL{
		Scheme: p.Type,
		Host:   net.JoinHostPort(p.Address, strconv.Itoa(p.Port)),
	}

	switch {
	case p.Password != "":
		u.User = url.UserPassword(p.Login, p.Password)
	case p.Login != "":
		u.User = url.User(p.Login)
	}

	return u.String()
}

// minScore is the lowest of a service's scores that's at least lowest
func minScore(lowest float64, scores ...float64) (float64, error) {
	for _, s := range scores {
		if s >= lowest {
			return s, nil
		}
	}

	return 0, fmt.Errorf("%w min score %v, the highest is %v", captcha.ErrUnsupported, lowest, scores[len(scores)-1])
}

// answer is a solution's fields the four services name alike
type answer struct {
	GRecaptchaResponse string `json:"gRecaptchaResponse"`
	Token              string `json:"token"`
	Text               string `json:"text"`
	UserAgent          string `json:"userAgent"`
}

func solution(t captcha.Task, raw json.RawMessage) (captcha.Solution, error) {
	var a answer
	if err := json.Unmarshal(raw, &a); err != nil {
		return captcha.Solution{}, fmt.Errorf("solution: %w", err)
	}

	sol := captcha.Solution{
		UserAgent: a.UserAgent,
	}

	switch t.(type) {
	case captcha.RecaptchaV2, captcha.RecaptchaV3:
		sol.Token = a.GRecaptchaResponse
	case captcha.Turnstile:
		sol.Token = a.Token
	case captcha.Image:
		sol.Text = a.Text
	}

	if sol.Token == "" && sol.Text == "" {
		return captcha.Solution{}, errors.New("the solution has no answer")
	}

	return sol, nil
}

// cookies is a solution with the cookies a service answered, by name, and its user agent
func cookies(named map[string]string, userAgent string) (captcha.Solution, error) {
	sol := captcha.Solution{
		UserAgent: userAgent,
	}

	for _, name := range slices.Sorted(maps.Keys(named)) {
		if named[name] == "" {
			continue
		}

		sol.Cookies = append(sol.Cookies, &http.Cookie{
			Name:  name,
			Value: named[name],
		})
	}

	if len(sol.Cookies) == 0 {
		return captcha.Solution{}, errors.New("the solution has no cookies")
	}

	return sol, nil
}

func unsupported(t captcha.Task) error {
	return fmt.Errorf("%w %s", captcha.ErrUnsupported, t.Kind())
}
