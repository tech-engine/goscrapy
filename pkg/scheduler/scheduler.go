package scheduler

import (
	"context"
	"fmt"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/tech-engine/goscrapy/pkg/core"
	"github.com/tech-engine/goscrapy/pkg/engine"
	"github.com/tech-engine/goscrapy/pkg/logger"
)

type Config struct {
	WorkQueueSize uint64 // currently mainly used for inMemTaskQueue's buffer size, but can also be used for prefetching hint later
	Logger        core.ILogger
	TaskQueue     ITaskQueue // Default: inMemTaskQueue
	Lanes         *LanesConfig
}

// LanesConfig gives downloaders' requests queues of their own, pulled by NextRequestFor, see ILaneQueue
type LanesConfig struct {
	Downloaders []string
}

type QueuedTask struct {
	Request      *core.Request
	CallbackName string
}

type scheduler struct {
	taskQueue ITaskQueue
	logger    core.ILogger
	isActive  atomic.Bool

	// queues of the lanes this process pulls, by downloader
	lanes map[string]ITaskQueue
	// shared across processes, so another one may pull a lane this one doesn't
	shared bool
	mu     sync.Mutex
	// queues of the lanes left to other processes
	others map[string]ITaskQueue
}

// laneHandle is the handle of a lane's task, with the queue that acks it
type laneHandle struct {
	queue  ITaskQueue
	handle engine.TaskHandle
}

func New(config *Config) (engine.IScheduler, error) {
	if config == nil {
		config = &Config{}
	}

	if config.Logger == nil {
		config.Logger = logger.EnsureLogger(nil).WithName("Scheduler")
	}

	if config.WorkQueueSize == 0 {
		if v := os.Getenv("SCHEDULER_WORK_QUEUE_SIZE"); v != "" {
			if q, err := strconv.ParseUint(v, 10, 64); err == nil && q > 0 {
				config.WorkQueueSize = q
			}
		}
		if config.WorkQueueSize == 0 {
			config.WorkQueueSize = SCHEDULER_DEFAULT_WORK_QUEUE_SIZE
		}
	}

	if config.TaskQueue == nil {
		config.TaskQueue = newInMemoryTaskQueue(config.WorkQueueSize)
	}

	s := &scheduler{
		taskQueue: config.TaskQueue,
		lanes:     make(map[string]ITaskQueue),
		others:    make(map[string]ITaskQueue),
		logger:    config.Logger,
	}

	_, s.shared = config.TaskQueue.(engine.ITaskCounter)

	var names []string
	if config.Lanes != nil {
		names = config.Lanes.Downloaders
	}

	if lq, ok := config.TaskQueue.(ILaneQueue); ok {
		for _, name := range names {
			name = strings.ToLower(name)
			if name == "" || name == "default" || s.lanes[name] != nil {
				continue
			}
			s.lanes[name] = lq.Lane(name)
		}
	} else if len(names) > 0 {
		s.logger.Warn("task queue has no lanes, every downloader's requests share it")
	}

	s.isActive.Store(true)

	return s, nil
}

func (s *scheduler) Start(ctx context.Context) error {
	s.logger.Info("Starting scheduler")

	<-ctx.Done()
	s.Stop()
	return nil
}

func (s *scheduler) Stop() {

	if !s.isActive.Swap(false) {
		return
	}

	s.logger.Info("stopped")
}

func (s *scheduler) IsActive() bool {
	return s.isActive.Load()
}

func (s *scheduler) Schedule(req *core.Request, cbName string) error {
	if !s.IsActive() {
		return ErrSchedulerStopped
	}

	task := QueuedTask{
		Request:      req,
		CallbackName: cbName,
	}

	return s.queue(req).Push(context.Background(), task)
}

// queue is the one of the request's downloader. One this process doesn't have waits in its lane of a
// shared queue for a process that has it, else it fails from the default lane, as without lanes.
func (s *scheduler) queue(req *core.Request) ITaskQueue {
	if req == nil || req.Downloader_ == "" || req.Downloader_ == "default" {
		return s.taskQueue
	}

	if q, ok := s.lanes[req.Downloader_]; ok {
		return q
	}

	lq, ok := s.taskQueue.(ILaneQueue)
	if !ok || !s.shared {
		return s.taskQueue
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	q, ok := s.others[req.Downloader_]
	if !ok {
		s.logger.Warnf("no downloader %q here, its requests wait for a process that has it", req.Downloader_)
		q = lq.Lane(req.Downloader_)
		s.others[req.Downloader_] = q
	}
	return q
}

// Lanes returns the lanes this process pulls with NextRequestFor
func (s *scheduler) Lanes() []string {
	return slices.Sorted(maps.Keys(s.lanes))
}

func (s *scheduler) NextRequest(ctx context.Context) (*core.Request, string, engine.TaskHandle, error) {
	return s.next(ctx, s.taskQueue)
}

func (s *scheduler) NextRequestFor(ctx context.Context, lane string) (*core.Request, string, engine.TaskHandle, error) {
	q, ok := s.lanes[lane]
	if !ok {
		return nil, "", nil, fmt.Errorf("%w %q", ErrUnknownLane, lane)
	}

	req, cbName, handle, err := s.next(ctx, q)
	if req == nil {
		return req, cbName, handle, err
	}
	return req, cbName, laneHandle{q, handle}, nil
}

func (s *scheduler) next(ctx context.Context, q ITaskQueue) (*core.Request, string, engine.TaskHandle, error) {
	if !s.IsActive() {
		return nil, "", nil, ErrSchedulerStopped
	}

	qTask, handle, err := q.Pull(ctx)

	if err != nil {
		return nil, "", nil, err
	}

	if qTask.Request == nil {
		return nil, "", nil, nil
	}

	req := qTask.Request
	cbName := qTask.CallbackName

	return req, cbName, handle, nil
}

// currently passing is a background context,
// but will see later if we need need another context
func (s *scheduler) Ack(handle engine.TaskHandle) error {
	if h, ok := handle.(laneHandle); ok {
		return h.queue.Ack(context.Background(), h.handle)
	}
	return s.taskQueue.Ack(context.Background(), handle)
}

func (s *scheduler) Nack(handle engine.TaskHandle) error {
	if h, ok := handle.(laneHandle); ok {
		return h.queue.Nack(context.Background(), h.handle)
	}
	return s.taskQueue.Nack(context.Background(), handle)
}
