package css

import (
	"testing"

	"github.com/andybalholm/cascadia"
	"github.com/stretchr/testify/assert"
)

func TestCompile(t *testing.T) {
	// a comma inside parens, quotes or an escape doesn't split the selector
	single := []string{
		"h1",
		"article.product_pod h3 a",
		"a:not(.x, .y)",
		"a[title='x, y']",
		`p:contains("a, b")`,
		`a\,b`,
		"p::before",
	}

	for _, s := range single {
		m, err := Compile(s)
		assert.NoError(t, err, s)

		_, isGroup := m.(cascadia.SelectorGroup)
		assert.False(t, isGroup, s)
	}

	lists := []string{
		"h1, h2",
		"h1,h2",
		" h1 , h2 ",
		"a:not(.x, .y), p",
		"a::before, p",
	}

	for _, s := range lists {
		m, err := Compile(s)
		assert.NoError(t, err, s)

		group, isGroup := m.(cascadia.SelectorGroup)
		assert.True(t, isGroup, s)
		assert.Len(t, group, 2, s)

		_, cached := cache.Load(s)
		assert.True(t, cached, s)
	}

	invalid := []string{
		"",
		" ",
		"h1,",
		",h1",
		"h1,,h2",
		"a@href",
		"h1, a@href",
	}

	for _, s := range invalid {
		_, err := Compile(s)
		assert.Error(t, err, s)

		_, cached := cache.Load(s)
		assert.False(t, cached, s)
	}
}
