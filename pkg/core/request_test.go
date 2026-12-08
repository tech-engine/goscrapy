package core

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRequestUrl(t *testing.T) {
	req := (&Request{}).Url("http://example.com/a")
	assert.Equal(t, "/a", req.URL.Path)

	u := &url.URL{Scheme: "http", Host: "example.com"}
	assert.Same(t, u, (&Request{}).Url(u).URL)

	assert.Panics(t, func() { (&Request{}).Url("http://[::1") })
	assert.Panics(t, func() { (&Request{}).Url(1) })
}

func TestRequestMethod(t *testing.T) {
	assert.Equal(t, http.MethodPost, (&Request{}).Method("post").Method_)
}

func TestRequestBody(t *testing.T) {
	bodies := []any{
		"x",
		[]byte("x"),
		strings.NewReader("x"),
		io.NopCloser(strings.NewReader("x")),
	}

	for _, body := range bodies {
		b, err := io.ReadAll((&Request{}).Body(body).Body_)
		require.NoError(t, err)
		assert.Equal(t, "x", string(b))
	}

	assert.Panics(t, func() { (&Request{}).Body(1) })
}

func TestRequestHeaders(t *testing.T) {
	assert.Empty(t, (&Request{}).GetHeader("X-A"))

	req := (&Request{}).AddHeader("X-A", "1").AddHeader("X-A", "2")
	assert.Equal(t, []string{"1", "2"}, req.Header_.Values("X-A"))

	req.SetHeader("X-A", "3")
	assert.Equal(t, []string{"3"}, req.Header_.Values("X-A"))

	assert.Equal(t, "1", (&Request{}).SetHeader("X-B", "1").GetHeader("X-B"))
	assert.Equal(t, "1", (&Request{}).Header(http.Header{"X-C": {"1"}}).GetHeader("X-C"))
}

func TestRequestCloneIsIndependent(t *testing.T) {
	req := (&Request{}).
		Context(t.Context()).
		Url("http://example.com/a").
		Method("post").
		SetHeader("X-A", "1").
		Meta("k", 1).
		CookieJar("jar").
		MaxRetries(2).
		Proxy("http://proxy:8080").
		Hint("a.b", "1").
		Downloader("Stealth").
		DontFilter()

	clone := req.Clone()
	assert.Equal(t, t.Context(), clone.Ctx)
	assert.Equal(t, http.MethodPost, clone.Method_)
	assert.Equal(t, "jar", clone.CookieJarKey)
	assert.Equal(t, "http://proxy:8080", clone.Proxy_)
	assert.Equal(t, "stealth", clone.Downloader_)
	assert.True(t, clone.DontFilter_)

	clone.URL.Path = "/b"
	clone.SetHeader("X-A", "2")
	clone.Meta("k", 2)
	*clone.MaxRetries_ = 3
	clone.Hint("a.b", "2")

	assert.Equal(t, "/a", req.URL.Path)
	assert.Equal(t, "1", req.GetHeader("X-A"))
	assert.Equal(t, 1, req.Meta_["k"])
	assert.Equal(t, uint8(2), *req.MaxRetries_)
	assert.Equal(t, "1", req.Hints_["a.b"])
}

func TestRequestCloneCopiesBody(t *testing.T) {
	req := (&Request{}).Body("payload")
	clone := req.Clone()

	b, err := io.ReadAll(req.Body_)
	require.NoError(t, err)
	assert.Equal(t, "payload", string(b))

	b, err = io.ReadAll(clone.Body_)
	require.NoError(t, err)
	assert.Equal(t, "payload", string(b))
}

func TestRequestCloneBodyReadError(t *testing.T) {
	errRead := errors.New("read failed")
	req := (&Request{}).Body(iotest.ErrReader(errRead))
	clone := req.Clone()

	_, err := io.ReadAll(req.Body_)
	assert.ErrorIs(t, err, errRead)

	_, err = io.ReadAll(clone.Body_)
	assert.ErrorIs(t, err, errRead)
}

func TestRequestMetaKeepsAllKeys(t *testing.T) {
	req := &Request{}
	for i := range 30 {
		req.Meta(strconv.Itoa(i), i)
	}

	assert.Len(t, req.Meta_, 30)
}

func TestRequestJSONKeepsMaxRetries(t *testing.T) {
	req := (&Request{}).Url("http://example.com").MaxRetries(0)

	data, err := json.Marshal(req)
	require.NoError(t, err)

	var got Request
	require.NoError(t, json.Unmarshal(data, &got))
	require.NotNil(t, got.MaxRetries_)
	assert.Equal(t, uint8(0), *got.MaxRetries_)
}

func TestRequestJSONRoundTrip(t *testing.T) {
	req := (&Request{}).
		Url("http://example.com/a?q=1").
		Method("post").
		Body("payload").
		SetHeader("X-A", "1").
		Meta("k", "v").
		CookieJar("jar").
		Proxy("http://proxy:8080").
		Hint("a.b", "1").
		Downloader("stealth")

	data, err := json.Marshal(req)
	require.NoError(t, err)

	b, err := io.ReadAll(req.Body_)
	require.NoError(t, err)
	assert.Equal(t, "payload", string(b))

	var got Request
	require.NoError(t, json.Unmarshal(data, &got))
	assert.Equal(t, "http://example.com/a?q=1", got.URL.String())
	assert.Equal(t, http.MethodPost, got.Method_)
	assert.Equal(t, "1", got.GetHeader("X-A"))
	assert.Equal(t, "v", got.Meta_["k"])
	assert.Equal(t, "jar", got.CookieJarKey)
	assert.Equal(t, "http://proxy:8080", got.Proxy_)
	assert.Equal(t, map[string]string{"a.b": "1"}, got.Hints_)
	assert.Equal(t, "stealth", got.Downloader_)

	b, err = io.ReadAll(got.Body_)
	require.NoError(t, err)
	assert.Equal(t, "payload", string(b))
}

func TestRequestUnmarshalJSONError(t *testing.T) {
	var req Request
	assert.Error(t, json.Unmarshal([]byte(`{"url":1}`), &req))
	assert.Error(t, json.Unmarshal([]byte(`{"url":"http://[::1"}`), &req))
}

func TestRequestString(t *testing.T) {
	req := (&Request{}).Url("http://example.com")
	assert.Contains(t, req.String(), `"url":"http://example.com"`)

	req.Body(iotest.ErrReader(errors.New("read failed")))
	assert.Contains(t, req.String(), "serialization error")
}
