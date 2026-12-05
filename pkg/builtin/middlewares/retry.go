package middlewares

import (
	"io"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/tech-engine/goscrapy/pkg/core"
	"github.com/tech-engine/goscrapy/pkg/middlewaremanager"
)

const MIDDLEWARE_HTTP_RETRY_MAX_RETRIES = 3

// same default as the worker pool drain limit
const retryMaxDrainBytes = 32 * 1024

var MIDDLEWARE_HTTP_RETRY_CODES = []uint16{500, 502, 503, 504, 522, 524, 408, 429}

type RetryCb func(*http.Request, uint8) bool

type RetryOpts struct {
	MaxRetries uint8
	Codes      []uint16
	BaseDelay  time.Duration
	Cb         RetryCb
}

func defaultRetryOpts() *RetryOpts {
	opts := &RetryOpts{
		MaxRetries: MIDDLEWARE_HTTP_RETRY_MAX_RETRIES,
		Codes:      MIDDLEWARE_HTTP_RETRY_CODES,
		BaseDelay:  1 * time.Second,
	}

	if value, ok := os.LookupEnv("MIDDLEWARE_HTTP_RETRY_MAX_RETRIES"); ok {
		if maxRetries, err := strconv.ParseUint(value, 10, 8); err == nil {
			opts.MaxRetries = uint8(maxRetries)
		}
	}

	if value, ok := os.LookupEnv("MIDDLEWARE_HTTP_RETRY_CODES"); ok {
		codesStr := strings.Split(value, ",")
		codes := make([]uint16, 0, len(codesStr))

		for _, codeStr := range codesStr {
			if code, err := strconv.ParseUint(strings.TrimSpace(codeStr), 10, 16); err == nil {
				codes = append(codes, uint16(code))
			}
		}

		if len(codes) > 0 {
			opts.Codes = codes[:]
		}

	}

	if value, ok := os.LookupEnv("MIDDLEWARE_HTTP_RETRY_BASE_DELAY"); ok {
		baseDelay, err := time.ParseDuration(value)
		if err == nil {
			opts.BaseDelay = baseDelay
		}
	}

	return opts
}

func Retry(opts ...RetryOpts) func(http.RoundTripper) http.RoundTripper {
	return func(next http.RoundTripper) http.RoundTripper {
		// read env when applied, settings.go sets it in init after package vars are built
		retryOpts := defaultRetryOpts()

		// overwrite defaults
		if len(opts) > 0 {
			if opts[0].MaxRetries > 0 {
				retryOpts.MaxRetries = opts[0].MaxRetries
			}

			if opts[0].Codes != nil {
				retryOpts.Codes = opts[0].Codes[:]
			}

			if opts[0].BaseDelay > 0 {
				retryOpts.BaseDelay = opts[0].BaseDelay
			}

			if opts[0].Cb != nil {
				retryOpts.Cb = opts[0].Cb
			}
		}

		return middlewaremanager.MiddlewareFunc(func(req *http.Request) (*http.Response, error) {

			var (
				resp    *http.Response
				err     error
				retries uint8 = retryOpts.MaxRetries
				i       uint8
			)

			if r, ok := core.ExtractCtxValue(req.Context(), "GOSMaxRetries").(uint8); ok {
				retries = r
			}

			// a body that can't be read again is sent once
			if req.Body != nil && req.Body != http.NoBody && req.GetBody == nil {
				retries = 0
			}

			retries += 1

			timer := time.NewTimer(retryOpts.BaseDelay)

			for i = 0; i < retries; i++ {
				if i > 0 && req.GetBody != nil {
					body, err := req.GetBody()
					if err != nil {
						return nil, err
					}
					rewound := *req
					rewound.Body = body
					req = &rewound
				}

				resp, err = next.RoundTrip(req)

				// call retry callback, if present
				if i > 0 && retryOpts.Cb != nil && !retryOpts.Cb(req, i) {
					break
				}

				if err != nil {
					// e.g. an unknown downloader
					if core.IsPermanent(err) {
						break
					}

					select {
					case <-timer.C:
						// calculate next delay
						timer.Reset(time.Duration(int64(1)<<i) * retryOpts.BaseDelay)
						continue
					case <-req.Context().Done():
						return nil, req.Context().Err()
					}
				}

				if !slices.Contains(retryOpts.Codes, uint16(resp.StatusCode)) {
					break
				}

				// response won't be returned, release it so the next attempt can reuse the connection
				if i+1 < retries {
					discardResponse(resp)
					resp = nil
				}

				select {
				case <-timer.C:
					// calculate next delay
					timer.Reset(time.Duration(int64(1)<<i) * retryOpts.BaseDelay)
				case <-req.Context().Done():
					discardResponse(resp)
					return nil, req.Context().Err()
				}
			}

			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}

			return resp, err
		})
	}
}

// discardResponse drains up to retryMaxDrainBytes and closes the body so the connection can be reused
func discardResponse(resp *http.Response) {
	if resp == nil || resp.Body == nil {
		return
	}
	// skip drain if body is known to exceed the limit, the connection is dropped anyway
	if resp.ContentLength == -1 || resp.ContentLength <= retryMaxDrainBytes {
		io.Copy(io.Discard, io.LimitReader(resp.Body, retryMaxDrainBytes))
	}
	resp.Body.Close()
}
