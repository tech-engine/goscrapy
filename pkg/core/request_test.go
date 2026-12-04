package core

import (
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestRequestMetaKeepsAllKeys(t *testing.T) {
	req := &Request{}
	for i := range 30 {
		req.Meta(strconv.Itoa(i), i)
	}

	assert.Len(t, req.Meta_, 30)
}
