package captchatest

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"testing"

	"github.com/tech-engine/goscrapy/captcha"
)

// solver sends every task to an address nothing listens on, a canceled ctx stops it first
type solver struct{}

func (solver) Solve(ctx context.Context, t captcha.Task) (captcha.Solution, error) {
	switch t.(type) {
	case captcha.RecaptchaV2, captcha.Turnstile:
	default:
		return captcha.Solution{}, fmt.Errorf("%w %s", captcha.ErrUnsupported, t.Kind())
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://127.0.0.1:1/createTask", nil)
	if err != nil {
		return captcha.Solution{}, err
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return captcha.Solution{}, err
	}

	resp.Body.Close()

	return captcha.Solution{}, nil
}

func init() {
	captcha.Register("captchatest", func(*url.URL) (captcha.Solver, error) {
		return solver{}, nil
	})
}

func TestRun(t *testing.T) {
	Run(t, "captchatest://?key=made-up-key")
}
