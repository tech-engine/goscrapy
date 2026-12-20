package captcha

import (
	"cmp"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tech-engine/goscrapy/browser"
	"github.com/tech-engine/goscrapy/browser/browsertest"
	"github.com/tech-engine/goscrapy/pkg/core"
	"github.com/tech-engine/goscrapy/pkg/downloader"
	"github.com/tech-engine/goscrapy/pkg/executor"
	httpnative "github.com/tech-engine/goscrapy/pkg/executor_adapters/http_native"
	"github.com/tech-engine/goscrapy/pkg/worker"
)

// passSolver solves for pass-<n> cookies, its site lets in a request with one and the user agent it
// was solved for
type passSolver struct {
	mu     sync.Mutex
	solves int
	tasks  []Task
	// cookie value to its user agent
	issued map[string]string
	// when set, a solve waits until it's closed
	hold chan struct{}
	err  error
	// solves with its own user agent, not the page's
	own string
	// the site rejects every cookie
	reject bool
	// the first request to /cf/slow closes slow and is held until release is closed
	slow    chan struct{}
	release chan struct{}
}

func newPassSolver(t *testing.T) (*passSolver, string) {
	s := &passSolver{
		issued: make(map[string]string),
	}

	name := "clearance_" + strings.ToLower(t.Name())
	Bind(name, s)

	return s, name
}

func (s *passSolver) Solve(ctx context.Context, t Task) (Solution, error) {
	var (
		site Site
		name string
	)

	switch t := t.(type) {
	case CloudflareChallenge:
		site, name = t.Site, "cf_clearance"
	case AWSWAF:
		site, name = t.Site, "aws-waf-token"
	default:
		return Solution{}, fmt.Errorf("%w %s", ErrUnsupported, t.Kind())
	}

	s.mu.Lock()
	s.solves++
	n := s.solves
	s.tasks = append(s.tasks, t)
	hold, err, own := s.hold, s.err, s.own
	s.mu.Unlock()

	if hold != nil {
		select {
		case <-hold:
		case <-ctx.Done():
			return Solution{}, ctx.Err()
		}
	}

	if err != nil {
		return Solution{}, err
	}

	ua := cmp.Or(own, site.UserAgent, "solver-agent")
	value := fmt.Sprintf("pass-%d", n)
	s.issue(value, ua)

	return Solution{
		Cookies: []*http.Cookie{
			{
				Name:   name,
				Value:  value,
				Domain: "example.com",
				Path:   "/",
			},
		},
		UserAgent: ua,
	}, nil
}

func (s *passSolver) issue(value, ua string) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.issued[value] = ua
}

func (s *passSolver) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.solves
}

// lets says the site lets in a request with the cookie value and user agent
func (s *passSolver) lets(value, ua string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	ok := s.issued[value] == ua && ua != ""

	return ok && !s.reject
}

// serve is a site with a Cloudflare challenge on /cf/ and an AWS WAF one on /aws/. A request let in
// gets back its cookies and body, on /cf/renew it also gets a new cookie.
func (s *passSolver) serve(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	slow, release := s.slow, s.release
	if r.URL.Path == "/cf/slow" {
		s.slow = nil
	}
	s.mu.Unlock()

	if r.URL.Path == "/cf/slow" && slow != nil {
		close(slow)
		<-release
	}

	name := "cf_clearance"
	if strings.HasPrefix(r.URL.Path, "/aws/") {
		name = "aws-waf-token"
	}

	if c, err := r.Cookie(name); err == nil && s.lets(c.Value, r.UserAgent()) {
		if r.URL.Path == "/cf/renew" {
			s.issue("renewed", r.UserAgent())
			http.SetCookie(w, &http.Cookie{
				Name:  name,
				Value: "renewed",
			})
		}

		body, _ := io.ReadAll(r.Body)
		fmt.Fprintf(w, "%s|%s", r.Header.Get("Cookie"), body)

		return
	}

	if name == "cf_clearance" {
		w.Header().Set("Cf-Mitigated", "challenge")
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(http.StatusForbidden)
		io.WriteString(w, cloudflarePage)

		return
	}

	w.Header().Set("X-Amzn-Waf-Action", "challenge")

	// net/http leaves the body gzipped when the spider set Accept-Encoding itself
	if r.Header.Get("Accept-Encoding") == "gzip" {
		w.Header().Set("Content-Encoding", "gzip")
		w.WriteHeader(http.StatusAccepted)

		gz := gzip.NewWriter(w)
		io.WriteString(gz, awsPage)
		gz.Close()

		return
	}

	w.WriteHeader(http.StatusAccepted)
	io.WriteString(w, awsPage)
}

// inMemory is a downloader that serves requests with a handler, without a network
type inMemory http.HandlerFunc

func (h inMemory) RoundTrip(req *http.Request) (*http.Response, error) {
	// a server always gives its handler a body
	in := req
	if in.Body == nil {
		in = req.Clone(req.Context())
		in.Body = http.NoBody
	}

	rec := httptest.NewRecorder()
	h(rec, in)

	in.Body.Close()

	resp := rec.Result()
	resp.Request = req

	return resp, nil
}

// newClearance returns a fake solver, and a Clearance using it in front of its site
func newClearance(t *testing.T) (*passSolver, http.RoundTripper) {
	s, name := newPassSolver(t)

	return s, Clearance(ClearanceOpts{
		Solver: name,
	})(inMemory(s.serve))
}

// newRequest is a spider's request, through proxy when it's set
func newRequest(t *testing.T, method, path, proxy string, body io.Reader) *http.Request {
	req, err := http.NewRequestWithContext(t.Context(), method, "https://example.com"+path, body)
	require.NoError(t, err)

	req.Header.Set("User-Agent", "spider-agent")

	if proxy == "" {
		return req
	}

	return req.WithContext(core.InjectCtxValue(req.Context(), "GOSProxy", proxy))
}

const proxy = "http://user:pass@proxy:8080"

// passed checks the site let the request in and returns the body
func passed(t *testing.T, resp *http.Response, err error) string {
	t.Helper()

	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode)

	defer resp.Body.Close()

	b, err := io.ReadAll(resp.Body)
	require.NoError(t, err)

	return string(b)
}

// outcome is a round trip's result, sent from a goroutine for the test to check
type outcome struct {
	resp *http.Response
	err  error
}

func roundTrip(rt http.RoundTripper, req *http.Request) outcome {
	resp, err := rt.RoundTrip(req)

	return outcome{
		resp: resp,
		err:  err,
	}
}

func TestClearance(t *testing.T) {
	t.Run("Cloudflare", func(t *testing.T) {
		s, rt := newClearance(t)

		req := newRequest(t, http.MethodGet, "/cf/a", proxy, nil)
		req.Header.Set("Cookie", "own=1; cf_clearance=stale")

		resp, err := rt.RoundTrip(req)
		assert.Equal(t, "own=1; cf_clearance=pass-1|", passed(t, resp, err))

		// the spider's request isn't changed
		assert.Equal(t, "own=1; cf_clearance=stale", req.Header.Get("Cookie"))

		assert.Equal(t, []Task{
			CloudflareChallenge{
				Site: Site{
					URL:       "https://example.com/cf/a",
					UserAgent: "spider-agent",
					Proxy:     proxy,
				},
				HTML: []byte(cloudflarePage),
			},
		}, s.tasks)

		// the session's next request is sent with it, without a solve
		resp, err = rt.RoundTrip(newRequest(t, http.MethodGet, "/cf/b", proxy, nil))
		assert.Equal(t, "cf_clearance=pass-1|", passed(t, resp, err))
		assert.Equal(t, 1, s.count())
	})

	t.Run("AWS", func(t *testing.T) {
		s, rt := newClearance(t)

		req := newRequest(t, http.MethodGet, "/aws/a", "", nil)
		req.Header.Set("Accept-Encoding", "gzip")

		resp, err := rt.RoundTrip(req)
		assert.Equal(t, "aws-waf-token=pass-1|", passed(t, resp, err))

		assert.Equal(t, []Task{
			AWSWAF{
				Site: Site{
					URL:       "https://example.com/aws/a",
					UserAgent: "spider-agent",
				},
				Key:             "AQIDAHjc",
				IV:              "CgAGVTNd",
				Context:         "qoJYgnKs",
				ChallengeScript: "https://abc.us-east-1.token.awswaf.com/abc/def/challenge.js",
				CaptchaScript:   "https://example.com/abc/def/captcha.js",
			},
		}, s.tasks)
	})

	t.Run("UserAgent", func(t *testing.T) {
		s, rt := newClearance(t)

		// a request without a user agent uses the solver's
		req := newRequest(t, http.MethodGet, "/cf/a", proxy, nil)
		req.Header.Del("User-Agent")

		resp, err := rt.RoundTrip(req)
		passed(t, resp, err)

		// the session's requests are sent with the clearance's user agent, not their own
		req = newRequest(t, http.MethodGet, "/cf/b", proxy, nil)
		req.Header.Set("User-Agent", "other-agent")

		resp, err = rt.RoundTrip(req)
		passed(t, resp, err)
		assert.Equal(t, 1, s.count())
	})

	t.Run("SolverAgent", func(t *testing.T) {
		s, rt := newClearance(t)
		s.own = "solver-agent"

		// the service solved with its own, the request's would be refused
		resp, err := rt.RoundTrip(newRequest(t, http.MethodGet, "/aws/a", "", nil))
		passed(t, resp, err)
		assert.Equal(t, 1, s.count())
	})

	t.Run("NoProxy", func(t *testing.T) {
		s, rt := newClearance(t)

		_, err := rt.RoundTrip(newRequest(t, http.MethodGet, "/cf/a", "", nil))
		assert.ErrorIs(t, err, ErrInvalidTask)
		assert.ErrorContains(t, err, "req.Proxy")
		assert.True(t, core.IsPermanent(err))
		assert.Zero(t, s.count())
	})

	t.Run("Body", func(t *testing.T) {
		_, rt := newClearance(t)

		resp, err := rt.RoundTrip(newRequest(t, http.MethodPost, "/cf/a", proxy, strings.NewReader("a=1")))
		assert.Equal(t, "cf_clearance=pass-1|a=1", passed(t, resp, err))
	})

	t.Run("BodyOnce", func(t *testing.T) {
		s, rt := newClearance(t)

		req := newRequest(t, http.MethodPost, "/cf/a", proxy, io.NopCloser(strings.NewReader("a=1")))
		require.Nil(t, req.GetBody)

		// the body can't be sent again, so the spider gets the challenge
		resp, err := rt.RoundTrip(req)
		require.NoError(t, err)
		defer resp.Body.Close()

		assert.Equal(t, http.StatusForbidden, resp.StatusCode)

		b, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		assert.Equal(t, cloudflarePage, string(b))
		assert.Zero(t, s.count())
	})

	t.Run("StillChallenged", func(t *testing.T) {
		s, rt := newClearance(t)
		s.reject = true

		_, err := rt.RoundTrip(newRequest(t, http.MethodGet, "/cf/a", proxy, nil))
		assert.ErrorContains(t, err, "still a cloudflare_challenge")
		assert.True(t, core.IsPermanent(err))

		// the session's next challenge fails without another solve
		_, err = rt.RoundTrip(newRequest(t, http.MethodGet, "/cf/b", proxy, nil))
		assert.ErrorContains(t, err, "still a cloudflare_challenge")
		assert.Equal(t, 1, s.count())
	})

	t.Run("Failed", func(t *testing.T) {
		s, rt := newClearance(t)
		s.err = fmt.Errorf("%w, ERROR_CAPTCHA_UNSOLVABLE", ErrUnsolvable)

		for range 2 {
			_, err := rt.RoundTrip(newRequest(t, http.MethodGet, "/cf/a", proxy, nil))
			assert.ErrorIs(t, err, ErrUnsolvable)
			assert.True(t, core.IsPermanent(err))
		}

		assert.Equal(t, 1, s.count())
	})

	t.Run("Sessions", func(t *testing.T) {
		s, rt := newClearance(t)

		resp, err := rt.RoundTrip(newRequest(t, http.MethodGet, "/cf/a", proxy, nil))
		passed(t, resp, err)

		// a clearance isn't shared by another jar, proxy or downloader
		others := []func(*http.Request) *http.Request{
			func(req *http.Request) *http.Request {
				return req.WithContext(core.InjectCtxValue(req.Context(), "GOSCookieJarKey", "other"))
			},
			func(req *http.Request) *http.Request {
				return req.WithContext(core.InjectCtxValue(req.Context(), "GOSProxy", "http://user:other@proxy:8080"))
			},
			func(req *http.Request) *http.Request {
				return req.WithContext(core.InjectCtxValue(req.Context(), "GOSDownloader", "other"))
			},
		}

		for i, other := range others {
			resp, err := rt.RoundTrip(other(newRequest(t, http.MethodGet, "/cf/a", proxy, nil)))
			assert.Equal(t, fmt.Sprintf("cf_clearance=pass-%d|", i+2), passed(t, resp, err))
		}

		assert.Equal(t, 4, s.count())
	})

	t.Run("Renewed", func(t *testing.T) {
		_, rt := newClearance(t)

		resp, err := rt.RoundTrip(newRequest(t, http.MethodGet, "/cf/renew", proxy, nil))
		passed(t, resp, err)

		resp, err = rt.RoundTrip(newRequest(t, http.MethodGet, "/cf/a", proxy, nil))
		assert.Equal(t, "cf_clearance=renewed|", passed(t, resp, err))
	})
}

// waiters counts the requests waiting for a solve
func waiters(rt http.RoundTripper) int {
	c := rt.(*clearance)

	c.mu.Lock()
	defer c.mu.Unlock()

	var n int
	for _, s := range c.sessions {
		s.mu.Lock()
		if s.solving != nil {
			n += s.solving.waiters
		}
		s.mu.Unlock()
	}

	return n
}

func TestClearanceSolvesOnce(t *testing.T) {
	s, rt := newClearance(t)
	s.hold = make(chan struct{})

	done := make(chan outcome, 5)
	for i := range 5 {
		go func() {
			done <- roundTrip(rt, newRequest(t, http.MethodGet, fmt.Sprintf("/cf/%d", i), proxy, nil))
		}()
	}

	require.Eventually(t, func() bool {
		return waiters(rt) == 5
	}, 5*time.Second, time.Millisecond)

	close(s.hold)

	for range 5 {
		o := <-done
		assert.Equal(t, "cf_clearance=pass-1|", passed(t, o.resp, o.err))
	}

	assert.Equal(t, 1, s.count())
}

func TestClearanceWaitersLeave(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, rt := newClearance(t)
		s.hold = make(chan struct{})

		// the first request leaves, the solve goes on for the second
		ctx, cancel := context.WithCancel(t.Context())

		first := make(chan outcome)
		go func() {
			req := newRequest(t, http.MethodGet, "/cf/a", proxy, nil)
			first <- roundTrip(rt, req.WithContext(core.InjectCtxValue(ctx, "GOSProxy", proxy)))
		}()

		synctest.Wait()
		require.Equal(t, 1, waiters(rt))

		second := make(chan outcome)
		go func() {
			second <- roundTrip(rt, newRequest(t, http.MethodGet, "/cf/b", proxy, nil))
		}()

		synctest.Wait()
		require.Equal(t, 2, waiters(rt))

		cancel()
		assert.ErrorIs(t, (<-first).err, context.Canceled)

		close(s.hold)

		o := <-second
		assert.Equal(t, "cf_clearance=pass-1|", passed(t, o.resp, o.err))

		// the last to leave cancels the solve, that isn't kept as a failure
		s.mu.Lock()
		s.hold = make(chan struct{})
		s.mu.Unlock()

		other := "http://user:new@proxy:8080"
		ctx, cancel = context.WithCancel(t.Context())

		go func() {
			req := newRequest(t, http.MethodGet, "/cf/c", "", nil)
			first <- roundTrip(rt, req.WithContext(core.InjectCtxValue(ctx, "GOSProxy", other)))
		}()

		// the solver holds the task
		synctest.Wait()
		require.Equal(t, 1, waiters(rt))
		require.Equal(t, 2, s.count())

		cancel()
		assert.ErrorIs(t, (<-first).err, context.Canceled)

		// the canceled solve is over
		synctest.Wait()

		s.mu.Lock()
		s.hold = nil
		s.mu.Unlock()

		resp, err := rt.RoundTrip(newRequest(t, http.MethodGet, "/cf/c", other, nil))
		assert.Equal(t, "cf_clearance=pass-3|", passed(t, resp, err))
	})
}

func TestClearanceNewer(t *testing.T) {
	s, rt := newClearance(t)

	resp, err := rt.RoundTrip(newRequest(t, http.MethodGet, "/cf/a", proxy, nil))
	passed(t, resp, err)

	// pass-1 stops working while a request sent with it is held
	entered := make(chan struct{})
	release := make(chan struct{})

	s.mu.Lock()
	s.slow = entered
	s.release = release
	s.mu.Unlock()

	slow := make(chan outcome)
	go func() {
		slow <- roundTrip(rt, newRequest(t, http.MethodGet, "/cf/slow", proxy, nil))
	}()

	<-entered

	s.mu.Lock()
	delete(s.issued, "pass-1")
	s.mu.Unlock()

	resp, err = rt.RoundTrip(newRequest(t, http.MethodGet, "/cf/b", proxy, nil))
	assert.Equal(t, "cf_clearance=pass-2|", passed(t, resp, err))

	// it's challenged with pass-1, pass-2 is newer, so it's sent again without a solve
	close(release)

	o := <-slow
	assert.Equal(t, "cf_clearance=pass-2|", passed(t, o.resp, o.err))
	assert.Equal(t, 2, s.count())
}

func TestClearanceTimes(t *testing.T) {
	cases := []struct {
		name string
		opts ClearanceOpts
		want ClearanceOpts
	}{
		{
			name: "defaults",
			want: ClearanceOpts{
				SolveTimeout: defaultSolveTimeout,
				Cooldown:     defaultCooldown,
				SessionIdle:  defaultSessionIdle,
			},
		},
		{
			name: "opts",
			opts: ClearanceOpts{
				SolveTimeout: time.Second,
				Cooldown:     2 * time.Second,
				SessionIdle:  3 * time.Second,
			},
			want: ClearanceOpts{
				SolveTimeout: time.Second,
				Cooldown:     2 * time.Second,
				SessionIdle:  3 * time.Second,
			},
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s, name := newPassSolver(t)
				s.hold = make(chan struct{})

				c.opts.Solver = name
				rt := Clearance(c.opts)(inMemory(s.serve))

				// the solve runs out of time
				start := time.Now()

				_, err := rt.RoundTrip(newRequest(t, http.MethodGet, "/cf/a", proxy, nil))
				assert.ErrorIs(t, err, context.DeadlineExceeded)
				assert.Equal(t, c.want.SolveTimeout, time.Since(start))

				s.mu.Lock()
				s.hold = nil
				s.mu.Unlock()

				// the failure is kept for the cooldown
				time.Sleep(c.want.Cooldown / 2)

				_, err = rt.RoundTrip(newRequest(t, http.MethodGet, "/cf/a", proxy, nil))
				assert.ErrorIs(t, err, context.DeadlineExceeded)
				assert.Equal(t, 1, s.count())

				time.Sleep(c.want.Cooldown / 2)

				resp, err := rt.RoundTrip(newRequest(t, http.MethodGet, "/cf/a", proxy, nil))
				passed(t, resp, err)
				assert.Equal(t, 2, s.count())

				// a new session drops the ones unused for longer than SessionIdle
				sessions := func(proxy string) int {
					resp, err := rt.RoundTrip(newRequest(t, http.MethodGet, "/cf/a", proxy, nil))
					passed(t, resp, err)

					cl := rt.(*clearance)

					cl.mu.Lock()
					defer cl.mu.Unlock()

					return len(cl.sessions)
				}

				time.Sleep(c.want.SessionIdle)
				assert.Equal(t, 2, sessions("http://user:b@proxy:8080"))

				time.Sleep(time.Second)
				assert.Equal(t, 2, sessions("http://user:c@proxy:8080"))
			})
		})
	}
}

func TestClearanceRenders(t *testing.T) {
	s, name := newPassSolver(t)

	srv := browsertest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(srv.Close)

	p, err := browser.Open("cdp://local")
	require.NoError(t, err)
	t.Cleanup(func() {
		p.Close()
	})

	router, err := downloader.NewRouter(http.DefaultTransport, map[string]http.RoundTripper{
		"browser": p,
	})
	require.NoError(t, err)

	adapter, err := httpnative.NewAdapter(&httpnative.Config{
		Client: &http.Client{
			Transport: Clearance(ClearanceOpts{
				Solver: name,
			})(router),
		},
	})
	require.NoError(t, err)

	exec, err := executor.New(&executor.Config{
		Adapter: adapter,
	})
	require.NoError(t, err)

	get := func(req *core.Request) core.IResponseReader {
		resp := worker.NewResponse()
		require.NoError(t, exec.Execute(req.Context(t.Context()), resp))

		return resp
	}

	header := http.Header{
		"User-Agent": {"spider-agent"},
	}

	resp := get((&core.Request{}).Url(srv.URL + "/aws/a").Header(header.Clone()))
	assert.Equal(t, http.StatusOK, resp.StatusCode())

	// a render with the same jar, proxy and host isn't given the clearance, its challenge is left to
	// the page
	spec := browser.Steps().BlockURL("https://*.awswaf.com/*")
	resp = get(spec.Render((&core.Request{}).Url(srv.URL + "/aws/b").Header(header.Clone())))

	_, rendered := browser.ResultFrom(resp)
	assert.True(t, rendered)
	assert.Equal(t, http.StatusAccepted, resp.StatusCode())
	assert.Equal(t, 1, s.count())
}

func TestWithPass(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "https://example.com/", nil)
	req.Header = nil

	// a request with a nil Header gets a new one, its own stays nil
	out := with(req, req.Body, &pass{
		cookies: []*http.Cookie{
			{
				Name:  "a",
				Value: "1",
			},
		},
		userAgent: "agent",
	})

	assert.Equal(t, "a=1", out.Header.Get("Cookie"))
	assert.Equal(t, "agent", out.Header.Get("User-Agent"))
	assert.Nil(t, req.Header)

	// without a pass it's the request itself
	assert.Same(t, req, with(req, req.Body, nil))
}
