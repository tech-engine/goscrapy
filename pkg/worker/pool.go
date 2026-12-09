package worker

import (
	"context"
	"io"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tech-engine/goscrapy/pkg/core"
	"github.com/tech-engine/goscrapy/pkg/engine"
	"github.com/tech-engine/goscrapy/pkg/logger"
	"github.com/tech-engine/goscrapy/pkg/signal"
	ts "github.com/tech-engine/goscrapy/pkg/telemetry/stats"
	"github.com/tech-engine/goscrapy/pkg/utils"
)

var discardBufPool = sync.Pool{
	New: func() any {
		b := make([]byte, 32*1024)
		return &b
	},
}

type Config struct {
	Executor      IExecutor
	Results       chan engine.IResult
	QueueSize     int
	Autoscaler    *AutoscalerConfig
	Logger        core.ILogger
	EnableMetrics bool
	Signals       signal.RequestBus
	Lanes         *LanesConfig
}

// WorkerPoolSnapshot is returned by the worker pool collector.
type WorkerPoolSnapshot struct {
	ActiveWorkers  int32
	QueueDepth     int
	QueueCapacity  int
	TasksSubmitted uint64
	TasksDropped   uint64
}

// poolMetrics groups telemetry only fields for the worker pool.
type poolMetrics struct {
	enabled        bool
	_pad1          [7]uint64
	tasksSubmitted atomic.Uint64
	_pad2          [7]uint64
	tasksDropped   atomic.Uint64
	_pad3          [7]uint64
}

func (m *poolMetrics) recordSubmit() {
	if m.enabled {
		m.tasksSubmitted.Add(1)
	}
}

func (m *poolMetrics) recordDrop() {
	if m.enabled {
		m.tasksDropped.Add(1)
	}
}

func (m *poolMetrics) snapshot(activeWorkers int32, queueDepth, queueCap int) WorkerPoolSnapshot {
	return WorkerPoolSnapshot{
		ActiveWorkers:  activeWorkers,
		QueueDepth:     queueDepth,
		QueueCapacity:  queueCap,
		TasksSubmitted: m.tasksSubmitted.Load(),
		TasksDropped:   m.tasksDropped.Load(),
	}
}

type workerPool struct {
	executor         IExecutor
	results          chan engine.IResult
	workerTaskBuffer chan *workTask
	workerTaskPool   sync.Pool
	resultPool       sync.Pool
	autoscaler       *autoscaler
	activeWorkers    atomic.Int32
	lastWorkerID     atomic.Uint32
	responsePool     sync.Pool
	logger           core.ILogger
	wg               sync.WaitGroup
	metrics          poolMetrics
	signals          signal.RequestBus
	isActive         atomic.Bool
	maxDrainBytes    int64
	lanes            map[string]*lane
}

func (p *workerPool) Name() string { return "WorkerPool" }

func (p *workerPool) Snapshot() ts.ComponentSnapshot {
	return p.metrics.snapshot(
		p.activeWorkers.Load(),
		len(p.workerTaskBuffer),
		cap(p.workerTaskBuffer),
	)
}

func NewPool(config *Config) (engine.IWorkerPool, error) {
	if config == nil {
		config = &Config{}
	}

	if config.Logger == nil {
		config.Logger = logger.EnsureLogger(nil).WithName("WorkerPool")
	}

	if config.Executor == nil {
		return nil, ErrExecutorRequired
	}

	// defaults

	queueSize := config.QueueSize
	if queueSize <= 0 {
		queueSize = 1000
	}

	results := config.Results
	if results == nil {
		results = make(chan engine.IResult, queueSize)
	}

	p := &workerPool{
		executor:         config.Executor,
		results:          results,
		workerTaskBuffer: make(chan *workTask, queueSize),
		logger:           logger.EnsureLogger(config.Logger).WithName("WorkerPool"),
		metrics:          poolMetrics{enabled: config.EnableMetrics},
		signals:          config.Signals,
		maxDrainBytes:    32 * 1024, // default 32KB
	}

	if v := os.Getenv("POOL_MAX_DRAIN_BYTES"); v != "" {
		if parsed, err := strconv.ParseInt(v, 10, 64); err == nil && parsed >= 0 {
			p.maxDrainBytes = parsed
		}
	}

	if config.Autoscaler == nil {
		config.Autoscaler = &AutoscalerConfig{}
	}

	maxWorkers := config.Autoscaler.MaxWorkers
	minWorkers := config.Autoscaler.MinWorkers
	scalingFactor := config.Autoscaler.ScalingFactor

	if maxWorkers == 0 {
		if m := os.Getenv("AUTOSCALER_MAX_WORKERS"); m != "" {
			if v, err := strconv.ParseUint(m, 10, 32); err == nil {
				maxWorkers = uint32(v)
			}
		}
		// Fallback to adaptive default
		if maxWorkers == 0 {
			maxWorkers = max(uint32(runtime.NumCPU()*8), 16)
		}
	}

	if minWorkers == 0 {
		if m := os.Getenv("AUTOSCALER_MIN_WORKERS"); m != "" {
			if v, err := strconv.ParseUint(m, 10, 32); err == nil {
				minWorkers = uint32(v)
			}
		} else {
			minWorkers = maxWorkers / 2
		}
	}

	maxWorkers = max(maxWorkers, minWorkers)

	if scalingFactor <= 0 {
		if v := os.Getenv("AUTOSCALER_SCALING_FACTOR"); v != "" {
			if v, err := strconv.ParseFloat(v, 32); err == nil && v > 0 {
				scalingFactor = float32(v)
			}
		}
	}
	if scalingFactor <= 0 {
		scalingFactor = 1.0
	}

	scalingWindow := 5 * time.Second
	if config.Autoscaler.ScalingWindow > 0 {
		scalingWindow = config.Autoscaler.ScalingWindow
	}

	emaAlpha := float32(0.3)
	if config.Autoscaler.EMAAlpha > 0 {
		emaAlpha = config.Autoscaler.EMAAlpha
	}

	autoscalerConfig := &AutoscalerConfig{
		MaxWorkers:    maxWorkers,
		MinWorkers:    minWorkers,
		ScalingFactor: scalingFactor,
		ScalingWindow: scalingWindow,
		EMAAlpha:      emaAlpha,
		currentWorkerCntFn: func() int32 {
			return p.activeWorkers.Load()
		},
		spawnWorkerFn: func(ctx context.Context) {
			p.spawnWorker(ctx)
		},
		despawnWorkerFn: func() {
			p.despawnWorker()
		},
		logger: config.Logger,
	}

	p.autoscaler = newAutoscaler(autoscalerConfig)

	p.responsePool.New = func() any {
		return &response{}
	}

	p.workerTaskPool.New = func() any {
		return &workTask{}
	}

	p.resultPool.New = func() any {
		return &result{}
	}

	if config.Lanes != nil {
		size := queueSize
		if config.Lanes.Unbuffered {
			size = 0
		}
		for name, workers := range config.Lanes.Workers {
			if workers <= 0 {
				continue
			}
			if p.lanes == nil {
				p.lanes = make(map[string]*lane)
			}
			name = strings.ToLower(name)
			p.lanes[name] = &lane{name: name, workers: workers, tasks: make(chan *workTask, size)}
		}
	}

	p.isActive.Store(true)
	return p, nil
}

func (p *workerPool) Start(ctx context.Context) error {
	p.autoscaler.SetDesired(uint32(p.autoscaler.minWorkers))
	for i := uint16(0); i < p.autoscaler.minWorkers; i++ {
		p.spawnWorker(ctx)
	}

	for _, l := range p.lanes {
		for range l.workers {
			p.spawnLaneWorker(ctx, l)
		}
	}

	p.wg.Go(func() {
		p.autoscaler.Start(ctx)
	})

	// wait for shutdown
	<-ctx.Done()
	return p.stop()
}

func (p *workerPool) stop() error {
	if !p.isActive.Swap(false) {
		return nil
	}

	p.logger.Debug("Waiting for workers to finish...")
	// there could still be inflight tasks in the executor, so we wait for all workers to finish
	p.wg.Wait()

	// next we close the results channel
	// by the time execution reaches here, all workers must have already exited
	// so it's safe to close this channel without the fear of panic
	// in workers' Start method.
	// Closing this channel will also signal the engine
	close(p.results)

	p.logger.Debug("Worker pool shut down.")
	return nil
}

func (p *workerPool) spawnWorker(ctx context.Context) {
	id := uint16(p.lastWorkerID.Add(1))
	p.activeWorkers.Add(1)

	w := NewWorker(id, p.executor, p.workerTaskBuffer, p.results, &p.responsePool, &p.workerTaskPool, &p.resultPool, p)

	p.wg.Go(func() {
		defer p.activeWorkers.Add(-1)
		_ = w.Start(ctx)
	})
}

// lane workers live as long as the pool, they aren't in activeWorkers, which the autoscaler scales
func (p *workerPool) spawnLaneWorker(ctx context.Context, l *lane) {
	id := uint16(p.lastWorkerID.Add(1))

	w := NewWorker(id, p.executor, l.tasks, p.results, &p.responsePool, &p.workerTaskPool, &p.resultPool, p)
	w.lane = l

	p.wg.Go(func() {
		_ = w.Start(ctx)
	})
}

// despawnWorker sends a poison pill (nil) to the task buffer, causing one
// idle worker to exit its loop and terminate
func (p *workerPool) despawnWorker() {
	select {
	case p.workerTaskBuffer <- nil:
	default:
	}
}

func (p *workerPool) Submit(ctx context.Context, req *core.Request, callbackName string, handle core.TaskHandle) (err error) {
	var task *workTask

	if !p.isActive.Load() {
		return ErrPoolClosed
	}

	if err := ctx.Err(); err != nil {
		return err
	}

	// a lane's requests wait for its workers, the rest for the shared ones
	tasks := p.workerTaskBuffer
	if l := p.lane(req); l != nil {
		tasks = l.tasks
	} else {
		p.autoscaler.OnTaskArrival()
	}

	task = p.workerTaskPool.Get().(*workTask)
	task.req = req
	task.callbackName = callbackName
	task.taskHandle = handle

	if !utils.CancelOrSend(ctx, tasks, task) {
		task.req = nil
		task.taskHandle = nil
		p.workerTaskPool.Put(task)
		return ctx.Err()
	}

	p.metrics.recordSubmit()
	if p.signals != nil {
		p.signals.EmitRequestScheduled(ctx, req)
	}
	return nil
}

func (p *workerPool) lane(req *core.Request) *lane {
	if req == nil {
		return nil
	}
	return p.lanes[req.Downloader_]
}

// Lanes returns a stats collector for each lane
func (p *workerPool) Lanes() []ts.IStatsCollector {
	colls := make([]ts.IStatsCollector, 0, len(p.lanes))
	for _, l := range p.lanes {
		colls = append(colls, l)
	}
	return colls
}

func (p *workerPool) Results() <-chan engine.IResult {
	return p.results
}

func (p *workerPool) ReleaseResult(res engine.IResult) {
	if res == nil {
		return
	}

	// drain and close body before cancel to ensure connection reuse
	if resp, ok := res.Response().(*response); ok {
		if resp.body != nil {
			bufPtr := discardBufPool.Get().(*[]byte)
			buf := *bufPtr

			// limit reader prevents hang on large body
			io.CopyBuffer(io.Discard, io.LimitReader(resp.body, p.maxDrainBytes), buf)

			discardBufPool.Put(bufPtr)
			resp.body.Close()
		}

		resp.Reset()
		p.responsePool.Put(resp)
	}

	// now cancel the context (connection stays alive for reuse)
	res.Release()

	// return result to pool
	if r, ok := res.(*result); ok {
		r.Reset()
		p.resultPool.Put(r)
	}
}
