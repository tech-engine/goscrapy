package tasks

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tech-engine/goscrapy/captcha"
	"github.com/tech-engine/goscrapy/captcha/captchatest"
	"github.com/tech-engine/goscrapy/pkg/core"
)

var _ captcha.Reporter = (*solver)(nil)

var site = captcha.Site{
	URL:       "https://example.com/login",
	UserAgent: "Mozilla/5.0",
	Proxy:     "http://user:pass@1.2.3.4:8080",
}

// fast polls every ms
type fast struct {
	Dialect
}

func (fast) Poll() (time.Duration, time.Duration) {
	return time.Millisecond, time.Millisecond
}

type reply struct {
	status int
	body   string
}

func ok(body string) reply {
	return reply{
		status: http.StatusOK,
		body:   body,
	}
}

type call struct {
	method string
	body   map[string]any
}

// api is a fake service, it answers each method with the next of its replies and repeats the last
type api struct {
	mu      sync.Mutex
	replies map[string][]reply
	calls   []call
}

func (a *api) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	defer a.mu.Unlock()

	b, _ := io.ReadAll(r.Body)

	d := json.NewDecoder(strings.NewReader(string(b)))
	d.UseNumber()

	var body map[string]any
	_ = d.Decode(&body)

	method := strings.TrimPrefix(r.URL.Path, "/")
	a.calls = append(a.calls, call{
		method: method,
		body:   body,
	})

	replies := a.replies[method]
	if len(replies) == 0 {
		http.NotFound(w, r)
		return
	}

	rep := replies[0]
	if len(replies) > 1 {
		a.replies[method] = replies[1:]
	}

	w.WriteHeader(rep.status)
	_, _ = io.WriteString(w, rep.body)
}

func (a *api) methods() []string {
	a.mu.Lock()
	defer a.mu.Unlock()

	var methods []string
	for _, c := range a.calls {
		methods = append(methods, c.method)
	}

	return methods
}

func (a *api) last() call {
	a.mu.Lock()
	defer a.mu.Unlock()

	return a.calls[len(a.calls)-1]
}

// serve opens a solver for d's scheme on a fake service with replies
func serve(t *testing.T, d Dialect, query string, replies map[string][]reply) (*solver, *api) {
	t.Helper()

	a := &api{
		replies: replies,
	}

	srv := httptest.NewTLSServer(a)
	t.Cleanup(srv.Close)

	dsn, err := url.Parse("test://" + strings.TrimPrefix(srv.URL, "https://") + "?" + query)
	require.NoError(t, err)

	s, err := open("test", d, dsn)
	require.NoError(t, err)

	s.client = srv.Client()

	return s, a
}

func TestSolve(t *testing.T) {
	for _, id := range []string{
		`72345678901`,
		`"37223a89-06ed-442c-a0b8-22067b79c5b4"`,
	} {
		t.Run(id, func(t *testing.T) {
			s, a := serve(t, fast{capSolver{}}, "key=k", map[string][]reply{
				"createTask": {
					ok(`{"errorId":0,"taskId":` + id + `,"status":"idle"}`),
				},
				"getTaskResult": {
					ok(`{"errorId":0,"status":"processing"}`),
					ok(`{"errorId":0,"errorCode":null,"status":"processing"}`),
					ok(`{"errorId":0,"status":"ready","solution":{"gRecaptchaResponse":"tok","userAgent":"ua"}}`),
				},
			})

			sol, err := s.Solve(t.Context(), captcha.RecaptchaV2{
				Site:    site,
				SiteKey: "key",
			})
			require.NoError(t, err)

			assert.Equal(t, captcha.Solution{
				ID:        id,
				Token:     "tok",
				UserAgent: "ua",
			}, sol)

			assert.Equal(t, []string{
				"createTask",
				"getTaskResult",
				"getTaskResult",
				"getTaskResult",
			}, a.methods())

			// the taskId goes back as it came, a number or a string
			raw, err := json.Marshal(a.last().body["taskId"])
			require.NoError(t, err)
			assert.Equal(t, id, string(raw))
			assert.Equal(t, "k", a.last().body["clientKey"])
		})
	}
}

func TestSolveAtOnce(t *testing.T) {
	s, a := serve(t, fast{capSolver{}}, "key=k", map[string][]reply{
		"createTask": {
			ok(`{"errorId":0,"taskId":"id","status":"ready","solution":{"text":"44795sds"}}`),
		},
	})

	sol, err := s.Solve(t.Context(), captcha.Image{
		Body: []byte("gif"),
	})
	require.NoError(t, err)

	assert.Equal(t, "44795sds", sol.Text)
	assert.Equal(t, []string{"createTask"}, a.methods())
}

func TestSolveChallenge(t *testing.T) {
	// without proxy=true
	s, a := serve(t, fast{capSolver{}}, "key=k", map[string][]reply{
		"createTask": {
			ok(`{"errorId":0,"taskId":"id"}`),
		},
		"getTaskResult": {
			ok(`{"errorId":0,"status":"ready","solution":{"cookies":{"cf_clearance":"cf"},"token":"cf","userAgent":"ua"}}`),
		},
	})

	sol, err := s.Solve(t.Context(), captcha.CloudflareChallenge{
		Site: site,
		HTML: []byte("<html></html>"),
	})
	require.NoError(t, err)

	assert.Equal(t, captcha.Solution{
		ID:        `"id"`,
		UserAgent: "ua",
		Cookies: []*http.Cookie{
			{
				Name:  "cf_clearance",
				Value: "cf",
			},
		},
	}, sol)

	a.mu.Lock()
	task := a.calls[0].body["task"].(map[string]any)
	a.mu.Unlock()

	// the cookie only works from the page's IP, so its proxy goes all the same
	assert.Equal(t, site.Proxy, task["proxy"])
}

func TestSolveErrors(t *testing.T) {
	tests := []struct {
		name    string
		replies map[string][]reply
		want    error
		// what the message must hold
		msg       string
		permanent bool
	}{
		{
			name: "bad key with a 4xx",
			replies: map[string][]reply{
				"createTask": {
					{
						status: http.StatusUnauthorized,
						body:   `{"errorId":1,"errorCode":"ERROR_KEY_DENIED_ACCESS","errorDescription":"Wrong account key"}`,
					},
				},
			},
			want:      captcha.ErrBadKey,
			msg:       "ERROR_KEY_DENIED_ACCESS: Wrong account key",
			permanent: true,
		},
		{
			name: "shared code",
			replies: map[string][]reply{
				"createTask": {
					ok(`{"errorId":1,"errorCode":"ERROR_ZERO_BALANCE"}`),
				},
			},
			want:      captcha.ErrNoBalance,
			msg:       "ERROR_ZERO_BALANCE",
			permanent: true,
		},
		{
			name: "unsolvable",
			replies: map[string][]reply{
				"createTask": {
					ok(`{"errorId":0,"taskId":"id"}`),
				},
				"getTaskResult": {
					ok(`{"errorId":1,"errorCode":"ERROR_CAPTCHA_UNSOLVABLE","errorDescription":"Captcha not recognized"}`),
				},
			},
			want: captcha.ErrUnsolvable,
			msg:  "ERROR_CAPTCHA_UNSOLVABLE",
		},
		{
			name: "proxy refused",
			replies: map[string][]reply{
				"createTask": {
					ok(`{"errorId":0,"taskId":"id"}`),
				},
				"getTaskResult": {
					ok(`{"errorId":1,"errorCode":"ERROR_PROXY_CONNECT_REFUSED","errorDescription":"Could not connect to task proxy"}`),
				},
			},
			want:      captcha.ErrProxy,
			msg:       "ERROR_PROXY_CONNECT_REFUSED: Could not connect to task proxy",
			permanent: true,
		},
		{
			name: "unknown code",
			replies: map[string][]reply{
				"createTask": {
					ok(`{"errorId":1,"errorCode":"ERROR_SOMETHING_NEW","errorDescription":"New"}`),
				},
			},
			msg: "ERROR_SOMETHING_NEW: New",
		},
		{
			name: "no code",
			replies: map[string][]reply{
				"createTask": {
					ok(`{"errorId":7}`),
				},
			},
			msg: "errorId 7",
		},
		{
			name: "not json",
			replies: map[string][]reply{
				"createTask": {
					{
						status: http.StatusBadGateway,
						body:   "<html>",
					},
				},
			},
			msg: "createTask answered 502 Bad Gateway",
		},
		{
			name: "no task id",
			replies: map[string][]reply{
				"createTask": {
					ok(`{"errorId":0}`),
				},
			},
			msg: "no taskId",
		},
		{
			name: "null task id",
			replies: map[string][]reply{
				"createTask": {
					ok(`{"errorId":0,"taskId":null}`),
				},
			},
			msg: "no taskId",
		},
		{
			name: "failed",
			replies: map[string][]reply{
				"createTask": {
					ok(`{"errorId":0,"taskId":"id"}`),
				},
				"getTaskResult": {
					ok(`{"errorId":0,"status":"failed"}`),
				},
			},
			want: captcha.ErrUnsolvable,
			msg:  "the task failed",
		},
		{
			name: "no answer",
			replies: map[string][]reply{
				"createTask": {
					ok(`{"errorId":0,"taskId":"id"}`),
				},
				"getTaskResult": {
					ok(`{"errorId":0,"status":"ready","solution":{"token":"wrong field"}}`),
				},
			},
			msg: "no answer",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, _ := serve(t, fast{capSolver{}}, "key=secret-key", tt.replies)

			// through the captcha package, which decides what's permanent
			captcha.Bind("tasks-"+tt.name, s)
			bound, err := captcha.Get("tasks-" + tt.name)
			require.NoError(t, err)

			_, err = bound.Solve(t.Context(), captcha.RecaptchaV2{
				Site:    site,
				SiteKey: "key",
			})
			require.Error(t, err)

			if tt.want != nil {
				assert.ErrorIs(t, err, tt.want)
			}

			assert.ErrorContains(t, err, "test: ")
			assert.ErrorContains(t, err, tt.msg)
			assert.NotContains(t, err.Error(), "secret-key")
			assert.Equal(t, tt.permanent, core.IsPermanent(err))
		})
	}
}

func TestPollErrors(t *testing.T) {
	s, a := serve(t, fast{capSolver{}}, "key=k", map[string][]reply{
		"createTask": {
			ok(`{"errorId":0,"taskId":"id"}`),
		},
		"getTaskResult": {
			{
				status: http.StatusInternalServerError,
			},
			ok(`not json`),
			ok(`{"errorId":0,"status":"ready","solution":{"gRecaptchaResponse":"tok"}}`),
		},
	})

	// the task is paid for, so a failed poll is tried again
	sol, err := s.Solve(t.Context(), captcha.RecaptchaV2{
		Site:    site,
		SiteKey: "key",
	})
	require.NoError(t, err)
	assert.Equal(t, "tok", sol.Token)
	assert.Len(t, a.methods(), 4)

	s, a = serve(t, fast{capSolver{}}, "key=k", map[string][]reply{
		"createTask": {
			ok(`{"errorId":0,"taskId":"id"}`),
		},
		"getTaskResult": {
			{
				status: http.StatusInternalServerError,
			},
		},
	})

	_, err = s.Solve(t.Context(), captcha.RecaptchaV2{
		Site:    site,
		SiteKey: "key",
	})
	assert.ErrorContains(t, err, "getTaskResult answered 500")
	assert.Len(t, a.methods(), 1+maxPollErrors)

	// a service asking to slow down is polled again too
	s, _ = serve(t, fast{capSolver{}}, "key=k", map[string][]reply{
		"createTask": {
			ok(`{"errorId":0,"taskId":"id"}`),
		},
		"getTaskResult": {
			{
				status: http.StatusBadRequest,
				body:   `{"errorId":1,"errorCode":"ERROR_RATE_LIMIT"}`,
			},
			ok(`{"errorId":1,"errorCode":"ERROR_SERVICE_UNAVALIABLE"}`),
			ok(`{"errorId":0,"status":"ready","solution":{"gRecaptchaResponse":"tok"}}`),
		},
	})

	sol, err = s.Solve(t.Context(), captcha.RecaptchaV2{
		Site:    site,
		SiteKey: "key",
	})
	require.NoError(t, err)
	assert.Equal(t, "tok", sol.Token)
}

func TestNotReady(t *testing.T) {
	s, _ := serve(t, fast{capMonster{}}, "key=k", map[string][]reply{
		"createTask": {
			ok(`{"errorId":0,"taskId":7654321}`),
		},
		"getTaskResult": {
			ok(`{"errorId":1,"errorCode":"CAPTCHA_NOT_READY"}`),
			ok(`{"errorId":0,"status":"ready","solution":{"token":"tok"}}`),
		},
	})

	sol, err := s.Solve(t.Context(), captcha.Turnstile{
		Site:    site,
		SiteKey: "key",
	})
	require.NoError(t, err)
	assert.Equal(t, "tok", sol.Token)
}

func TestMaxPolls(t *testing.T) {
	s, a := serve(t, fast{capSolver{}}, "key=k", map[string][]reply{
		"createTask": {
			ok(`{"errorId":0,"taskId":"id"}`),
		},
		"getTaskResult": {
			ok(`{"errorId":0,"status":"processing"}`),
		},
	})

	_, err := s.Solve(t.Context(), captcha.RecaptchaV2{
		Site:    site,
		SiteKey: "key",
	})
	assert.ErrorIs(t, err, captcha.ErrUnsolvable)
	assert.Len(t, a.methods(), 1+maxPolls)
}

func TestSolveCanceled(t *testing.T) {
	s, _ := serve(t, capSolver{}, "key=k", map[string][]reply{
		"createTask": {
			ok(`{"errorId":0,"taskId":"id"}`),
		},
		"getTaskResult": {
			ok(`{"errorId":0,"status":"processing"}`),
		},
	})

	// capSolver waits 3s for the first result
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()

	start := time.Now()
	_, err := s.Solve(ctx, captcha.RecaptchaV2{
		Site:    site,
		SiteKey: "key",
	})
	assert.ErrorIs(t, err, context.DeadlineExceeded)
	assert.Less(t, time.Since(start), time.Second)
}

func TestReport(t *testing.T) {
	s, a := serve(t, twoCaptcha{}, "key=k", map[string][]reply{
		"reportIncorrect": {
			ok(`{"errorId":0,"status":"success"}`),
		},
		"reportCorrect": {
			ok(`{"errorId":1,"errorCode":"ERROR_KEY_DOES_NOT_EXIST"}`),
		},
	})

	task := captcha.RecaptchaV2{
		Site:    site,
		SiteKey: "key",
	}

	require.NoError(t, s.Report(t.Context(), task, captcha.Solution{ID: "72345678901"}, false))
	assert.Equal(t, call{
		method: "reportIncorrect",
		body: map[string]any{
			"clientKey": "k",
			"taskId":    json.Number("72345678901"),
		},
	}, a.last())

	err := s.Report(t.Context(), task, captcha.Solution{ID: "72345678901"}, true)
	assert.ErrorIs(t, err, captcha.ErrBadKey)

	// not a solution of the service
	err = s.Report(t.Context(), task, captcha.Solution{}, false)
	assert.ErrorContains(t, err, "no taskId")

	s, _ = serve(t, capSolver{}, "key=k", nil)
	err = s.Report(t.Context(), task, captcha.Solution{ID: `"id"`}, false)
	assert.ErrorIs(t, err, captcha.ErrUnsupported)
}

func TestOpen(t *testing.T) {
	s, err := open("capsolver", capSolver{}, &url.URL{
		Scheme:   "capsolver",
		RawQuery: "key=k&proxy=true",
	})
	require.NoError(t, err)
	assert.Equal(t, "https://api.capsolver.com", s.api)
	assert.Equal(t, "k", s.key)
	assert.True(t, s.proxy)

	// a host of its own, e.g. a mirror
	s, err = open("capsolver", capSolver{}, &url.URL{
		Scheme:   "capsolver",
		Host:     "api-stable.capsolver.com",
		Path:     "/",
		RawQuery: "key=k",
	})
	require.NoError(t, err)
	assert.Equal(t, "https://api-stable.capsolver.com", s.api)
	assert.False(t, s.proxy)

	for dsn, msg := range map[string]string{
		"capsolver://":                        "no key",
		"capsolver://?key=":                   "no key",
		"capsolver://?key=secret&x=1":         `unknown option "x"`,
		"capsolver://?key=secret&proxy=maybe": "invalid proxy",
		"capsolver://secret@host":             "the key goes in the query",
		"capsolver://host/path?key=secret":    "the key goes in the query",
	} {
		_, err := captcha.Open(dsn)
		assert.ErrorContains(t, err, msg, dsn)
		assert.NotContains(t, err.Error(), "secret", dsn)
	}
}

func TestRegisterPanics(t *testing.T) {
	assert.Panics(t, func() {
		Register("tasks-nil", nil)
	})

	// captcha.Register panics on a scheme taken
	assert.Panics(t, func() {
		Register("capsolver", capSolver{})
	})
}

func TestConformance(t *testing.T) {
	for _, scheme := range []string{
		"twocaptcha",
		"capsolver",
		"capmonster",
		"anticaptcha",
	} {
		t.Run(scheme, func(t *testing.T) {
			captchatest.Run(t, scheme+"://?key=made-up-key")
		})
	}
}
