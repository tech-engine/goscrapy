package captcha_solving

import (
	"cmp"
	"context"
	"os"

	"github.com/tech-engine/goscrapy/captcha"
	"github.com/tech-engine/goscrapy/pkg/core"
)

// Chrome on Windows, a service may want a user agent of its own, see the docs
const userAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/158.0.0.0 Safari/537.36"

// a page behind a Cloudflare challenge, in plain HTTP. captcha.Clearance, first in MIDDLEWARES,
// sees the challenge, solves it through the request's proxy for a cf_clearance cookie and sends the
// request again with it. Later requests with the same proxy reuse it. The cookie only works from
// the IP it was solved from, so the proxy has to keep one IP, for the solver service too. An AWS
// WAF challenge passes the same way
func (s *Spider) cloudflare(ctx context.Context) {
	proxy := os.Getenv("PROXY")
	if proxy == "" {
		s.Logger().Errorf("cloudflare: set PROXY to a static or sticky proxy, e.g. http://user:pass@host:port")
		return
	}

	req := s.Request(ctx).
		Url("https://www.scrapingcourse.com/cloudflare-challenge").
		Proxy(proxy).
		SetHeader("User-Agent", cmp.Or(os.Getenv("USER_AGENT"), userAgent))

	s.Parse(req, s.parseCloudflare)
}

func (s *Spider) parseCloudflare(ctx context.Context, resp core.IResponseReader) {
	// a request still challenged after its clearance fails, it doesn't reach here
	s.keep("cloudflare_challenge", captcha.FindChallenge(resp) == nil)
}
