package css

import (
	"sync"

	"github.com/andybalholm/cascadia"
)

// cache for parsed selectors
var cache sync.Map

// Compile parses a css selector, or a comma separated list of them like "h1, h2".
func Compile(selector string) (cascadia.Matcher, error) {
	if m, ok := cache.Load(selector); ok {
		return m.(cascadia.Matcher), nil
	}

	group, err := cascadia.ParseGroupWithPseudoElements(selector)
	if err != nil {
		return nil, err
	}

	// a list of one matches like its selector, skip the group
	var m cascadia.Matcher = group
	if len(group) == 1 {
		m = group[0]
	}

	cache.Store(selector, m)

	return m, nil
}
