package tasks

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tech-engine/goscrapy/captcha"
)

// the fields every task has, and the page's proxy
const (
	pageJSON  = `"websiteURL":"https://example.com/login","websiteKey":"key"`
	proxyJSON = `"proxyType":"http","proxyAddress":"1.2.3.4","proxyPort":8080,"proxyLogin":"user","proxyPassword":"pass"`
	uaJSON    = `"userAgent":"Mozilla/5.0"`
)

var noProxy = captcha.Site{
	URL:       site.URL,
	UserAgent: site.UserAgent,
}

func TestTasks(t *testing.T) {
	tests := []struct {
		name string
		d    Dialect
		task captcha.Task
		// proxy=true in the DSN
		send bool
		// the task as JSON, empty when err
		want string
		err  error
	}{
		// 2Captcha
		{
			name: "twocaptcha v2",
			d:    twoCaptcha{},
			task: captcha.RecaptchaV2{
				Site:    site,
				SiteKey: "key",
			},
			want: `{"type":"RecaptchaV2TaskProxyless",` + pageJSON + `,` + uaJSON + `}`,
		},
		{
			name: "twocaptcha v2 with proxy",
			d:    twoCaptcha{},
			task: captcha.RecaptchaV2{
				Site:      site,
				SiteKey:   "key",
				Invisible: true,
				S:         "s",
				APIDomain: "www.recaptcha.net",
			},
			send: true,
			want: `{"type":"RecaptchaV2Task",` + pageJSON + `,"recaptchaDataSValue":"s","isInvisible":true,"apiDomain":"recaptcha.net",` + uaJSON + `,` + proxyJSON + `}`,
		},
		{
			name: "twocaptcha v2 enterprise",
			d:    twoCaptcha{},
			task: captcha.RecaptchaV2{
				Site:       site,
				SiteKey:    "key",
				Enterprise: true,
				S:          "s",
			},
			want: `{"type":"RecaptchaV2EnterpriseTaskProxyless",` + pageJSON + `,"enterprisePayload":{"s":"s"},` + uaJSON + `}`,
		},
		{
			name: "twocaptcha v3",
			d:    twoCaptcha{},
			task: captcha.RecaptchaV3{
				Site:       site,
				SiteKey:    "key",
				Action:     "login",
				Enterprise: true,
			},
			send: true,
			want: `{"type":"RecaptchaV3TaskProxyless",` + pageJSON + `,"isEnterprise":true,"pageAction":"login","minScore":0.3}`,
		},
		{
			name: "twocaptcha v3 min score",
			d:    twoCaptcha{},
			task: captcha.RecaptchaV3{
				Site:     site,
				SiteKey:  "key",
				MinScore: 0.5,
			},
			want: `{"type":"RecaptchaV3TaskProxyless",` + pageJSON + `,"minScore":0.7}`,
		},
		{
			name: "twocaptcha v3 min score too high",
			d:    twoCaptcha{},
			task: captcha.RecaptchaV3{
				Site:     site,
				SiteKey:  "key",
				MinScore: 0.95,
			},
			err: captcha.ErrUnsupported,
		},
		{
			name: "twocaptcha turnstile with proxy",
			d:    twoCaptcha{},
			task: captcha.Turnstile{
				Site:     site,
				SiteKey:  "key",
				Action:   "a",
				CData:    "c",
				PageData: "p",
			},
			send: true,
			want: `{"type":"TurnstileTask",` + pageJSON + `,"action":"a","data":"c","pagedata":"p",` + proxyJSON + `}`,
		},
		{
			name: "twocaptcha turnstile, the page has no proxy",
			d:    twoCaptcha{},
			task: captcha.Turnstile{
				Site:    noProxy,
				SiteKey: "key",
			},
			send: true,
			want: `{"type":"TurnstileTaskProxyless",` + pageJSON + `}`,
		},
		{
			name: "twocaptcha image",
			d:    twoCaptcha{},
			task: captcha.Image{
				Body: []byte("gif"),
			},
			want: `{"type":"ImageToTextTask","body":"Z2lm"}`,
		},
		{
			name: "twocaptcha hcaptcha",
			d:    twoCaptcha{},
			task: captcha.Hcaptcha{
				Site:    site,
				SiteKey: "key",
			},
			err: captcha.ErrUnsupported,
		},

		// CapSolver
		{
			name: "capsolver v2",
			d:    capSolver{},
			task: captcha.RecaptchaV2{
				Site:      site,
				SiteKey:   "key",
				Invisible: true,
				S:         "s",
				APIDomain: "www.recaptcha.net",
			},
			// it has no v2 task with a proxy
			send: true,
			want: `{"type":"ReCaptchaV2TaskProxyLess",` + pageJSON + `,"recaptchaDataSValue":"s","isInvisible":true,"apiDomain":"http://www.recaptcha.net/"}`,
		},
		{
			name: "capsolver v2 enterprise with proxy",
			d:    capSolver{},
			task: captcha.RecaptchaV2{
				Site:       site,
				SiteKey:    "key",
				Enterprise: true,
				S:          "s",
			},
			send: true,
			want: `{"type":"ReCaptchaV2EnterpriseTask",` + pageJSON + `,"enterprisePayload":{"s":"s"},` + proxyJSON + `}`,
		},
		{
			name: "capsolver v2 enterprise",
			d:    capSolver{},
			task: captcha.RecaptchaV2{
				Site:       site,
				SiteKey:    "key",
				Enterprise: true,
			},
			want: `{"type":"ReCaptchaV2EnterpriseTaskProxyLess",` + pageJSON + `}`,
		},
		{
			name: "capsolver v3 with proxy",
			d:    capSolver{},
			task: captcha.RecaptchaV3{
				Site:    site,
				SiteKey: "key",
				Action:  "login",
			},
			send: true,
			want: `{"type":"ReCaptchaV3Task",` + pageJSON + `,"pageAction":"login",` + proxyJSON + `}`,
		},
		{
			name: "capsolver v3 enterprise",
			d:    capSolver{},
			task: captcha.RecaptchaV3{
				Site:       site,
				SiteKey:    "key",
				Action:     "login",
				Enterprise: true,
			},
			want: `{"type":"ReCaptchaV3EnterpriseTaskProxyLess",` + pageJSON + `,"pageAction":"login"}`,
		},
		{
			name: "capsolver v3 min score",
			d:    capSolver{},
			task: captcha.RecaptchaV3{
				Site:     site,
				SiteKey:  "key",
				MinScore: 0.7,
			},
			err: captcha.ErrUnsupported,
		},
		{
			name: "capsolver turnstile",
			d:    capSolver{},
			task: captcha.Turnstile{
				Site:    site,
				SiteKey: "key",
				Action:  "a",
				CData:   "c",
			},
			send: true,
			want: `{"type":"AntiTurnstileTaskProxyLess",` + pageJSON + `,"metadata":{"action":"a","cdata":"c"}}`,
		},
		{
			name: "capsolver turnstile without metadata",
			d:    capSolver{},
			task: captcha.Turnstile{
				Site:    site,
				SiteKey: "key",
			},
			want: `{"type":"AntiTurnstileTaskProxyLess",` + pageJSON + `}`,
		},
		{
			name: "capsolver turnstile page data",
			d:    capSolver{},
			task: captcha.Turnstile{
				Site:     site,
				SiteKey:  "key",
				PageData: "p",
			},
			err: captcha.ErrUnsupported,
		},
		{
			name: "capsolver image",
			d:    capSolver{},
			task: captcha.Image{
				Body: []byte("gif"),
			},
			want: `{"type":"ImageToTextTask","body":"Z2lm"}`,
		},

		// CapMonster Cloud
		{
			name: "capmonster v2 with proxy",
			d:    capMonster{},
			task: captcha.RecaptchaV2{
				Site:      site,
				SiteKey:   "key",
				Invisible: true,
				S:         "s",
			},
			send: true,
			want: `{"type":"RecaptchaV2Task",` + pageJSON + `,"recaptchaDataSValue":"s","isInvisible":true,` + uaJSON + `,` + proxyJSON + `}`,
		},
		{
			name: "capmonster v2 enterprise",
			d:    capMonster{},
			task: captcha.RecaptchaV2{
				Site:       site,
				SiteKey:    "key",
				Invisible:  true,
				Enterprise: true,
				S:          "s",
				APIDomain:  "www.recaptcha.net",
			},
			want: `{"type":"RecaptchaV2EnterpriseTask",` + pageJSON + `,"enterprisePayload":{"s":"s"},"apiDomain":"www.recaptcha.net",` + uaJSON + `}`,
		},
		{
			name: "capmonster v3",
			d:    capMonster{},
			task: captcha.RecaptchaV3{
				Site:     site,
				SiteKey:  "key",
				Action:   "login",
				MinScore: 0.5,
			},
			send: true,
			want: `{"type":"RecaptchaV3TaskProxyless",` + pageJSON + `,"pageAction":"login","minScore":0.5}`,
		},
		{
			name: "capmonster v3 min score below 0.1",
			d:    capMonster{},
			task: captcha.RecaptchaV3{
				Site:     site,
				SiteKey:  "key",
				MinScore: 0.05,
			},
			want: `{"type":"RecaptchaV3TaskProxyless",` + pageJSON + `,"minScore":0.1}`,
		},
		{
			name: "capmonster v3 min score too high",
			d:    capMonster{},
			task: captcha.RecaptchaV3{
				Site:     site,
				SiteKey:  "key",
				MinScore: 0.95,
			},
			err: captcha.ErrUnsupported,
		},
		{
			name: "capmonster v3 enterprise",
			d:    capMonster{},
			task: captcha.RecaptchaV3{
				Site:       site,
				SiteKey:    "key",
				Action:     "login",
				Enterprise: true,
			},
			want: `{"type":"RecaptchaV3EnterpriseTask",` + pageJSON + `,"pageAction":"login"}`,
		},
		{
			name: "capmonster turnstile",
			d:    capMonster{},
			task: captcha.Turnstile{
				Site:    site,
				SiteKey: "key",
				Action:  "a",
				CData:   "c",
			},
			want: `{"type":"TurnstileTask",` + pageJSON + `,"pageAction":"a","data":"c",` + uaJSON + `}`,
		},
		{
			name: "capmonster turnstile challenge with proxy",
			d:    capMonster{},
			task: captcha.Turnstile{
				Site:     site,
				SiteKey:  "key",
				Action:   "managed",
				CData:    "c",
				PageData: "p",
			},
			send: true,
			want: `{"type":"TurnstileTask",` + pageJSON + `,"pageAction":"managed","data":"c","cloudflareTaskType":"token","pageData":"p",` + uaJSON + `,` + proxyJSON + `}`,
		},
		{
			name: "capmonster image",
			d:    capMonster{},
			task: captcha.Image{
				Body: []byte("gif"),
			},
			want: `{"type":"ImageToTextTask","body":"Z2lm"}`,
		},

		// Anti-Captcha
		{
			name: "anticaptcha v2",
			d:    antiCaptcha{},
			task: captcha.RecaptchaV2{
				Site:      site,
				SiteKey:   "key",
				Invisible: true,
				S:         "s",
			},
			want: `{"type":"RecaptchaV2TaskProxyless",` + pageJSON + `,"recaptchaDataSValue":"s","isInvisible":true}`,
		},
		{
			name: "anticaptcha v2 with proxy",
			d:    antiCaptcha{},
			task: captcha.RecaptchaV2{
				Site:    site,
				SiteKey: "key",
			},
			send: true,
			want: `{"type":"RecaptchaV2Task",` + pageJSON + `,` + uaJSON + `,` + proxyJSON + `}`,
		},
		{
			name: "anticaptcha v2 enterprise",
			d:    antiCaptcha{},
			task: captcha.RecaptchaV2{
				Site:       site,
				SiteKey:    "key",
				Enterprise: true,
				S:          "s",
				APIDomain:  "www.recaptcha.net",
			},
			want: `{"type":"RecaptchaV2EnterpriseTaskProxyless",` + pageJSON + `,"enterprisePayload":{"s":"s"},"apiDomain":"www.recaptcha.net"}`,
		},
		{
			name: "anticaptcha v3 enterprise",
			d:    antiCaptcha{},
			task: captcha.RecaptchaV3{
				Site:       site,
				SiteKey:    "key",
				Action:     "login",
				MinScore:   0.9,
				Enterprise: true,
				APIDomain:  "www.recaptcha.net",
			},
			send: true,
			want: `{"type":"RecaptchaV3TaskProxyless",` + pageJSON + `,"isEnterprise":true,"pageAction":"login","minScore":0.9,"apiDomain":"www.recaptcha.net"}`,
		},
		{
			name: "anticaptcha turnstile with proxy",
			d:    antiCaptcha{},
			task: captcha.Turnstile{
				Site:     site,
				SiteKey:  "key",
				Action:   "a",
				CData:    "c",
				PageData: "p",
			},
			send: true,
			want: `{"type":"TurnstileTask",` + pageJSON + `,"action":"a","cData":"c","chlPageData":"p",` + proxyJSON + `}`,
		},
		{
			name: "anticaptcha turnstile",
			d:    antiCaptcha{},
			task: captcha.Turnstile{
				Site:    site,
				SiteKey: "key",
			},
			want: `{"type":"TurnstileTaskProxyless",` + pageJSON + `}`,
		},
		{
			name: "anticaptcha image",
			d:    antiCaptcha{},
			task: captcha.Image{
				Body: []byte("gif"),
			},
			want: `{"type":"ImageToTextTask","body":"Z2lm"}`,
		},
		{
			name: "anticaptcha hcaptcha",
			d:    antiCaptcha{},
			task: captcha.Hcaptcha{
				Site:    site,
				SiteKey: "key",
			},
			err: captcha.ErrUnsupported,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			task, err := tt.d.Task(tt.task, tt.send)
			if tt.err != nil {
				assert.ErrorIs(t, err, tt.err)
				return
			}

			require.NoError(t, err)

			b, err := json.Marshal(task)
			require.NoError(t, err)
			assert.JSONEq(t, tt.want, string(b))
		})
	}
}

func TestProxyOf(t *testing.T) {
	tests := []struct {
		proxy string
		want  *proxy
		err   bool
	}{
		{
			proxy: "",
		},
		{
			proxy: "http://1.2.3.4",
			want: &proxy{
				Type:    "http",
				Address: "1.2.3.4",
				Port:    80,
			},
		},
		{
			proxy: "https://proxy.example.com",
			want: &proxy{
				Type:    "https",
				Address: "proxy.example.com",
				Port:    443,
			},
		},
		{
			proxy: "socks5h://u:p@1.2.3.4",
			want: &proxy{
				Type:     "socks5",
				Address:  "1.2.3.4",
				Port:     1080,
				Login:    "u",
				Password: "p",
			},
		},
		{
			proxy: "http://user:p%40ss@[::1]:3128",
			want: &proxy{
				Type:     "http",
				Address:  "::1",
				Port:     3128,
				Login:    "user",
				Password: "p@ss",
			},
		},
		{
			proxy: "socks4://1.2.3.4",
			err:   true,
		},
		{
			proxy: "http://user:secret@1.2.3.4:port",
			err:   true,
		},
		// no scheme, the login would parse as one
		{
			proxy: "login:secret@1.2.3.4:8080",
			err:   true,
		},
		{
			proxy: "http:1.2.3.4:8080:login:secret",
			err:   true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.proxy, func(t *testing.T) {
			p, err := proxyOf(captcha.Site{Proxy: tt.proxy}, true)
			if tt.err {
				assert.ErrorIs(t, err, captcha.ErrInvalidTask)
				assert.NotContains(t, err.Error(), "login")
				assert.NotContains(t, err.Error(), "secret")
				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.want, p)
		})
	}

	// not sent without proxy=true
	p, err := proxyOf(site, false)
	require.NoError(t, err)
	assert.Nil(t, p)
}

func TestSolution(t *testing.T) {
	tests := []struct {
		name string
		task captcha.Task
		raw  string
		want captcha.Solution
		err  bool
	}{
		{
			name: "recaptcha",
			task: captcha.RecaptchaV3{},
			// 2Captcha sends both
			raw: `{"gRecaptchaResponse":"tok","token":"tok"}`,
			want: captcha.Solution{
				Token: "tok",
			},
		},
		{
			name: "turnstile",
			task: captcha.Turnstile{},
			raw:  `{"token":"tok","type":"turnstile","userAgent":"ua"}`,
			want: captcha.Solution{
				Token:     "tok",
				UserAgent: "ua",
			},
		},
		{
			name: "image",
			task: captcha.Image{},
			raw:  `{"text":"44795sds","url":"https://example.com/i.png"}`,
			want: captcha.Solution{
				Text: "44795sds",
			},
		},
		{
			name: "empty",
			task: captcha.Turnstile{},
			raw:  `{}`,
			err:  true,
		},
		{
			name: "no solution",
			task: captcha.Turnstile{},
			raw:  `null`,
			err:  true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sol, err := solution(tt.task, json.RawMessage(tt.raw))
			if tt.err {
				assert.Error(t, err)
				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.want, sol)
		})
	}
}

func TestErrs(t *testing.T) {
	tests := []struct {
		d    Dialect
		code string
		want error
	}{
		{twoCaptcha{}, "ERROR_KEY_DOES_NOT_EXIST", captcha.ErrBadKey},
		{twoCaptcha{}, "ERROR_ACCOUNT_SUSPENDED", captcha.ErrBadKey},
		{twoCaptcha{}, "ERROR_PAGEURL", captcha.ErrInvalidTask},
		{twoCaptcha{}, "ERROR_NO_SLOT_AVAILABLE", captcha.ErrBusy},
		{capSolver{}, "ERROR_KEY_DENIED_ACCESS", captcha.ErrBadKey},
		{capSolver{}, "ERROR_INVALID_TASK_DATA", captcha.ErrInvalidTask},
		{capSolver{}, "ERROR_TASK_TIMEOUT", captcha.ErrUnsolvable},
		{capSolver{}, "ERROR_SERVICE_UNAVALIABLE", captcha.ErrBusy},
		{capMonster{}, "ERROR_NO_SUCH_METHOD", captcha.ErrUnsupported},
		{capMonster{}, "ERROR_INVALID_TASK", captcha.ErrInvalidTask},
		{capMonster{}, "ERROR_TOO_MUCH_REQUESTS", captcha.ErrBusy},
		{capMonster{}, "CAPTCHA_NOT_READY", errNotReady},
		{antiCaptcha{}, "ERROR_VISIBLE_RECAPTCHA", captcha.ErrInvalidTask},
		{antiCaptcha{}, "ERROR_RECAPTCHA_TIMEOUT", captcha.ErrUnsolvable},
		{antiCaptcha{}, "ERROR_ZERO_BALANCE", captcha.ErrNoBalance},
	}

	for _, tt := range tests {
		t.Run(tt.code, func(t *testing.T) {
			s := &solver{
				name: "test",
				d:    tt.d,
			}

			err := s.fail(result{
				ErrorID:   1,
				ErrorCode: tt.code,
			})
			assert.ErrorIs(t, err, tt.want)
		})
	}
}

func TestReports(t *testing.T) {
	v2 := captcha.RecaptchaV2{}
	enterprise := captcha.RecaptchaV2{
		Enterprise: true,
	}
	v3 := captcha.RecaptchaV3{}
	turnstile := captcha.Turnstile{}
	img := captcha.Image{}

	tests := []struct {
		d    Dialect
		task captcha.Task
		ok   bool
		want string
	}{
		{twoCaptcha{}, turnstile, true, "reportCorrect"},
		{twoCaptcha{}, img, false, "reportIncorrect"},
		{capSolver{}, v2, false, ""},
		{capMonster{}, turnstile, false, "reportIncorrectTokenCaptcha"},
		{capMonster{}, img, false, "reportIncorrectImageCaptcha"},
		{capMonster{}, v3, true, ""},
		{antiCaptcha{}, v2, false, "reportIncorrectRecaptcha"},
		{antiCaptcha{}, v2, true, ""},
		{antiCaptcha{}, enterprise, true, "reportCorrectRecaptcha"},
		{antiCaptcha{}, v3, true, "reportCorrectRecaptcha"},
		{antiCaptcha{}, img, false, "reportIncorrectImageCaptcha"},
		{antiCaptcha{}, turnstile, false, ""},
	}

	for _, tt := range tests {
		assert.Equal(t, tt.want, tt.d.Report(tt.task, tt.ok), "%T %s ok=%v", tt.d, tt.task.Kind(), tt.ok)
	}
}
