package engine

import (
	"context"

	"github.com/tech-engine/goscrapy/pkg/core"
)

type IPipelineManager[OUT any] interface {
	Start(context.Context) error
	Push(core.IOutput[OUT])
	Add(...IPipeline[OUT])
	Stop()
}

type IPipeline[OUT any] interface {
	Open(context.Context) error
	ProcessItem(IPipelineItem, core.IOutput[OUT]) error
	Close()
}

type IPipelineItem interface {
	Set(key string, value any) error
	Get(key string) (any, bool)
	Del(key string)
	Clear()
	Keys() []string
}

type Resetter interface {
	Reset()
}

type IResult interface {
	Request() *core.Request
	Response() core.IResponseReader
	CallbackName() string
	TaskHandle() TaskHandle
	Error() error
	Release()
}

type TaskHandle = core.TaskHandle

type IScheduler interface {
	Start(context.Context) error
	Schedule(req *core.Request, cbName string) error
	// for external checking if the scheduler is active (not stopped)
	IsActive() bool
	NextRequest(ctx context.Context) (*core.Request, string, TaskHandle, error)
	Ack(handle TaskHandle) error
	Nack(handle TaskHandle) error
}

// ILaneScheduler is implemented by a scheduler with a queue per lane, a downloader's requests. The
// engine pulls each lane on its own, so one waiting for its workers doesn't hold up the others.
type ILaneScheduler interface {
	IScheduler
	// the lanes NextRequestFor pulls, the other requests come from NextRequest
	Lanes() []string
	NextRequestFor(ctx context.Context, lane string) (*core.Request, string, TaskHandle, error)
}

// ITaskCounter is implemented by task queues shared across processes, e.g. Redis,
// so the engine is idle only once every process is done.
type ITaskCounter interface {
	// tasks queued or in flight in every process, read atomically
	Pending(context.Context) (int64, error)
}

type IWorkerPool interface {
	Start(context.Context) error
	Submit(ctx context.Context, req *core.Request, cbName string, handle TaskHandle) error
	Results() <-chan IResult
	ReleaseResult(IResult)
}

type ICallbackRegistry interface {
	Register(string, core.ResponseCallback)
	Resolve(string) (core.ResponseCallback, bool)
	Deregister(string)
}
