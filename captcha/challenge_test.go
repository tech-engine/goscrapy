package captcha

import (
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tech-engine/goscrapy/pkg/core"
	"github.com/tech-engine/goscrapy/pkg/worker"
)

const cloudflarePage = `<!doctype html><html><head><title>Just a moment...</title></head><body></body></html>`

// an AWS WAF page as the services' docs show it, a 405 also has captcha.js
const awsPage = `<!doctype html><html><head><script>
window.gokuProps = {
"key":"AQIDAHjc",
          "iv":"CgAGVTNd",
          "context":"qoJYgnKs"
};
</script>
<script src="https://abc.us-east-1.token.awswaf.com/abc/def/challenge.js"></script>
<script src="/abc/def/captcha.js"></script>
</head><body></body></html>`

// challengeResponse is a response with header and body to a plain request
func challengeResponse(header http.Header, body []byte) core.IResponseReader {
	req := httptest.NewRequest(http.MethodGet, "https://example.com/login", nil)
	req.Header.Set("User-Agent", "test-agent")
	req = req.WithContext(core.InjectCtxValue(req.Context(), "GOSProxy", "http://proxy:8080"))

	resp := worker.NewResponse()
	resp.WriteRequest(req)
	resp.WriteHeader(header)
	resp.WriteBody(io.NopCloser(bytes.NewReader(body)))

	return resp
}

func TestFindChallenge(t *testing.T) {
	site := Site{
		URL:       "https://example.com/login",
		UserAgent: "test-agent",
		Proxy:     "http://proxy:8080",
	}

	cases := []struct {
		name   string
		header http.Header
		body   string
		want   Task
	}{
		{
			name: "cloudflare",
			header: http.Header{
				"Cf-Mitigated": {"challenge"},
			},
			body: cloudflarePage,
			want: CloudflareChallenge{
				Site: site,
				HTML: []byte(cloudflarePage),
			},
		},
		{
			name: "aws captcha",
			header: http.Header{
				"X-Amzn-Waf-Action": {"captcha"},
			},
			body: awsPage,
			want: AWSWAF{
				Site:            site,
				Key:             "AQIDAHjc",
				IV:              "CgAGVTNd",
				Context:         "qoJYgnKs",
				ChallengeScript: "https://abc.us-east-1.token.awswaf.com/abc/def/challenge.js",
				CaptchaScript:   "https://example.com/abc/def/captcha.js",
			},
		},
		{
			// a request that doesn't accept html gets no page
			name: "aws challenge without a page",
			header: http.Header{
				"X-Amzn-Waf-Action": {"challenge"},
			},
			want: AWSWAF{
				Site: site,
			},
		},
		{
			name: "aws props that aren't json",
			header: http.Header{
				"X-Amzn-Waf-Action": {"challenge"},
			},
			body: `<script>window.gokuProps = {key: "k"}</script>`,
			want: AWSWAF{
				Site: site,
			},
		},
		{
			name: "none",
			header: http.Header{
				"X-Amzn-Waf-Action": {"allow"},
			},
			body: awsPage,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			assert.Equal(t, c.want, FindChallenge(challengeResponse(c.header, []byte(c.body))))
		})
	}
}

func TestPageOf(t *testing.T) {
	page := []byte(cloudflarePage)

	var gz bytes.Buffer
	w := gzip.NewWriter(&gz)
	w.Write(page)
	require.NoError(t, w.Close())

	var zl bytes.Buffer
	zw := zlib.NewWriter(&zl)
	zw.Write(page)
	require.NoError(t, zw.Close())

	cases := []struct {
		name     string
		encoding string
		body     []byte
		want     []byte
	}{
		{
			name: "plain",
			body: page,
			want: page,
		},
		{
			name:     "gzip",
			encoding: "gzip",
			body:     gz.Bytes(),
			want:     page,
		},
		{
			name:     "deflate",
			encoding: "deflate",
			body:     zl.Bytes(),
			want:     page,
		},
		{
			// the downloader decoded it but kept the header
			name:     "decoded",
			encoding: "gzip",
			body:     page,
			want:     page,
		},
		{
			name:     "brotli",
			encoding: "br",
			body:     gz.Bytes(),
		},
		{
			name:     "broken gzip",
			encoding: "gzip",
			body:     gz.Bytes()[:20],
		},
		{
			name: "empty",
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := http.Header{}
			if c.encoding != "" {
				h.Set("Content-Encoding", c.encoding)
			}

			assert.Equal(t, c.want, pageOf(h, c.body))
		})
	}
}
