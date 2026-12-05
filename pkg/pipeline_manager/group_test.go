package pipelinemanager

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/tech-engine/goscrapy/pkg/core"
	"github.com/tech-engine/goscrapy/pkg/engine"
)

type groupNode struct {
	openErr    error
	processErr error
	// blocks Open until its ctx is cancelled
	waitCtx   bool
	opened    atomic.Int32
	processed atomic.Int32
	closed    atomic.Int32
}

func (n *groupNode) Open(ctx context.Context) error {
	n.opened.Add(1)
	if n.waitCtx {
		<-ctx.Done()
		return ctx.Err()
	}
	return n.openErr
}

func (n *groupNode) Close() { n.closed.Add(1) }

func (n *groupNode) ProcessItem(engine.IPipelineItem, core.IOutput[*dummyRecord]) error {
	n.processed.Add(1)
	return n.processErr
}

func TestGroup(t *testing.T) {
	errNode := errors.New("node failed")

	t.Run("RunsAllNodes", func(t *testing.T) {
		a, b := &groupNode{}, &groupNode{}
		g := NewGroup[*dummyRecord]()
		g.Add(a, b)

		assert.NoError(t, g.Open(t.Context()))
		assert.NoError(t, g.ProcessItem(nil, &dummyRecord{}))
		g.Close()

		for _, n := range []*groupNode{a, b} {
			assert.EqualValues(t, 1, n.opened.Load())
			assert.EqualValues(t, 1, n.processed.Load())
			assert.EqualValues(t, 1, n.closed.Load())
		}
	})

	t.Run("ReturnsNodeError", func(t *testing.T) {
		g := NewGroup[*dummyRecord]()
		g.Add(&groupNode{}, &groupNode{processErr: errNode})

		assert.ErrorIs(t, g.ProcessItem(nil, &dummyRecord{}), errNode)
	})

	t.Run("OpenErrorCancelsOthers", func(t *testing.T) {
		g := NewGroup[*dummyRecord]()
		g.Add(&groupNode{waitCtx: true}, &groupNode{openErr: errNode})

		assert.ErrorIs(t, g.Open(t.Context()), errNode)
	})

	t.Run("IgnoresNodeError", func(t *testing.T) {
		n := &groupNode{openErr: errNode, processErr: errNode}
		g := NewGroup[*dummyRecord]()
		g.Add(&groupNode{}, n)
		g.WithIgnoreError()

		assert.NoError(t, g.Open(t.Context()))
		assert.NoError(t, g.ProcessItem(nil, &dummyRecord{}))
		assert.EqualValues(t, 1, n.opened.Load())
		assert.EqualValues(t, 1, n.processed.Load())
	})
}
