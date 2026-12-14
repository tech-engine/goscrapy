package captcha

import (
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strings"

	"github.com/tech-engine/goscrapy/pkg/core"
	"golang.org/x/net/html"
)

// how much of a page is read, a challenge page is a few KB
const maxPage = 1 << 20

// where AWS WAF's page sets the challenge's key, iv and context
var gokuProps = regexp.MustCompile(`window\.gokuProps\s*=\s*`)

// FindChallenge returns resp's challenge, a CloudflareChallenge or an AWSWAF, from the headers the
// vendors document, nil for none. Its solution's cookies pass it when sent with the user agent and
// proxy it was solved with. Clearance does this for plain HTTP.
func FindChallenge(resp core.IResponseReader) Task {
	if !challenged(resp.Header()) {
		return nil
	}

	return challenge(siteOf(resp.Request()), resp.Header(), resp.Bytes())
}

// challenged says h marks a challenge
func challenged(h http.Header) bool {
	return cloudflare(h) || awsWAF(h)
}

func cloudflare(h http.Header) bool {
	// the header's only value, for every kind of challenge
	return h.Get("Cf-Mitigated") == "challenge"
}

func awsWAF(h http.Header) bool {
	// challenge with a 202, captcha with a 405
	action := h.Get("X-Amzn-Waf-Action")
	return action == "challenge" || action == "captcha"
}

// challenge builds the task for a challenge page
func challenge(site Site, h http.Header, body []byte) Task {
	page := pageOf(h, body)

	if cloudflare(h) {
		return CloudflareChallenge{
			Site: site,
			HTML: page,
		}
	}

	t := AWSWAF{
		Site: site,
	}

	if loc := gokuProps.FindIndex(page); loc != nil {
		var props struct {
			Key     string
			IV      string
			Context string
		}

		// Decode stops at the end of the object, the rest is js
		if json.NewDecoder(bytes.NewReader(page[loc[1]:])).Decode(&props) == nil {
			t.Key = props.Key
			t.IV = props.IV
			t.Context = props.Context
		}
	}

	base, err := url.Parse(site.URL)
	if err != nil {
		return t
	}

	for _, src := range scripts(page) {
		u, err := base.Parse(src)
		if err != nil {
			continue
		}

		switch path.Base(u.Path) {
		case "challenge.js":
			if t.ChallengeScript == "" {
				t.ChallengeScript = u.String()
			}
		case "captcha.js":
			if t.CaptchaScript == "" {
				t.CaptchaScript = u.String()
			}
		}
	}

	return t
}

// scripts returns the src of each script in page
func scripts(page []byte) []string {
	var srcs []string

	z := html.NewTokenizer(bytes.NewReader(page))
	for {
		switch z.Next() {
		case html.ErrorToken:
			return srcs

		case html.StartTagToken, html.SelfClosingTagToken:
			name, more := z.TagName()
			if string(name) != "script" {
				continue
			}

			for more {
				var key, val []byte
				key, val, more = z.TagAttr()
				if string(key) == "src" {
					srcs = append(srcs, string(val))
				}
			}
		}
	}
}

// pageOf returns body as text, nil when it isn't text or can't be decoded, e.g. brotli. A body comes
// compressed when the spider sets Accept-Encoding itself. Some downloaders, e.g. azuretls, decode it
// but keep Content-Encoding, so the bytes are checked too.
func pageOf(h http.Header, body []byte) []byte {
	var (
		r   io.Reader
		err error
	)

	switch strings.ToLower(strings.TrimSpace(h.Get("Content-Encoding"))) {
	case "gzip", "x-gzip":
		if bytes.HasPrefix(body, []byte{0x1f, 0x8b}) {
			r, err = gzip.NewReader(bytes.NewReader(body))
		}

	case "deflate":
		// HTTP's deflate is zlib, check its header
		if len(body) > 1 && body[0]&0x0f == 8 && (uint16(body[0])<<8|uint16(body[1]))%31 == 0 {
			r, err = zlib.NewReader(bytes.NewReader(body))
		}
	}

	if err != nil {
		return nil
	}

	if r != nil {
		body, err = io.ReadAll(io.LimitReader(r, maxPage))
		if err != nil {
			return nil
		}
	}

	if len(body) == 0 || !strings.HasPrefix(http.DetectContentType(body), "text/") {
		return nil
	}

	return body
}
