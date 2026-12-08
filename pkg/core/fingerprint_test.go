package core

import (
	"errors"
	"io"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRequestFingerprint(t *testing.T) {
	key := func(r *Request) [32]byte {
		k, err := r.Fingerprint()
		require.NoError(t, err)
		return k
	}
	newRequest := func() *Request { return (&Request{}).Url("http://example.com/a") }

	plain := key(newRequest())
	assert.Equal(t, plain, key(newRequest().Method("GET")), "GET when unset")
	assert.Equal(t, plain, key(newRequest().Proxy("http://proxy:8080")), "the proxy doesn't change the page")
	assert.Equal(t, plain, key(newRequest().Meta("page", 2)), "meta isn't sent")
	assert.NotEqual(t, plain, key(newRequest().Method("POST")))
	assert.NotEqual(t, plain, key(newRequest().Body("x")))
	assert.NotEqual(t, plain, key(newRequest().AddHeader("X-A", "1")))
	assert.NotEqual(t, plain, key(newRequest().Downloader("stealth")))
	assert.NotEqual(t, plain, key(newRequest().Hint("browser.spec", "a")))
	assert.NotEqual(t, plain, key(newRequest().CookieJar("account1")))
	assert.NotEqual(t, key(newRequest().CookieJar("account1")), key(newRequest().CookieJar("account2")))

	// the body is put back
	req := newRequest().Method("POST").Body("a=1")
	key(req)
	b, err := io.ReadAll(req.Body_)
	require.NoError(t, err)
	assert.Equal(t, "a=1", string(b))

	// a body that fails to read fails the fingerprint, and the request when it's sent
	req = newRequest().Body(io.NopCloser(errReader{errors.New("boom")}))
	_, err = req.Fingerprint()
	assert.ErrorContains(t, err, "boom")
	_, err = io.ReadAll(req.Body_)
	assert.ErrorContains(t, err, "boom")
}
