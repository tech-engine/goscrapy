package core

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
)

type fakeEngine struct {
	IEngine[int]
	scheduled *Request
	yielded   IOutput[int]
}

func (e *fakeEngine) Schedule(req *Request, cb ResponseCallback) { e.scheduled = req }
func (e *fakeEngine) Yield(out IOutput[int])                     { e.yielded = out }

type fakePool struct{}

func (fakePool) Acquire(ctx context.Context) *Request { return &Request{Ctx: ctx} }

type fakeOutput struct{ IOutput[int] }

func TestCore(t *testing.T) {
	eng := &fakeEngine{}
	c := New(eng, fakePool{})

	req := c.Request(t.Context())
	assert.Equal(t, t.Context(), req.Ctx)

	c.Parse(req, nil)
	assert.Same(t, req, eng.scheduled)

	out := &fakeOutput{}
	c.Yield(out)
	assert.Same(t, out, eng.yielded)
}
