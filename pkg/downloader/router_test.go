package downloader

import (
	"errors"
	"io"
	"maps"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tech-engine/goscrapy/pkg/core"
)

// stubTransport answers with its name in X-Downloader
type stubTransport struct{ name string }

func (s stubTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"X-Downloader": {s.name}},
		Body:       http.NoBody,
	}, nil
}

func routedTo(t *testing.T, rt http.RoundTripper, name string) string {
	ctx := t.Context()
	if name != "" {
		ctx = core.InjectCtxValue(ctx, "GOSDownloader", name)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://example.com", nil)
	require.NoError(t, err)

	resp, err := rt.RoundTrip(req)
	require.NoError(t, err)
	return resp.Header.Get("X-Downloader")
}

func TestRouter(t *testing.T) {
	r, err := NewRouter(stubTransport{"def"}, map[string]http.RoundTripper{"Stealth": stubTransport{"stealth"}})
	require.NoError(t, err)

	assert.Equal(t, "def", routedTo(t, r, ""))
	assert.Equal(t, "def", routedTo(t, r, "default"))
	assert.Equal(t, "stealth", routedTo(t, r, "stealth"))
}

func TestRouterNilDefault(t *testing.T) {
	r, err := NewRouter(nil, nil)
	require.NoError(t, err)
	assert.Equal(t, http.DefaultTransport, r.def)
}

type closeTracker struct {
	io.Reader
	closed bool
}

func (c *closeTracker) Close() error {
	c.closed = true
	return nil
}

func TestRouterUnknownDownloader(t *testing.T) {
	r, err := NewRouter(stubTransport{"def"}, nil)
	require.NoError(t, err)

	body := &closeTracker{Reader: strings.NewReader("payload")}
	ctx := core.InjectCtxValue(t.Context(), "GOSDownloader", "stealth")
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://example.com", body)
	require.NoError(t, err)

	_, err = r.RoundTrip(req)
	assert.ErrorIs(t, err, ErrUnknownDownloader)
	assert.ErrorContains(t, err, `"stealth"`)
	assert.True(t, core.IsPermanent(err), "retrying can't fix it")
	assert.True(t, body.closed)
}

func TestRouterEnv(t *testing.T) {
	Register("test-env", func(u *url.URL) (http.RoundTripper, error) {
		return stubTransport{u.Query().Get("name")}, nil
	})
	t.Setenv("DOWNLOADER_STEALTH", "test-env://?name=env")
	t.Setenv("DOWNLOADER_CODE", "test-env://?name=env")
	t.Setenv("DOWNLOADER_EMPTY", "")

	r, err := NewRouter(stubTransport{"def"}, map[string]http.RoundTripper{"code": stubTransport{"code"}})
	require.NoError(t, err)

	assert.Equal(t, "env", routedTo(t, r, "stealth"))
	assert.Equal(t, "code", routedTo(t, r, "code"), "code wins over env")
	assert.NotContains(t, r.named, "empty")
}

func TestRouterErrors(t *testing.T) {
	t.Run("unknown scheme", func(t *testing.T) {
		t.Setenv("DOWNLOADER_STEALTH", "nope://")
		_, err := NewRouter(nil, nil)
		assert.ErrorContains(t, err, "DOWNLOADER_STEALTH")
		assert.ErrorContains(t, err, `unknown scheme "nope"`)
	})

	t.Run("default in env", func(t *testing.T) {
		t.Setenv("DOWNLOADER_DEFAULT", "nope://")
		_, err := NewRouter(nil, nil)
		assert.ErrorContains(t, err, "DOWNLOADER_DEFAULT is reserved")
	})

	t.Run("default in code", func(t *testing.T) {
		_, err := NewRouter(nil, map[string]http.RoundTripper{"Default": stubTransport{}})
		assert.ErrorContains(t, err, `"default" is reserved`)
	})
}

// closerTransport counts how often it's closed
type closerTransport struct {
	stubTransport
	closed *atomic.Int32
}

func (c closerTransport) Close() error {
	c.closed.Add(1)
	return nil
}

func TestRouterClose(t *testing.T) {
	var envClosed, codeClosed atomic.Int32
	Register("test-close", func(*url.URL) (http.RoundTripper, error) {
		return closerTransport{closed: &envClosed}, nil
	})
	t.Setenv("DOWNLOADER_ENV", "test-close://")

	r, err := NewRouter(nil, map[string]http.RoundTripper{"code": closerTransport{closed: &codeClosed}})
	require.NoError(t, err)

	named := maps.Collect(r.Named())
	assert.Len(t, named, 2)
	assert.Contains(t, named, "env")
	assert.Contains(t, named, "code")

	require.NoError(t, r.Close())
	require.NoError(t, r.Close())
	assert.Equal(t, int32(1), envClosed.Load(), "closed once")
	assert.Zero(t, codeClosed.Load(), "the caller closes what it bound in code")
}

func TestRouterErrorClosesOpened(t *testing.T) {
	var opened, closed atomic.Int32
	Register("test-close-err", func(*url.URL) (http.RoundTripper, error) {
		if opened.Add(1) > 1 {
			return nil, errors.New("second fails")
		}
		return closerTransport{closed: &closed}, nil
	})
	t.Setenv("DOWNLOADER_A", "test-close-err://")
	t.Setenv("DOWNLOADER_B", "test-close-err://")

	_, err := NewRouter(nil, nil)
	require.Error(t, err)
	assert.Equal(t, int32(1), closed.Load(), "the one opened before the error is closed")
}
