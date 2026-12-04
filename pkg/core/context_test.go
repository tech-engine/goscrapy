package core

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestCtxValue(t *testing.T) {
	ctx := InjectCtxValue(t.Context(), "key", 1)
	assert.Equal(t, 1, ExtractCtxValue(ctx, "key"))
	assert.Nil(t, ExtractCtxValue(ctx, "missing"))
}
