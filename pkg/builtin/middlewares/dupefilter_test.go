package middlewares

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tech-engine/goscrapy/pkg/core"
	"github.com/tech-engine/goscrapy/pkg/executor"
	"golang.org/x/crypto/blake2b"
)

type testCase struct {
	Name,
	Method string
	Header   http.Header
	Body     io.Reader
	mayBlock bool
}

func handler(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(http.StatusOK)
}

func TestDupeFilter(t *testing.T) {

	// Set our custom transport middleware
	client := &http.Client{
		Transport: DupeFilter()(http.DefaultTransport),
	}

	testServer := httptest.NewServer(http.HandlerFunc(handler))

	testCases := []testCase{
		{
			Name:   "test1",
			Method: "GET",
			Header: http.Header{
				"X-test": []string{"test_val_1"},
			},
			mayBlock: true,
		},
		{
			Name:   "test2",
			Method: "GET",
			Header: http.Header{
				"X-test": []string{"test_val_2"},
			},
			Body: nil,
		},
		{
			Name:   "test3",
			Method: "GET",
			Header: http.Header{
				"X-test": []string{"test_val_1"},
			},
			Body:     nil,
			mayBlock: true,
		},
		{
			Name:   "test4",
			Method: "POST",
			Header: http.Header{
				"X-test-another": []string{"test_val_1"},
			},
			Body:     strings.NewReader("hello"),
			mayBlock: true,
		},
		{
			Name:   "test5",
			Method: "PATCH",
			Header: http.Header{
				"X-test-another": []string{"test_val_1"},
			},
			Body: strings.NewReader("hello"),
		},
		{
			Name:   "test6",
			Method: "POST",
			Header: http.Header{
				"X-test-another": []string{"test_val_1"},
			},
			Body:     strings.NewReader("hello"),
			mayBlock: true,
		},
		{
			Name:   "test7",
			Method: "POST",
			Header: http.Header{
				"X-test-another": []string{"test_val_1"},
			},
			Body: strings.NewReader("hello1"),
		},
	}

	expectedPassCases := 5
	actualPassCases := 0

	var m sync.Mutex
	for _, tc := range testCases {
		func() {

			t.Run(tc.Method, func(t *testing.T) {
				t.Parallel()
				req, err := http.NewRequest(tc.Method, testServer.URL, tc.Body)

				assert.Nil(t, err, "error creating http request", tc.Name)

				req.Header = tc.Header

				resp, err := client.Do(req)
				if tc.mayBlock && err != nil {
					assert.ErrorIs(t, err, ErrDupeFilterBlocked, fmt.Sprintf("http request %s not blocked", tc.Name))
				}

				if resp != nil {
					assert.Equal(t, 200, resp.StatusCode, "statuscode 200 expected")
					m.Lock()
					defer m.Unlock()
					actualPassCases++
				}

			})
		}()

	}

	t.Cleanup(func() {
		assert.Equal(t, expectedPassCases, actualPassCases, fmt.Sprintf("expected pass cases %d not equal to actual pass cases %d", expectedPassCases, actualPassCases))
		testServer.Close()
	})

}

func TestFingerprintRouting(t *testing.T) {
	fp := func(ctx context.Context) [32]byte {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://example.com/a", nil)
		require.NoError(t, err)
		key, err := generateRequestFingerprint(req)
		require.NoError(t, err)
		return key
	}
	with := func(key string, val any) [32]byte {
		return fp(core.InjectCtxValue(t.Context(), key, val))
	}

	plain := fp(t.Context())
	assert.Equal(t, blake2b.Sum256([]byte("GETexample.com/a")), plain, "plain requests keep their key")
	assert.Equal(t, plain, with("GOSDownloader", "default"))
	assert.Equal(t, plain, with("GOSProxy", "http://proxy:8080"), "the proxy doesn't change the page")
	assert.NotEqual(t, plain, with("GOSDownloader", "stealth"))

	spec := with("GOSHints", map[string]string{"browser.spec": "a"})
	assert.NotEqual(t, plain, spec)
	assert.NotEqual(t, spec, with("GOSHints", map[string]string{"browser.spec": "b"}))
	assert.Equal(t,
		with("GOSHints", map[string]string{"a": "1", "b": "2", "c": "3"}),
		with("GOSHints", map[string]string{"c": "3", "b": "2", "a": "1"}),
	)

	// another jar is another session
	jar := with("GOSCookieJarKey", "account1")
	assert.NotEqual(t, plain, jar)
	assert.NotEqual(t, jar, with("GOSCookieJarKey", "account2"))
	assert.Equal(t, plain, with("GOSCookieJarKey", ""))
}

type adapterFunc func(core.IResponseWriter, *http.Request) error

func (f adapterFunc) Do(res core.IResponseWriter, req *http.Request) error { return f(res, req) }

// the engine's key, Request.Fingerprint, is this middleware's key for the request the executor sends,
// so a store keeps its keys either way
func TestFingerprintMatchesRequest(t *testing.T) {
	var sent *http.Request
	exec, err := executor.New(&executor.Config{
		Adapter: adapterFunc(func(_ core.IResponseWriter, req *http.Request) error {
			sent = req
			return nil
		}),
	})
	require.NoError(t, err)

	newRequest := func(u string) *core.Request {
		return (&core.Request{}).Url(u)
	}

	for name, req := range map[string]*core.Request{
		"plain":          newRequest("http://example.com/a"),
		"no method":      {URL: newRequest("http://example.com/a?b=1&a=2").URL},
		"escaped path":   newRequest("http://example.com/a%2Fb/c%20d?q=x%26y"),
		"post with body": newRequest("http://example.com/form").Method("POST").Body("a=1&b=2"),
		"headers": newRequest("http://example.com/a").
			AddHeader("X-B", "2").AddHeader("X-A", "1").AddHeader("X-A", "0"),
		"routing": newRequest("http://example.com/a").
			Downloader("Stealth").Hint("b", "2").Hint("a", "1").CookieJar("account1"),
	} {
		t.Run(name, func(t *testing.T) {
			want, err := req.Fingerprint()
			require.NoError(t, err)

			require.NoError(t, exec.Execute(req, nil))
			got, err := generateRequestFingerprint(sent)
			require.NoError(t, err)
			assert.Equal(t, want, got)
		})
	}
}
