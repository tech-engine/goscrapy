package middlewaremanager

import (
	"errors"
	"io"
	"net/http"
	"reflect"
	"slices"
)

type Middleware func(next http.RoundTripper) http.RoundTripper

type MiddlewareFunc func(req *http.Request) (*http.Response, error)

func (mf MiddlewareFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return mf(req)
}

type MiddlewareManager struct {
	httpClient *http.Client
	// a pointer, so MiddlewareManager stays comparable
	closers *[]io.Closer
}

func New(cli *http.Client) *MiddlewareManager {
	return &MiddlewareManager{
		httpClient: cli,
		closers:    new([]io.Closer),
	}
}

func (m *MiddlewareManager) HTTPClient() *http.Client {
	return m.httpClient
}

func (m *MiddlewareManager) Add(middlewares ...Middleware) {
	for _, middleware := range middlewares {
		next := m.httpClient.Transport
		m.httpClient.Transport = middleware(next)

		// a middleware that gives next back as is has nothing of its own to close
		if c, ok := m.httpClient.Transport.(io.Closer); ok && !same(m.httpClient.Transport, next) {
			*m.closers = append(*m.closers, c)
		}
	}
}

// same reports whether a is b, without panicking on transports that can't be compared
func same(a, b http.RoundTripper) bool {
	return reflect.ValueOf(a).Comparable() && a == b
}

// Close closes the middlewares that are io.Closer, the outermost first
func (m *MiddlewareManager) Close() error {
	var errs []error
	for _, c := range slices.Backward(*m.closers) {
		errs = append(errs, c.Close())
	}
	*m.closers = nil
	return errors.Join(errs...)
}
