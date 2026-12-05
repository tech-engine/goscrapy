package downloader

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestOpen(t *testing.T) {
	Register("test-open", func(u *url.URL) (http.RoundTripper, error) {
		return stubTransport{u.Query().Get("name")}, nil
	})

	rt, err := Open("test-open://?name=a")
	require.NoError(t, err)
	assert.Equal(t, stubTransport{"a"}, rt)

	_, err = Open("nope://")
	assert.ErrorContains(t, err, `unknown scheme "nope"`)
}

func TestOpenInvalidDSNHidesCredentials(t *testing.T) {
	_, err := Open("test-open://user:secret@host:bad port")
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "secret")
}

func TestRegisterPanics(t *testing.T) {
	Register("test-dup", func(*url.URL) (http.RoundTripper, error) { return nil, nil })

	assert.Panics(t, func() {
		Register("test-dup", func(*url.URL) (http.RoundTripper, error) { return nil, nil })
	})
	assert.Panics(t, func() { Register("test-nil", nil) })
}
