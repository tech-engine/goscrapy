package signal

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/tech-engine/goscrapy/pkg/core"
)

func TestSignalBus_ConnectAndEmit(t *testing.T) {
	bus := New[string]()
	ctx := context.Background()

	t.Run("SpiderIdle", func(t *testing.T) {
		called := false
		bus.OnSpiderIdle(func(c context.Context) {
			called = true
		})

		bus.EmitSpiderIdle(ctx)
		if !called {
			t.Error("handler not called")
		}
	})

	t.Run("ItemScraped", func(t *testing.T) {
		var capturedItem string
		item := "test-item"
		bus.OnItemScraped(func(c context.Context, i string) {
			capturedItem = i
		})

		bus.EmitItemScraped(ctx, item)
		if capturedItem != item {
			t.Errorf("expected %v, got %v", item, capturedItem)
		}
	})

	t.Run("MultipleHandlers", func(t *testing.T) {
		count := 0
		bus.OnEngineStarted(func(c context.Context) { count++ })
		bus.OnEngineStarted(func(c context.Context) { count++ })

		bus.EmitEngineStarted(ctx)
		if count != 2 {
			t.Errorf("expected 2, got %d", count)
		}
	})
}

func TestSignalBus_Robustness(t *testing.T) {
	bus := New[string]()
	ctx := context.Background()

	t.Run("SpiderErrorSignature", func(t *testing.T) {
		err := errors.New("test-error")
		called := false
		bus.OnSpiderError(func(c context.Context, e error) {
			called = true
			if e != err {
				t.Error("error mismatch")
			}
		})

		bus.EmitSpiderError(ctx, err)
		if !called {
			t.Error("handler not called")
		}
	})
}

type fakeResponse struct {
	core.IResponseReader
}

func TestSignalBus_AllSignals(t *testing.T) {
	ctx := context.Background()
	err := errors.New("test-error")
	req := &core.Request{}
	resp := &fakeResponse{}

	tests := []struct {
		name string
		on   func(*Bus[string], func(...any))
		emit func(*Bus[string])
		args []any
	}{
		{"SpiderOpened",
			func(b *Bus[string], h func(...any)) { b.OnSpiderOpened(func(c context.Context) { h(c) }) },
			func(b *Bus[string]) { b.EmitSpiderOpened(ctx) },
			[]any{ctx}},
		{"SpiderClosed",
			func(b *Bus[string], h func(...any)) { b.OnSpiderClosed(func(c context.Context) { h(c) }) },
			func(b *Bus[string]) { b.EmitSpiderClosed(ctx) },
			[]any{ctx}},
		{"SpiderError",
			func(b *Bus[string], h func(...any)) { b.OnSpiderError(func(c context.Context, e error) { h(c, e) }) },
			func(b *Bus[string]) { b.EmitSpiderError(ctx, err) },
			[]any{ctx, err}},
		{"SpiderIdle",
			func(b *Bus[string], h func(...any)) { b.OnSpiderIdle(func(c context.Context) { h(c) }) },
			func(b *Bus[string]) { b.EmitSpiderIdle(ctx) },
			[]any{ctx}},
		{"ItemScraped",
			func(b *Bus[string], h func(...any)) { b.OnItemScraped(func(c context.Context, i string) { h(c, i) }) },
			func(b *Bus[string]) { b.EmitItemScraped(ctx, "item") },
			[]any{ctx, "item"}},
		{"ItemDropped",
			func(b *Bus[string], h func(...any)) {
				b.OnItemDropped(func(c context.Context, i string, e error) { h(c, i, e) })
			},
			func(b *Bus[string]) { b.EmitItemDropped(ctx, "item", err) },
			[]any{ctx, "item", err}},
		{"ItemError",
			func(b *Bus[string], h func(...any)) {
				b.OnItemError(func(c context.Context, i string, e error) { h(c, i, e) })
			},
			func(b *Bus[string]) { b.EmitItemError(ctx, "item", err) },
			[]any{ctx, "item", err}},
		{"RequestScheduled",
			func(b *Bus[string], h func(...any)) {
				b.OnRequestScheduled(func(c context.Context, r *core.Request) { h(c, r) })
			},
			func(b *Bus[string]) { b.EmitRequestScheduled(ctx, req) },
			[]any{ctx, req}},
		{"RequestDropped",
			func(b *Bus[string], h func(...any)) {
				b.OnRequestDropped(func(c context.Context, r *core.Request, e error) { h(c, r, e) })
			},
			func(b *Bus[string]) { b.EmitRequestDropped(ctx, req, err) },
			[]any{ctx, req, err}},
		{"RequestError",
			func(b *Bus[string], h func(...any)) {
				b.OnRequestError(func(c context.Context, r *core.Request, e error) { h(c, r, e) })
			},
			func(b *Bus[string]) { b.EmitRequestError(ctx, req, err) },
			[]any{ctx, req, err}},
		{"ResponseReceived",
			func(b *Bus[string], h func(...any)) {
				b.OnResponseReceived(func(c context.Context, r core.IResponseReader) { h(c, r) })
			},
			func(b *Bus[string]) { b.EmitResponseReceived(ctx, resp) },
			[]any{ctx, resp}},
		{"EngineStarted",
			func(b *Bus[string], h func(...any)) { b.OnEngineStarted(func(c context.Context) { h(c) }) },
			func(b *Bus[string]) { b.EmitEngineStarted(ctx) },
			[]any{ctx}},
		{"EngineStopped",
			func(b *Bus[string], h func(...any)) { b.OnEngineStopped(func(c context.Context) { h(c) }) },
			func(b *Bus[string]) { b.EmitEngineStopped(ctx) },
			[]any{ctx}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			bus := New[string]()
			// no handlers yet
			tt.emit(bus)

			var got [][]any
			for i := range 2 {
				tt.on(bus, func(args ...any) {
					got = append(got, append([]any{i}, args...))
				})
			}
			tt.emit(bus)

			// handlers run in registration order with the emitted args
			want := [][]any{append([]any{0}, tt.args...), append([]any{1}, tt.args...)}
			assert.Equal(t, want, got)
		})
	}
}

func TestSignalBus_ConcurrentRegisterAndEmit(t *testing.T) {
	bus := New[string]()
	ctx := context.Background()

	var calls atomic.Int64
	var wg sync.WaitGroup
	for range 50 {
		wg.Go(func() {
			bus.OnItemScraped(func(context.Context, string) { calls.Add(1) })
		})
		wg.Go(func() { bus.EmitItemScraped(ctx, "item") })
	}
	wg.Wait()

	// no registration is lost
	before := calls.Load()
	bus.EmitItemScraped(ctx, "item")
	assert.Equal(t, before+50, calls.Load())
}

func TestSignalBus_RegisterInsideHandler(t *testing.T) {
	bus := New[string]()
	ctx := context.Background()

	inner := 0
	bus.OnSpiderIdle(func(context.Context) {
		bus.OnSpiderIdle(func(context.Context) { inner++ })
	})

	// a handler added during emit runs from the next emit
	bus.EmitSpiderIdle(ctx)
	assert.Equal(t, 0, inner)

	bus.EmitSpiderIdle(ctx)
	assert.Equal(t, 1, inner)
}
