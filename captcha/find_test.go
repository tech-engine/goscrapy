package captcha

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/tech-engine/goscrapy/pkg/core"
	"github.com/tech-engine/goscrapy/pkg/worker"
)

// response is body served to a plain request
func response(body string) core.IResponseReader {
	req := httptest.NewRequest(http.MethodGet, "https://example.com/login", nil)
	req.Header.Set("User-Agent", "test-agent")
	req = req.WithContext(core.InjectCtxValue(req.Context(), "GOSProxy", "http://proxy:8080"))

	resp := worker.NewResponse()
	resp.WriteRequest(req)
	resp.WriteBody(io.NopCloser(strings.NewReader("<!doctype html><html><head></head><body>" + body + "</body></html>")))

	return resp
}

func TestFind(t *testing.T) {
	site := Site{
		URL:       "https://example.com/login",
		UserAgent: "test-agent",
		Proxy:     "http://proxy:8080",
	}

	tests := []struct {
		name string
		body string
		want []Widget
	}{
		{
			name: "recaptcha",
			body: `<form><div class="g-recaptcha" data-sitekey="rc" data-callback="done" data-s="sv"></div></form>
<script src="https://www.google.com/recaptcha/api.js" async defer></script>`,
			want: []Widget{
				{
					Task: RecaptchaV2{
						Site:    site,
						SiteKey: "rc",
						S:       "sv",
					},
					Element:  "/html[1]/body[1]/form[1]/div[1]",
					Fields:   []string{"g-recaptcha-response"},
					Callback: "done",
				},
			},
		},
		{
			name: "recaptcha enterprise",
			body: `<div class="g-recaptcha" data-sitekey="rc" data-size="invisible"></div>
<script src="https://www.recaptcha.net/recaptcha/enterprise.js"></script>`,
			want: []Widget{
				{
					Task: RecaptchaV2{
						Site:       site,
						SiteKey:    "rc",
						Invisible:  true,
						Enterprise: true,
						APIDomain:  "www.recaptcha.net",
					},
					Element: "/html[1]/body[1]/div[1]",
					Fields:  []string{"g-recaptcha-response"},
				},
			},
		},
		{
			name: "recaptcha bound",
			body: `<form><input name="q"><button class="g-recaptcha" data-sitekey="rc" data-callback="submitForm">go</button></form>`,
			want: []Widget{
				{
					Task: RecaptchaV2{
						Site:      site,
						SiteKey:   "rc",
						Invisible: true,
					},
					Element:  "/html[1]/body[1]/form[1]/button[1]",
					Fields:   []string{"g-recaptcha-response"},
					Callback: "submitForm",
				},
			},
		},
		{
			name: "recaptcha v3 bound",
			body: `<form><button class="g-recaptcha" data-sitekey="rc" data-callback="submitForm" data-action="submit">go</button></form>`,
			want: []Widget{
				{
					Task: RecaptchaV3{
						Site:    site,
						SiteKey: "rc",
						Action:  "submit",
					},
					Element:  "/html[1]/body[1]/form[1]/button[1]",
					Fields:   []string{"g-recaptcha-response"},
					Callback: "submitForm",
				},
			},
		},
		{
			name: "recaptcha v3",
			body: `<script src="https://www.google.com/recaptcha/api.js?render=rc"></script>`,
			want: []Widget{
				{
					Task: RecaptchaV3{
						Site:    site,
						SiteKey: "rc",
					},
				},
			},
		},
		{
			name: "recaptcha explicit",
			body: `<div id="box"></div><script src="https://www.google.com/recaptcha/api.js?onload=f&render=explicit"></script>`,
		},
		{
			name: "hcaptcha",
			body: `<form><div class="h-captcha" data-sitekey="hc" data-callback="done"></div><button class="h-captcha" data-sitekey="hc">go</button></form>`,
			want: []Widget{
				{
					Task: Hcaptcha{
						Site:    site,
						SiteKey: "hc",
					},
					Element:  "/html[1]/body[1]/form[1]/div[1]",
					Fields:   []string{"h-captcha-response", "g-recaptcha-response"},
					Callback: "done",
				},
				{
					Task: Hcaptcha{
						Site:      site,
						SiteKey:   "hc",
						Invisible: true,
					},
					Element: "/html[1]/body[1]/form[1]/button[1]",
					Fields:  []string{"h-captcha-response", "g-recaptcha-response"},
				},
			},
		},
		{
			name: "hcaptcha bound rendered",
			body: `<form><div class="h-captcha" data-sitekey="hc" data-hcaptcha-source-id="button[data-hcaptcha-widget-id='w1']"><textarea name="h-captcha-response"></textarea></div>
<button class="h-captcha" data-sitekey="hc" data-hcaptcha-widget-id="w1">go</button></form>`,
			want: []Widget{
				{
					Task: Hcaptcha{
						Site:      site,
						SiteKey:   "hc",
						Invisible: true,
					},
					Element: "/html[1]/body[1]/form[1]/button[1]",
					Fields:  []string{"h-captcha-response", "g-recaptcha-response"},
				},
			},
		},
		{
			name: "turnstile",
			body: `<div></div><div class="cf-turnstile" data-sitekey="ts" data-action="login" data-cdata="session" data-response-field-name="ts"></div>
<div class="cf-turnstile" data-sitekey="ts" data-response-field="false"></div>`,
			want: []Widget{
				{
					Task: Turnstile{
						Site:    site,
						SiteKey: "ts",
						Action:  "login",
						CData:   "session",
					},
					Element: "/html[1]/body[1]/div[2]",
					Fields:  []string{"ts"},
				},
				{
					Task: Turnstile{
						Site:    site,
						SiteKey: "ts",
					},
					Element: "/html[1]/body[1]/div[3]",
				},
			},
		},
		{
			name: "no site key",
			body: `<div class="g-recaptcha"></div><div class="cf-turnstile" data-sitekey=""></div>`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, Find(response(tt.body)))
		})
	}
}
