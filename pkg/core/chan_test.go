package core

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestIsClosedChanPanic(t *testing.T) {
	ch := make(chan int)
	close(ch)

	r := func() (r any) {
		defer func() { r = recover() }()
		ch <- 1
		return nil
	}()

	assert.True(t, IsClosedChanPanic(r))
	assert.False(t, IsClosedChanPanic(nil))
	assert.False(t, IsClosedChanPanic("boom"))
}
