package request

import (
	"context"
	"net/http"

	"github.com/tech-engine/goscrapy/pkg/core"
)

// Pool hands out new requests. They are not reused as user code and responses can still hold them.
type Pool struct{}

func NewPool() *Pool {
	return &Pool{}
}

// returns a new request.
// Defaults: Method(GET)
func (p *Pool) Acquire(ctx context.Context) *core.Request {
	return &core.Request{
		Ctx:     ctx,
		Method_: http.MethodGet,
		Header_: make(http.Header),
	}
}
