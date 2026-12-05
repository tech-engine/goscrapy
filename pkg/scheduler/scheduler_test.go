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

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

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

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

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
