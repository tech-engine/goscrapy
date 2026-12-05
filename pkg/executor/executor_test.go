package executor

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"github.com/tech-engine/goscrapy/pkg/core"
)

// MockExecutorAdapter implements IExecutorAdapter
type MockExecutorAdapter struct {
	mock.Mock
}

func (m *MockExecutorAdapter) Do(res core.IResponseWriter, req *http.Request) error {
	args := m.Called(res, req)
	return args.Error(0)
}

func (m *MockExecutorAdapter) WithClient(client *http.Client) {
	m.Called(client)
}

func (m *MockExecutorAdapter) WithLogger(l core.ILogger) IExecutorAdapter {
	args := m.Called(l)
	return args.Get(0).(IExecutorAdapter)
}

// MockResponseWriter implements IResponseWriter
type MockResponseWriter struct {
	mock.Mock
}

func (m *MockResponseWriter) WriteHeader(h http.Header) {
	m.Called(h)
}

func (m *MockResponseWriter) WriteBody(r io.ReadCloser) {
	m.Called(r)
}

func (m *MockResponseWriter) WriteStatusCode(code int) {
	m.Called(code)
}

func (m *MockResponseWriter) WriteCookies(cookies []*http.Cookie) {
	m.Called(cookies)
}

func (m *MockResponseWriter) WriteRequest(req *http.Request) {
	m.Called(req)
}

func (m *MockResponseWriter) WriteMeta(meta map[string]any) {
	m.Called(meta)
}

func TestExecutor_Execute(t *testing.T) {
	mockAdapter := new(MockExecutorAdapter)
	exec, err := New(&Config{Adapter: mockAdapter})
	require.NoError(t, err)

	u, _ := url.Parse("http://localhost")
	ctx := context.Background()
	header := http.Header{"User-Agent": []string{"test"}}

	req := &core.Request{
		Ctx:          ctx,
		URL:          u,
		Method_:      "POST",
		Header_:      header,
		CookieJarKey: "session1",
		MaxRetries_:  new(uint8(5)),
		Proxy_:       "http://proxy:8080",
		Hints_:       map[string]string{"a.b": "1"},
		Downloader_:  "stealth",
	}

	mockRes := new(MockResponseWriter)

	mockAdapter.On("Do", mockRes, mock.MatchedBy(func(req *http.Request) bool {
		return req.Method == "POST" &&
			req.URL.String() == "http://localhost" &&
			req.Header.Get("User-Agent") == "test" &&
			core.ExtractCtxValue(req.Context(), "GOSCookieJarKey") == "session1" &&
			core.ExtractCtxValue(req.Context(), "GOSMaxRetries") == uint8(5) &&
			core.ExtractCtxValue(req.Context(), "GOSProxy") == "http://proxy:8080" &&
			core.ExtractCtxValue(req.Context(), "GOSDownloader") == "stealth" &&
			assert.ObjectsAreEqual(map[string]string{"a.b": "1"}, core.ExtractCtxValue(req.Context(), "GOSHints"))
	})).Return(nil)

	err = exec.Execute(req, mockRes)
	assert.NoError(t, err)

	mockAdapter.AssertExpectations(t)
}

func TestExecutor_ExecuteReplayableBody(t *testing.T) {
	mockAdapter := new(MockExecutorAdapter)
	exec, err := New(&Config{Adapter: mockAdapter})
	require.NoError(t, err)

	u, _ := url.Parse("http://localhost")
	req := (&core.Request{URL: u}).Method("POST").Body(`{"page":1}`)

	mockAdapter.On("Do", mock.Anything, mock.MatchedBy(func(req *http.Request) bool {
		if req.ContentLength != 10 || req.GetBody == nil {
			return false
		}
		body, err := req.GetBody()
		if err != nil {
			return false
		}
		b, _ := io.ReadAll(body)
		return string(b) == `{"page":1}`
	})).Return(nil)

	err = exec.Execute(req, new(MockResponseWriter))
	assert.NoError(t, err)

	mockAdapter.AssertExpectations(t)
}
