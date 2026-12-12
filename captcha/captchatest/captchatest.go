// Package captchatest checks a captcha solver against what the captcha package relies on.
//
//	func TestConformance(t *testing.T) {
//		captchatest.Run(t, "capsolver://?key=made-up-key")
//	}
package captchatest

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/tech-engine/goscrapy/captcha"
)

// how fast a canceled solve must return
const canceledWithin = time.Second

// the vendors' test site keys, so a solver doesn't refuse them before it checks ctx
var tasks = []captcha.Task{
	captcha.RecaptchaV2{
		Site:    site,
		SiteKey: "6LeIxAcTAAAAAJcZVRqyHh71UMIEGNQ_MXjiZKhI",
	},
	captcha.RecaptchaV3{
		Site:    site,
		SiteKey: "6LeIxAcTAAAAAJcZVRqyHh71UMIEGNQ_MXjiZKhI",
		Action:  "login",
	},
	captcha.Turnstile{
		Site:    site,
		SiteKey: "1x00000000000000000000AA",
	},
	captcha.Hcaptcha{
		Site:    site,
		SiteKey: "10000000-ffff-ffff-ffff-000000000001",
	},
	captcha.Image{
		Body: []byte("GIF89a\x01\x00\x01\x00\x00\x00\x00;"),
	},
}

var site = captcha.Site{
	URL:       "https://example.com/",
	UserAgent: "Mozilla/5.0",
}

// unknown is a task no solver knows
type unknown struct{}

func (unknown) Kind() string {
	return "unknown"
}

// Run checks the solver behind dsn without reaching its service. A task it doesn't know must give
// ErrUnsupported, a canceled solve must return at once, and no error may hold the DSN's key, so give
// it a made up key unlike any other text.
func Run(t *testing.T, dsn string) {
	s, err := captcha.Open(dsn)
	if err != nil {
		t.Fatalf("captcha.Open: %v", err)
	}

	keys := secrets(dsn)

	t.Run("Unsupported", func(t *testing.T) {
		_, err := s.Solve(t.Context(), unknown{})
		if !errors.Is(err, captcha.ErrUnsupported) {
			t.Errorf("an unknown task gave %v, want captcha.ErrUnsupported", err)
		}

		noSecret(t, err, keys)
	})

	t.Run("Canceled", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		for _, task := range tasks {
			start := time.Now()
			_, err := s.Solve(ctx, task)
			if errors.Is(err, captcha.ErrUnsupported) {
				continue
			}

			if !errors.Is(err, context.Canceled) {
				t.Errorf("%s with a canceled ctx gave %v, want context.Canceled", task.Kind(), err)
			}

			if d := time.Since(start); d > canceledWithin {
				t.Errorf("%s with a canceled ctx took %s", task.Kind(), d)
			}

			noSecret(t, err, keys)
		}
	})
}

// secrets are the DSN's key and password
func secrets(dsn string) []string {
	u, err := url.Parse(dsn)
	if err != nil {
		return nil
	}

	var keys []string
	if k := u.Query().Get("key"); k != "" {
		keys = append(keys, k)
	}

	if p, ok := u.User.Password(); ok && p != "" {
		keys = append(keys, p)
	}

	return keys
}

// noSecret fails t when err holds one of keys, without printing the key
func noSecret(t *testing.T, err error, keys []string) {
	t.Helper()

	if err == nil {
		return
	}

	for _, k := range keys {
		if msg := err.Error(); strings.Contains(msg, k) {
			t.Errorf("the error holds the DSN's key: %s", strings.ReplaceAll(msg, k, "<key>"))
		}
	}
}
