package core

import (
	"bytes"
	"cmp"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"

	"golang.org/x/crypto/blake2b"
)

// Fingerprint is the key dedupe uses: the body, method, URL, headers, and the downloader, hints and
// cookie jar when set. It's the DupeFilter middleware's key for the same request. The body is read and put back.
func (r *Request) Fingerprint() ([32]byte, error) {
	h, _ := blake2b.New256(nil)

	if r.Body_ != nil {
		b, err := io.ReadAll(r.Body_)
		r.Body_.Close()
		if err != nil {
			// read error surfaces when the request is sent
			r.Body_ = io.NopCloser(errReader{err})
			return [32]byte{}, fmt.Errorf("core: failed to read request body: %w", err)
		}
		r.Body_ = io.NopCloser(bytes.NewReader(b))
		h.Write(b)
	}

	// GET when unset, as the executor sends it
	h.Write([]byte(cmp.Or(r.Method_, http.MethodGet)))

	if r.URL != nil {
		h.Write([]byte(r.URL.Host))
		h.Write([]byte(r.URL.Path))
		h.Write([]byte(r.URL.RawQuery))
	}

	for _, key := range slices.Sorted(maps.Keys(r.Header_)) {
		h.Write([]byte(key))
		for _, value := range r.Header_[key] {
			h.Write([]byte(value))
		}
	}

	if r.Downloader_ != "" && r.Downloader_ != "default" {
		h.Write([]byte(r.Downloader_))
	}

	for _, key := range slices.Sorted(maps.Keys(r.Hints_)) {
		h.Write([]byte(key))
		h.Write([]byte(r.Hints_[key]))
	}

	// another jar is another session, so maybe another page
	if r.CookieJarKey != "" {
		h.Write([]byte{0})
		h.Write([]byte(r.CookieJarKey))
	}

	var key [32]byte
	h.Sum(key[:0])
	return key, nil
}
