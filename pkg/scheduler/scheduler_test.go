package scheduler

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tech-engine/goscrapy/pkg/core"
	"github.com/tech-engine/goscrapy/pkg/engine"
)

func TestScheduler_New(t *testing.T) {
	s, err := New(nil)
	require.NoError(t, err)
	assert.NotNil(t, s)
}

func TestScheduler_ScheduleAndNextRequest(t *testing.T) {
	s, err := New(&Config{
		WorkQueueSize: 10,
	})
	require.NoError(t, err)

	ctx := t.Context()

	go s.Start(ctx)

	req := &core.Request{URL: nil}
	cbName := "test_cb"

	err = s.Schedule(req, cbName)
	assert.NoError(t, err)

	pickedReq, pickedCb, handle, err := s.NextRequest(ctx)
	assert.NoError(t, err)
	assert.Equal(t, req, pickedReq)
	assert.Equal(t, cbName, pickedCb)
	assert.NotNil(t, handle)
}

func TestScheduler_AckNack(t *testing.T) {
	s, err := New(&Config{
		WorkQueueSize: 10,
	})
	require.NoError(t, err)

	ctx := t.Context()

	go s.Start(ctx)

	req := &core.Request{}
	_ = s.Schedule(req, "cb")

	_, _, handle, _ := s.NextRequest(ctx)

	// test Ack
	err = s.Ack(handle)
	assert.NoError(t, err)

	// test Nack
	err = s.Nack(handle)
	assert.NoError(t, err)
}

type fakeTaskQueue struct {
	ITaskQueue
	task QueuedTask
	err  error
}

func (q *fakeTaskQueue) Pull(context.Context) (QueuedTask, engine.TaskHandle, error) {
	return q.task, "handle", q.err
}

func TestScheduler_Stop(t *testing.T) {
	s, err := New(nil)
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		s.Start(ctx)
		close(done)
	}()

	cancel()
	<-done
	assert.False(t, s.IsActive())

	// stopping twice is fine
	s.(*scheduler).Stop()

	assert.ErrorIs(t, s.Schedule(&core.Request{}, "cb"), ErrSchedulerStopped)
	_, _, _, err = s.NextRequest(t.Context())
	assert.ErrorIs(t, err, ErrSchedulerStopped)
}

func TestScheduler_QueueFull(t *testing.T) {
	s, err := New(&Config{WorkQueueSize: 1})
	require.NoError(t, err)

	require.NoError(t, s.Schedule(&core.Request{}, "cb"))
	assert.ErrorIs(t, s.Schedule(&core.Request{}, "cb"), ErrTaskQueueFull)
}

func TestScheduler_WorkQueueSizeEnv(t *testing.T) {
	t.Setenv("SCHEDULER_WORK_QUEUE_SIZE", "1")
	s, err := New(nil)
	require.NoError(t, err)

	require.NoError(t, s.Schedule(&core.Request{}, "cb"))
	assert.ErrorIs(t, s.Schedule(&core.Request{}, "cb"), ErrTaskQueueFull)
}

func TestScheduler_NextRequestCancelled(t *testing.T) {
	s, err := New(nil)
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, _, _, err = s.NextRequest(ctx)
	assert.ErrorIs(t, err, context.Canceled)
}

func TestScheduler_TaskQueue(t *testing.T) {
	errPull := errors.New("pull failed")

	// queue errors are passed on
	s, err := New(&Config{TaskQueue: &fakeTaskQueue{err: errPull}})
	require.NoError(t, err)
	_, _, _, err = s.NextRequest(t.Context())
	assert.ErrorIs(t, err, errPull)

	// a task without a request gives a nil request
	s, err = New(&Config{TaskQueue: &fakeTaskQueue{}})
	require.NoError(t, err)
	req, cbName, handle, err := s.NextRequest(t.Context())
	assert.NoError(t, err)
	assert.Nil(t, req)
	assert.Empty(t, cbName)
	assert.Nil(t, handle)
}

// laneTestQueue keeps what each lane gets
type laneTestQueue struct {
	tasks  []QueuedTask
	acked  []engine.TaskHandle
	nacked []engine.TaskHandle
	lanes  map[string]*laneTestQueue
}

func (q *laneTestQueue) Push(_ context.Context, task QueuedTask) error {
	q.tasks = append(q.tasks, task)
	return nil
}

func (q *laneTestQueue) Pull(context.Context) (QueuedTask, engine.TaskHandle, error) {
	task := q.tasks[0]
	q.tasks = q.tasks[1:]
	return task, task.CallbackName, nil
}

func (q *laneTestQueue) Ack(_ context.Context, handle engine.TaskHandle) error {
	q.acked = append(q.acked, handle)
	return nil
}

func (q *laneTestQueue) Nack(_ context.Context, handle engine.TaskHandle) error {
	q.nacked = append(q.nacked, handle)
	return nil
}

func (q *laneTestQueue) Lane(name string) ITaskQueue {
	if q.lanes == nil {
		q.lanes = make(map[string]*laneTestQueue)
	}
	q.lanes[name] = &laneTestQueue{}
	return q.lanes[name]
}

// sharedLaneTestQueue is shared across processes
type sharedLaneTestQueue struct {
	laneTestQueue
}

func (q *sharedLaneTestQueue) Pending(context.Context) (int64, error) { return 0, nil }

func TestScheduler_Lanes(t *testing.T) {
	s, err := New(&Config{WorkQueueSize: 10, Lanes: &LanesConfig{Downloaders: []string{"Browser", "default", ""}}})
	require.NoError(t, err)

	ls, ok := s.(engine.ILaneScheduler)
	require.True(t, ok)
	assert.Equal(t, []string{"browser"}, ls.Lanes())

	render := (&core.Request{}).Downloader("browser")
	plain := &core.Request{}
	// a downloader this process doesn't have fails from the default lane, as without lanes
	other := (&core.Request{}).Downloader("other")
	for _, req := range []*core.Request{render, plain, other} {
		require.NoError(t, s.Schedule(req, "cb"))
	}

	req, _, handle, err := ls.NextRequestFor(t.Context(), "browser")
	require.NoError(t, err)
	assert.Same(t, render, req)
	assert.NotNil(t, handle)

	for _, want := range []*core.Request{plain, other} {
		req, _, _, err := s.NextRequest(t.Context())
		require.NoError(t, err)
		assert.Same(t, want, req)
	}

	_, _, _, err = ls.NextRequestFor(t.Context(), "other")
	assert.ErrorIs(t, err, ErrUnknownLane)
}

func TestScheduler_SharedLanes(t *testing.T) {
	q := &sharedLaneTestQueue{}
	s, err := New(&Config{TaskQueue: q, Lanes: &LanesConfig{Downloaders: []string{"browser"}}})
	require.NoError(t, err)

	require.NoError(t, s.Schedule((&core.Request{}).Downloader("browser"), "render"))
	// a downloader this process doesn't have is left to another one
	require.NoError(t, s.Schedule((&core.Request{}).Downloader("stealth"), "stealth"))
	require.NoError(t, s.Schedule((&core.Request{}).Downloader("stealth"), "stealth"))
	require.NoError(t, s.Schedule(&core.Request{}, "plain"))

	assert.Len(t, q.tasks, 1)
	assert.Len(t, q.lanes["browser"].tasks, 1)
	assert.Len(t, q.lanes["stealth"].tasks, 2, "a lane's queue is made once")

	ls := s.(engine.ILaneScheduler)
	assert.Equal(t, []string{"browser"}, ls.Lanes())

	// a lane's handle goes back to its queue
	_, cbName, handle, err := ls.NextRequestFor(t.Context(), "browser")
	require.NoError(t, err)
	assert.Equal(t, "render", cbName)
	require.NoError(t, s.Ack(handle))
	require.NoError(t, s.Nack(handle))
	assert.Equal(t, []engine.TaskHandle{"render"}, q.lanes["browser"].acked)
	assert.Equal(t, []engine.TaskHandle{"render"}, q.lanes["browser"].nacked)
	assert.Empty(t, q.acked)
	assert.Empty(t, q.nacked)
}

func TestScheduler_QueueWithoutLanes(t *testing.T) {
	q := &laneTestQueue{}
	s, err := New(&Config{TaskQueue: struct{ ITaskQueue }{q}, Lanes: &LanesConfig{Downloaders: []string{"browser"}}})
	require.NoError(t, err)

	// every downloader's requests share it
	require.NoError(t, s.Schedule((&core.Request{}).Downloader("browser"), "render"))
	assert.Len(t, q.tasks, 1)
	assert.Empty(t, s.(engine.ILaneScheduler).Lanes())
}
