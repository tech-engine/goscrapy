package middlewares

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tech-engine/goscrapy/pkg/core"
	"github.com/tech-engine/goscrapy/pkg/middlewaremanager"
)

// retryTrackedBody records bytes read and whether it was closed
type retryTrackedBody struct {
	io.Reader
	read   atomic.Int64
	closed atomic.Bool
}

func (b *retryTrackedBody) Read(p []byte) (int, error) {
	n, err := b.Reader.Read(p)
	b.read.Add(int64(n))
	return n, err
}

func (b *retryTrackedBody) Close() error {
	b.closed.Store(true)
	return nil
}

// retryStubTransport returns status with a tracked body for every request
type retryStubTransport struct {
	status      int
	size        int // body size, small body if 0
	bodies      []*retryTrackedBody
	sent        []string
	onRoundTrip func()
}

func (s *retryStubTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Body != nil {
		b, _ := io.ReadAll(req.Body)
		s.sent = append(s.sent, string(b))
	}
	data := "body"
	if s.size > 0 {
		data = strings.Repeat("x", s.size)
	}
	body := &retryTrackedBody{Reader: strings.NewReader(data)}
	s.bodies = append(s.bodies, body)
	if s.onRoundTrip != nil {
		s.onRoundTrip()
	}
	return &http.Response{StatusCode: s.status, Body: body, ContentLength: int64(len(data)), Request: req}, nil
}

func retry500Handler(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(http.StatusInternalServerError)
}

func TestRetry(t *testing.T) {

	var (
		expectedRetryCnt uint8 = 3
		actualRetryCnt   uint8
	)

	client := &http.Client{
		Transport: Retry(RetryOpts{
			MaxRetries: expectedRetryCnt,
			Cb: func(r *http.Request, retry uint8) bool {
				actualRetryCnt = retry
				return true
			},
		})(http.DefaultTransport),
	}

	testServer := httptest.NewServer(http.HandlerFunc(retry500Handler))

	req, err := http.NewRequest("GET", testServer.URL, nil)

	assert.Nil(t, err, "error creating http request")

	resp, err := client.Do(req)

	assert.Nil(t, err, "error making request")

	resp.Body.Close()

	assert.Equal(t, expectedRetryCnt, actualRetryCnt)
	testServer.Close()
}

func TestRetryWithCb(t *testing.T) {

	var (
		retryCnt         uint8 = 3
		expectedRetryCnt uint8 = 3
		actualRetryCnt   uint8
	)

	client := &http.Client{
		Transport: Retry(RetryOpts{
			MaxRetries: retryCnt,
			Cb: func(r *http.Request, retry uint8) bool {
				actualRetryCnt = retry
				return retry <= 1
			},
		})(http.DefaultTransport),
	}

	testServer := httptest.NewServer(http.HandlerFunc(retry500Handler))

	req, err := http.NewRequest("GET", testServer.URL, nil)

	assert.Nil(t, err, "error creating http request")

	resp, err := client.Do(req)

	assert.Nil(t, err, "error making request")

	resp.Body.Close()

	assert.Less(t, actualRetryCnt, expectedRetryCnt)
	testServer.Close()
}

func TestRetryWithHttpCodes(t *testing.T) {

	var (
		retryCnt         uint8 = 3
		expectedRetryCnt uint8 = 0
		actualRetryCnt   uint8
	)

	client := &http.Client{
		Transport: Retry(RetryOpts{
			MaxRetries: retryCnt,
			Codes:      []uint16{467},
			Cb: func(r *http.Request, retry uint8) bool {
				actualRetryCnt = retry
				return true
			},
		})(http.DefaultTransport),
	}

	testServer := httptest.NewServer(http.HandlerFunc(retry500Handler))

	req, err := http.NewRequest("GET", testServer.URL, nil)

	assert.Nil(t, err, "error creating http request")

	resp, err := client.Do(req)

	assert.Nil(t, err, "error making request")

	resp.Body.Close()

	assert.Equal(t, expectedRetryCnt, actualRetryCnt)
	testServer.Close()
}

func TestRetryClosesDiscardedBodies(t *testing.T) {
	stub := &retryStubTransport{status: http.StatusServiceUnavailable}
	rt := Retry(RetryOpts{
		MaxRetries: 3,
		Codes:      []uint16{http.StatusServiceUnavailable},
		BaseDelay:  time.Millisecond,
	})(stub)

	req, err := http.NewRequest("GET", "http://example.com", nil)
	assert.Nil(t, err, "error creating http request")

	resp, err := rt.RoundTrip(req)

	assert.Nil(t, err, "error making request")
	assert.Len(t, stub.bodies, 4, "expected 1 attempt + 3 retries")

	for i, body := range stub.bodies[:3] {
		assert.True(t, body.closed.Load(), "discarded body %d must be closed", i)
		assert.EqualValues(t, 4, body.read.Load(), "discarded body %d must be drained", i)
	}

	// final response belongs to the caller, must stay open
	assert.Same(t, stub.bodies[3], resp.Body)
	assert.False(t, stub.bodies[3].closed.Load(), "returned body must not be closed")
}

func TestRetryClosesBodyOnContextCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// cancel after the first response so retry exits during backoff
	stub := &retryStubTransport{status: http.StatusServiceUnavailable, onRoundTrip: cancel}
	rt := Retry(RetryOpts{
		MaxRetries: 3,
		Codes:      []uint16{http.StatusServiceUnavailable},
		BaseDelay:  time.Hour,
	})(stub)

	req, err := http.NewRequestWithContext(ctx, "GET", "http://example.com", nil)
	assert.Nil(t, err, "error creating http request")

	resp, err := rt.RoundTrip(req)

	assert.Nil(t, resp)
	assert.ErrorIs(t, err, context.Canceled)
	assert.Len(t, stub.bodies, 1)
	assert.True(t, stub.bodies[0].closed.Load(), "body must be closed when retry gives up on cancel")
}

func TestRetrySkipsDrainOfLargeBody(t *testing.T) {
	stub := &retryStubTransport{status: http.StatusServiceUnavailable, size: retryMaxDrainBytes + 1}
	rt := Retry(RetryOpts{
		MaxRetries: 1,
		Codes:      []uint16{http.StatusServiceUnavailable},
		BaseDelay:  time.Millisecond,
	})(stub)

	req, err := http.NewRequest("GET", "http://example.com", nil)
	assert.Nil(t, err, "error creating http request")

	resp, err := rt.RoundTrip(req)

	assert.Nil(t, err, "error making request")
	assert.Len(t, stub.bodies, 2)
	assert.True(t, stub.bodies[0].closed.Load(), "discarded body must be closed")
	assert.Zero(t, stub.bodies[0].read.Load(), "body larger than the drain limit must not be read")
	assert.Same(t, stub.bodies[1], resp.Body)
}

func TestRetryReplaysBody(t *testing.T) {
	stub := &retryStubTransport{status: http.StatusServiceUnavailable}
	rt := Retry(RetryOpts{
		MaxRetries: 2,
		Codes:      []uint16{http.StatusServiceUnavailable},
		BaseDelay:  time.Millisecond,
	})(stub)

	req, err := http.NewRequest("POST", "http://example.com", strings.NewReader(`{"page":1}`))
	assert.Nil(t, err, "error creating http request")

	_, err = rt.RoundTrip(req)

	assert.Nil(t, err, "error making request")
	assert.Equal(t, []string{`{"page":1}`, `{"page":1}`, `{"page":1}`}, stub.sent)
}

func TestRetryPerRequestMaxRetries(t *testing.T) {
	stub := &retryStubTransport{status: http.StatusServiceUnavailable}
	rt := Retry(RetryOpts{
		MaxRetries: 3,
		Codes:      []uint16{http.StatusServiceUnavailable},
		BaseDelay:  time.Millisecond,
	})(stub)

	ctx := core.InjectCtxValue(context.Background(), "GOSMaxRetries", uint8(1))
	req, err := http.NewRequestWithContext(ctx, "GET", "http://example.com", nil)
	assert.Nil(t, err, "error creating http request")

	_, err = rt.RoundTrip(req)

	assert.Nil(t, err, "error making request")
	assert.Len(t, stub.bodies, 2)
}

func TestRetryStopsOnPermanentError(t *testing.T) {
	for _, tc := range []struct {
		err   error
		calls int
	}{
		{errors.New("boom"), 4},
		{core.Permanent(errors.New("boom")), 1},
	} {
		var calls int
		rt := Retry(RetryOpts{MaxRetries: 3, BaseDelay: time.Millisecond})(middlewaremanager.MiddlewareFunc(func(*http.Request) (*http.Response, error) {
			calls++
			return nil, tc.err
		}))

		req, err := http.NewRequest("GET", "http://example.com", nil)
		assert.Nil(t, err, "error creating http request")

		_, err = rt.RoundTrip(req)

		assert.ErrorIs(t, err, tc.err)
		assert.Equal(t, tc.calls, calls, tc.err)
	}
}

func TestRetrySendsNonReplayableBodyOnce(t *testing.T) {
	stub := &retryStubTransport{status: http.StatusServiceUnavailable}
	rt := Retry(RetryOpts{
		MaxRetries: 3,
		Codes:      []uint16{http.StatusServiceUnavailable},
		BaseDelay:  time.Millisecond,
	})(stub)

	req, err := http.NewRequest("POST", "http://example.com", io.NopCloser(strings.NewReader("payload")))
	assert.Nil(t, err, "error creating http request")

	resp, err := rt.RoundTrip(req)

	assert.Nil(t, err, "error making request")
	assert.Len(t, stub.bodies, 1)
	assert.Equal(t, http.StatusServiceUnavailable, resp.StatusCode)
}

func TestRetryReusesConnection(t *testing.T) {
	var newConns atomic.Int32

	testServer := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		io.WriteString(w, strings.Repeat("x", 1024))
	}))
	testServer.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			newConns.Add(1)
		}
	}
	testServer.Start()
	defer testServer.Close()

	transport := http.DefaultTransport.(*http.Transport).Clone()
	defer transport.CloseIdleConnections()

	client := &http.Client{
		Transport: Retry(RetryOpts{
			MaxRetries: 3,
			Codes:      []uint16{http.StatusServiceUnavailable},
			BaseDelay:  time.Millisecond,
		})(transport),
	}

	resp, err := client.Get(testServer.URL)

	assert.Nil(t, err, "error making request")

	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()

	assert.Equal(t, int32(1), newConns.Load(), "retries should reuse the same connection")
}

func TestRetryReadsEnvWhenApplied(t *testing.T) {
	// settings.go sets env in init, after package vars like MIDDLEWARES are built
	mw := Retry(RetryOpts{BaseDelay: time.Millisecond})
	t.Setenv("MIDDLEWARE_HTTP_RETRY_MAX_RETRIES", "1")

	stub := &retryStubTransport{status: http.StatusServiceUnavailable}
	req, err := http.NewRequest("GET", "http://example.com", nil)
	assert.Nil(t, err, "error creating http request")

	_, err = mw(stub).RoundTrip(req)

	assert.Nil(t, err, "error making request")
	assert.Len(t, stub.bodies, 2)
}

func TestRetryMaxRetries255(t *testing.T) {
	stub := &retryStubTransport{
		status: http.StatusOK,
	}
	rt := Retry(RetryOpts{
		MaxRetries: 255,
	})(stub)

	req, err := http.NewRequest("GET", "http://example.com", nil)
	assert.Nil(t, err, "error creating http request")

	resp, err := rt.RoundTrip(req)

	assert.Nil(t, err, "error making request")
	assert.NotNil(t, resp)
	assert.Len(t, stub.bodies, 1)
}

func TestRetryNoWaitAfterLastAttempt(t *testing.T) {
	for _, tc := range []struct {
		err    error
		status int
	}{
		{nil, http.StatusServiceUnavailable},
		{errors.New("boom"), 0},
	} {
		rt := Retry(RetryOpts{
			Codes:     []uint16{http.StatusServiceUnavailable},
			BaseDelay: time.Hour,
		})(middlewaremanager.MiddlewareFunc(func(*http.Request) (*http.Response, error) {
			if tc.err != nil {
				return nil, tc.err
			}

			return &http.Response{
				StatusCode: http.StatusServiceUnavailable,
				Body:       http.NoBody,
			}, nil
		}))

		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()

		ctx = core.InjectCtxValue(ctx, "GOSMaxRetries", uint8(0))
		req, err := http.NewRequestWithContext(ctx, "GET", "http://example.com", nil)
		assert.Nil(t, err, "error creating http request")

		resp, err := rt.RoundTrip(req)

		var status int
		if resp != nil {
			status = resp.StatusCode
		}

		assert.ErrorIs(t, err, tc.err)
		assert.Equal(t, tc.status, status)
	}
}

func TestRetryBackoff(t *testing.T) {
	var starts, ends []time.Time

	rt := Retry(RetryOpts{
		MaxRetries: 3,
		Codes:      []uint16{http.StatusServiceUnavailable},
		BaseDelay:  20 * time.Millisecond,
	})(middlewaremanager.MiddlewareFunc(func(*http.Request) (*http.Response, error) {
		starts = append(starts, time.Now())
		time.Sleep(30 * time.Millisecond)
		ends = append(ends, time.Now())

		return &http.Response{
			StatusCode: http.StatusServiceUnavailable,
			Body:       http.NoBody,
		}, nil
	}))

	req, err := http.NewRequest("GET", "http://example.com", nil)
	assert.Nil(t, err, "error creating http request")

	_, err = rt.RoundTrip(req)

	assert.Nil(t, err, "error making request")
	require.Len(t, starts, 4)

	for i := range 3 {
		assert.GreaterOrEqual(t, starts[i+1].Sub(ends[i]), 20*time.Millisecond<<i)
	}
}
