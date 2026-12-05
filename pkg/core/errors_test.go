package core

import (
	"errors"
	"fmt"
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestPermanent(t *testing.T) {
	assert.Nil(t, Permanent(nil))

	base := errors.New("boom")
	err := Permanent(base)
	assert.Equal(t, "boom", err.Error())
	assert.ErrorIs(t, err, base)
	assert.True(t, IsPermanent(err))

	// still found once wrapped, e.g. by http.Client
	assert.True(t, IsPermanent(&url.Error{Op: "Get", URL: "http://example.com", Err: fmt.Errorf("x: %w", err)}))

	assert.False(t, IsPermanent(base))
	assert.False(t, IsPermanent(nil))
}
