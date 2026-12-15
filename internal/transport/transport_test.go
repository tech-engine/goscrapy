package transport

import (
	"net/http"
	"reflect"
	"testing"

	"github.com/stretchr/testify/assert"
)

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

// swaps http.DefaultTransport for the test
func setDefaultTransport(t *testing.T, rt http.RoundTripper) {
	def := http.DefaultTransport
	t.Cleanup(func() {
		http.DefaultTransport = def
	})

	http.DefaultTransport = rt
}

func TestNewClones(t *testing.T) {
	def := &http.Transport{
		MaxIdleConns: 7,
	}
	setDefaultTransport(t, def)

	got := New()

	assert.NotSame(t, def, got)
	assert.Equal(t, 7, got.MaxIdleConns)
}

func TestNewReplaced(t *testing.T) {
	def := http.DefaultTransport.(*http.Transport)
	setDefaultTransport(t, roundTripperFunc(func(*http.Request) (*http.Response, error) {
		return nil, nil
	}))

	var got *http.Transport
	assert.NotPanics(t, func() {
		got = New()
	})

	// same settings as Go's own
	assert.Equal(t, reflect.ValueOf(def.Proxy).Pointer(), reflect.ValueOf(got.Proxy).Pointer())
	assert.NotNil(t, got.DialContext)
	assert.Equal(t, def.ForceAttemptHTTP2, got.ForceAttemptHTTP2)
	assert.Equal(t, def.MaxIdleConns, got.MaxIdleConns)
	assert.Equal(t, def.IdleConnTimeout, got.IdleConnTimeout)
	assert.Equal(t, def.TLSHandshakeTimeout, got.TLSHandshakeTimeout)
	assert.Equal(t, def.ExpectContinueTimeout, got.ExpectContinueTimeout)
}
