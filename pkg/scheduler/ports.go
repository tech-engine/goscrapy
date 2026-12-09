package scheduler

import (
	"context"

	"github.com/tech-engine/goscrapy/pkg/engine"
)

type ITaskQueue interface {
	Push(context.Context, QueuedTask) error
	Pull(context.Context) (QueuedTask, engine.TaskHandle, error)
	Ack(context.Context, engine.TaskHandle) error
	Nack(context.Context, engine.TaskHandle) error
}

// ILaneQueue is implemented by a task queue with a queue per lane, a downloader's requests, e.g. a
// Redis key per downloader. A shared one counts every lane in Pending, in one read.
type ILaneQueue interface {
	ITaskQueue
	// called once per lane
	Lane(name string) ITaskQueue
}
