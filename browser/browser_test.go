package browser

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tech-engine/goscrapy/pkg/core"
)

func TestSpecRender(t *testing.T) {
	req := Steps().
		WaitFor(".quote").
		ClickIfVisible("#cookie-accept").
		ScrollDown(3).
		Screenshot().
		Capture("*/api/*").
		Render((&core.Request{}).Url("https://quotes.toscrape.com/js/"))

	assert.Equal(t, "browser", req.Downloader_)
	assert.JSONEq(t, `{"v":1,"steps":[{"do":"wait_for","sel":".quote"},{"do":"click","sel":"#cookie-accept","optional":true},{"do":"scroll_down","times":3},{"do":"screenshot"}],"capture":["*/api/*"]}`, req.Hints_[specHint])

	req = Render((&core.Request{}).Url("https://quotes.toscrape.com/js/").Downloader("cheap"))
	assert.Equal(t, "cheap", req.Downloader_)
	assert.Equal(t, `{"v":1}`, req.Hints_[specHint])
}

func TestSpecIsAValue(t *testing.T) {
	// three steps leave spare capacity, which a plain append would share
	base := Steps().WaitFor(".a").WaitFor(".b").WaitFor(".c")
	a := base.Click("#a").Capture("*/a/*")
	b := base.Click("#b").Capture("*/b/*")

	assert.Len(t, base.spec.Steps, 3)
	assert.Equal(t, "#a", a.spec.Steps[3].Selector)
	assert.Equal(t, "#b", b.spec.Steps[3].Selector)
	assert.Equal(t, []string{"*/a/*"}, a.spec.Capture)
	assert.Equal(t, []string{"*/b/*"}, b.spec.Capture)
}

func TestSpecFrom(t *testing.T) {
	s, err := specFrom(t.Context())
	require.NoError(t, err)
	assert.Equal(t, spec{V: 1}, s)

	for raw, msg := range map[string]string{
		`{"v":2}`:               "browser: unsupported spec version 2",
		`{"v":1,"session":"x"}`: `browser: unsupported spec: json: unknown field "session"`,
		`{`:                     "browser: unsupported spec",
		`{"v":1,"steps":[{"do":"hover","sel":"a"}]}`:         `browser: unsupported step "hover"`,
		`{"v":1,"steps":[{"do":"wait_for"}]}`:                "browser: step wait_for is missing its argument",
		`{"v":1,"steps":[{"do":"scroll_down"}]}`:             "browser: step scroll_down is missing its argument",
		`{"v":1,"timeout":-1}`:                               "browser: negative timeout",
		`{"v":1,"steps":[{"do":"run"}]}`:                     "browser: step run is missing its argument",
		`{"v":1,"steps":[{"do":"run","script":"pkg.gone"}]}`: "browser: unknown script pkg.gone",
		`{"v":1,"init":["pkg.gone"]}`:                        "browser: unknown init script pkg.gone",
		`{"v":1,"block_url":["*/ads/*",""]}`:                 "browser: empty block_url glob",
	} {
		ctx := core.InjectCtxValue(context.Background(), "GOSHints", map[string]string{specHint: raw})
		_, err := specFrom(ctx)
		assert.ErrorContains(t, err, msg, raw)
	}
}

func TestMatch(t *testing.T) {
	for _, tc := range []struct {
		glob, s string
		want    bool
	}{
		{"*/api/*", "https://quotes.toscrape.com/api/quotes?page=1", true},
		{"*/api/*", "https://quotes.toscrape.com/js/app.js", false},
		{"https://example.com/a", "https://example.com/a", true},
		{"https://example.com/a", "https://example.com/ab", false},
		{"https://*.example.com/*", "https://cdn.example.com/x.json", true},
		{"*.json", "https://example.com/data.json?page=1", false},
		{"*ab*ab", "abab", true},
		{"*ab*ab", "ab", false},
		{"a*a", "a", false},
		{"*", "", true},
		{"*/a?c.js", "https://example.com/abc.js", false},
		{"*/a?c.js", "https://example.com/a?c.js", true},
	} {
		assert.Equal(t, tc.want, Match(tc.glob, tc.s), "%s %s", tc.glob, tc.s)
	}
}

func TestInitScript(t *testing.T) {
	req := Steps().InitScript(initA).InitScript(initB).InitScript(initA).BlockURL("*/ads/*").Render((&core.Request{}).Url("https://example.com"))
	assert.JSONEq(t, `{"v":1,"init":["test.a","test.b"],"block_url":["*/ads/*"]}`, req.Hints_[specHint])

	assert.Panics(t, func() { NewInitScript("test.a", "window.a = 2") })
	assert.Panics(t, func() { NewInitScript("", "window.a = 1") })
	assert.Panics(t, func() { NewInitScript("test.empty", "") })
	assert.Panics(t, func() { Steps().InitScript(InitScript{}) })
}

type scripter struct{}

func (scripter) login(ctx context.Context, p *Page) error { return nil }

func TestRunNeedsANamedFunc(t *testing.T) {
	assert.NotPanics(t, func() { Steps().Run(scripter{}.login) })

	// two closures from one line would share a name
	assert.Panics(t, func() {
		Steps().Run(func(ctx context.Context, p *Page) error { return nil })
	})
	assert.Panics(t, func() { Steps().Run(nil) })
}
