package engine

import (
	"cmp"
	"context"
	"errors"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"reflect"
	"time"

	"github.com/tech-engine/goscrapy/pkg/core"
	"github.com/tech-engine/goscrapy/pkg/logger"
	"github.com/tech-engine/goscrapy/pkg/signal"

	"golang.org/x/sync/errgroup"
)

type Config[OUT any] struct {
	Scheduler        IScheduler
	WorkerPool       IWorkerPool
	PipelineManager  IPipelineManager[OUT]
	CallbackRegistry ICallbackRegistry
	Logger           core.ILogger
	Signals          *signal.Bus[OUT]
	ResultHandlers   uint
	// set when the task queue is shared across processes
	TaskCounter ITaskCounter
	// set to drop duplicate requests when they're scheduled, see core.Request.Fingerprint
	DupeStore       IDupeStore
	shutdownTimeout time.Duration
}

// how often a shared queue is checked while nothing runs locally
const idleCheckInterval = time.Second

type Engine[OUT any] struct {
	scheduler        IScheduler
	workerPool       IWorkerPool
	pipelineManager  IPipelineManager[OUT]
	callbackRegistry ICallbackRegistry
	shutdownTimeout  time.Duration
	resultHandlers   uint
	logger           core.ILogger
	activeCount      atomic.Int64
	started          atomic.Bool
	signals          *signal.Bus[OUT]
	cbNameCache      sync.Map
	taskCounter      ITaskCounter
	dupeStore        IDupeStore
	// the first rejected schedule is logged, the rest only signal
	rejected sync.Once
	// held by watchIdle while it decides, Schedule holds it for reading
	idleMu sync.RWMutex
	// last decision of watchIdle
	idle atomic.Bool
}

func New[OUT any](config *Config[OUT]) (*Engine[OUT], error) {
	if config == nil {
		config = &Config[OUT]{}
	}

	if config.Scheduler == nil {
		return nil, ErrSchedulerMissing
	}

	if config.PipelineManager == nil {
		return nil, ErrPipelineManagerMissing
	}

	if config.WorkerPool == nil {
		return nil, ErrWorkerPoolMissing
	}

	if config.CallbackRegistry == nil {
		config.CallbackRegistry = NewCallbackRegistry()
	}

	config.shutdownTimeout = max(config.shutdownTimeout, 10*time.Second)

	if config.Logger == nil {
		config.Logger = logger.EnsureLogger(config.Logger).WithName("Engine")
	}

	if config.Signals == nil {
		config.Signals = signal.New[OUT]()
	}

	engine := &Engine[OUT]{
		scheduler:        config.Scheduler,
		workerPool:       config.WorkerPool,
		pipelineManager:  config.PipelineManager,
		callbackRegistry: config.CallbackRegistry,
		shutdownTimeout:  config.shutdownTimeout,
		resultHandlers:   config.ResultHandlers,
		logger:           config.Logger,
		signals:          config.Signals,
		taskCounter:      config.TaskCounter,
		dupeStore:        config.DupeStore,
	}

	if engine.resultHandlers == 0 {
		if v := os.Getenv("ENGINE_RESULT_HANDLERS"); v != "" {
			if i, err := strconv.ParseUint(v, 10, 32); err == nil && i > 0 {
				engine.resultHandlers = uint(i)
			}
		}
	}

	if engine.resultHandlers == 0 {
		engine.resultHandlers = uint(max(runtime.NumCPU(), 4))
	}

	engine.logger.Debugf("Engine created at %p", engine)

	// wire up activity tracking to signals
	engine.signals.OnItemScraped(func(ctx context.Context, item OUT) { engine.Dec() })
	engine.signals.OnItemDropped(func(ctx context.Context, item OUT, err error) { engine.Dec() })
	engine.signals.OnItemError(func(ctx context.Context, item OUT, err error) { engine.Dec() })

	return engine, nil
}

func (e *Engine[OUT]) Start(ctx context.Context) error {
	if e.started.Swap(true) {
		return ErrAlreadyStarted
	}

	e.logger.Infof("Engine starting...")
	e.signals.EmitEngineStarted(ctx)

	// run all shutdown hooks before returning
	defer func() {
		e.logger.Infof("Shutting down engine...")
		e.signals.EmitSpiderClosed(ctx)
		e.signals.EmitEngineStopped(ctx)
		e.logger.Infof("shutdown complete.")
		e.started.Store(false)
	}()

	g, gCtx := errgroup.WithContext(ctx)

	g.Go(func() error { return e.pipelineManager.Start(gCtx) })
	g.Go(func() error { return e.scheduler.Start(gCtx) })
	g.Go(func() error { return e.workerPool.Start(gCtx) })

	if e.taskCounter != nil {
		g.Go(func() error {
			e.watchIdle(gCtx)
			return nil
		})
	}

	// track activity during open to prevent premature idle
	e.activeCount.Add(1)
	e.signals.EmitSpiderOpened(gCtx)
	e.Dec()

	// result handler pool
	for range e.resultHandlers {
		g.Go(func() error {
			for res := range e.workerPool.Results() {
				e.handleResult(gCtx, res)
			}
			return nil
			// for {
			// 	select {
			// 	case <-gCtx.Done():
			// 		return nil
			// 	case res, ok := <-m.workerPool.Results():
			// 		if !ok {
			// 			return nil
			// 		}
			// 		m.handleResult(gCtx, res)
			// 	}
			// }
		})
	}

	// pull work from scheduler and submit to worker pool
	g.Go(func() error {
		e.pull(gCtx, e.scheduler.NextRequest)
		return nil
	})

	// each lane on its own, so one waiting for its workers doesn't hold up the others
	if ls, ok := e.scheduler.(ILaneScheduler); ok {
		for _, lane := range ls.Lanes() {
			g.Go(func() error {
				e.pull(gCtx, func(ctx context.Context) (*core.Request, string, TaskHandle, error) {
					return ls.NextRequestFor(ctx, lane)
				})
				return nil
			})
		}
	}

	err := g.Wait()

	// drain any pending leftover results
	// 	for {
	// 		select {
	// 		case res := <-m.workerPool.Results():
	// 			m.workerPool.ReleaseResult(res)
	// 		default:
	// 			goto drained
	// 		}
	// 	}
	// drained:

	// no need to be called from engine, pipeline manager calls its automatically now
	// stop pipelines after workers and scheduler finish
	// m.pipelineManager.Stop()

	return err
}

// pull submits the requests next returns to the worker pool, until ctx is done
func (e *Engine[OUT]) pull(ctx context.Context, next func(context.Context) (*core.Request, string, TaskHandle, error)) {
	for {
		select {
		case <-ctx.Done(): // we immediately stop pulling new tasks
			return
		default:
			req, cbName, handle, err := next(ctx)

			if err != nil {
				// suppress warning if we are shutting down
				if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
					continue
				}
				e.logger.Warnf("failed to pull task: %v", err)
				continue
			}

			if req == nil {
				e.logger.Warn("got nil request from scheduler, retrying...")
				continue
			}

			// a shared queue counts it until here, maybe scheduled by another process
			if e.taskCounter != nil {
				e.activeCount.Add(1)
			}

			if err := e.workerPool.Submit(ctx, req, cbName, handle); err != nil {
				if !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
					e.logger.Errorf("failed to submit task: %v", err)
				}
				// counted in Schedule or when pulled
				e.activeCount.Add(-1)
				e.scheduler.Nack(handle)
			}
		}
	}
}

func (e *Engine[OUT]) handleResult(ctx context.Context, res IResult) {
	defer func() {
		e.activeCount.Add(-1)

		// notify idle if all tasks are done
		e.checkIdle(ctx)

		// acknowledge the task
		e.scheduler.Ack(res.TaskHandle())
		// release the result, cancels context and returns response to pool
		e.workerPool.ReleaseResult(res)
	}()

	if res.Error() != nil {
		// suppress expected shutdown errors
		if !errors.Is(res.Error(), context.Canceled) {
			e.logger.Errorf("request failed: %v", res.Error())
		}
		if e.signals != nil {
			e.signals.EmitSpiderError(ctx, res.Error())
		}
		return
	}

	cb, ok := e.resolve(res)
	if !ok {
		e.logger.Errorf("callback not found: %s", res.CallbackName())
		return
	}

	// run the callback
	cb(ctx, res.Response())
}

// the callback a request was scheduled with, for the engine that scheduled it. A shared queue drops it.
type scheduledCallback struct {
	name string
	cb   core.ResponseCallback
}

type callbackKey struct{ engine any }

// resolve finds a result's callback, the one its request was scheduled with, or by the name it was
// queued with for a request from a shared queue. A process that didn't schedule it has the spider's
// methods by their method name, see RegisterSpider.
func (e *Engine[OUT]) resolve(res IResult) (core.ResponseCallback, bool) {
	name := res.CallbackName()
	if req := res.Request(); req != nil && req.Ctx != nil {
		if s, ok := req.Ctx.Value(callbackKey{e}).(scheduledCallback); ok && s.name == name {
			return s.cb, true
		}
	}

	if cb, ok := e.callbackRegistry.Resolve(name); ok {
		return cb, true
	}

	// a method value is named e.g. pkg.(*Spider).ParseItem-fm
	if method, ok := strings.CutSuffix(name, "-fm"); ok {
		return e.callbackRegistry.Resolve(method[strings.LastIndexByte(method, '.')+1:])
	}
	return nil, false
}

func (e *Engine[OUT]) Schedule(req *core.Request, cb core.ResponseCallback) {
	if !e.scheduler.IsActive() {
		return
	}

	// a duplicate is dropped before it takes a queue slot or a worker
	if e.dupeStore != nil && req != nil && !req.DontFilter_ {
		if key, err := req.Fingerprint(); err != nil {
			e.logger.Warnf("can't fingerprint %s, scheduling it anyway: %v", req.URL, err)
		} else if e.dupeStore.Add(key) {
			e.logger.Debugf("duplicate request dropped: %s", req.URL)
			e.signals.EmitRequestDropped(cmp.Or(req.Ctx, context.Background()), req, ErrDuplicateRequest)
			return
		}
	}

	// a shared queue counts it until it's pulled
	counted := e.taskCounter == nil
	if counted {
		e.activeCount.Add(1)
	} else {
		// so watchIdle can't miss a request being pushed
		e.idleMu.RLock()
		defer e.idleMu.RUnlock()
		defer e.idle.Store(false)
	}

	// we get or cache callback name
	ptr := reflect.ValueOf(cb).Pointer()
	name, ok := e.cbNameCache.Load(ptr)
	if !ok {
		resolved := runtime.FuncForPC(ptr).Name()
		name, _ = e.cbNameCache.LoadOrStore(ptr, resolved)
		e.callbackRegistry.Register(resolved, cb)
	}

	// closures of one literal share a name, so the request carries its own callback
	if req != nil {
		reqCtx := req.Ctx
		if reqCtx == nil {
			reqCtx = context.Background()
		}
		req.Ctx = context.WithValue(reqCtx, callbackKey{e}, scheduledCallback{name.(string), cb})
	}

	// schedule the request
	if err := e.scheduler.Schedule(req, name.(string)); err != nil {
		e.rejected.Do(func() {
			e.logger.Warnf("schedule rejected (further errors suppressed): %v", err)
		})
		if req != nil {
			e.signals.EmitRequestDropped(req.Ctx, req, err)
		}
		if counted {
			e.activeCount.Add(-1)
		}
	}
}

// scans the spider for callback methods and registers them by name, so a process runs the ones another
// process scheduled on a shared queue. Unexported ones can't be found, a process runs those once it
// scheduled them itself.
func (e *Engine[OUT]) RegisterSpider(spider any) error {
	v := reflect.ValueOf(spider)
	t := v.Type()

	e.logger.Debugf("Discovering callbacks for spider: %T", spider)

	count := 0
	cbType := reflect.TypeFor[core.ResponseCallback]()

	for i := range t.NumMethod() {
		method := v.Method(i)
		mType := method.Type()

		if mType.ConvertibleTo(cbType) {
			cb := method.Convert(cbType).Interface().(core.ResponseCallback)
			name := t.Method(i).Name
			e.callbackRegistry.Register(name, cb)
			e.logger.Debugf("  -> registered callback: %s", name)
			count++
		}
	}

	// auto discover spider signals
	if method, ok := t.MethodByName("Open"); ok {
		if fn, ok := reflect.TypeAssert[func(context.Context)](v.Method(method.Index)); ok {
			e.signals.OnSpiderOpened(fn)
			e.logger.Debugf("  -> auto-discovered signal: Open")
		}
	}
	if method, ok := t.MethodByName("Idle"); ok {
		if fn, ok := reflect.TypeAssert[func(context.Context)](v.Method(method.Index)); ok {
			e.signals.OnSpiderIdle(fn)
			e.logger.Debugf("  -> auto-discovered signal: Idle")
		}
	}
	if method, ok := t.MethodByName("Close"); ok {
		if fn, ok := reflect.TypeAssert[func(context.Context)](v.Method(method.Index)); ok {
			e.signals.OnSpiderClosed(fn)
			e.logger.Debugf("  -> auto-discovered signal: Close")
		}
	}
	if method, ok := t.MethodByName("Error"); ok {
		if fn, ok := reflect.TypeAssert[func(context.Context, error)](v.Method(method.Index)); ok {
			e.signals.OnSpiderError(fn)
			e.logger.Debugf("  -> auto-discovered signal: Error")
		}
	}

	if count == 0 {
		return ErrNoCallbacksFound
	}

	return nil
}

func (e *Engine[OUT]) Yield(v core.IOutput[OUT]) {
	e.activeCount.Add(1)
	e.pipelineManager.Push(v)
}

func (e *Engine[OUT]) Inc() {
	e.activeCount.Add(1)
}

func (e *Engine[OUT]) Dec() {
	e.activeCount.Add(-1)
	e.checkIdle(context.Background())
}

func (e *Engine[OUT]) checkIdle(ctx context.Context) {
	// watchIdle decides for a shared queue
	if e.taskCounter == nil && e.IsIdle() {
		e.signals.EmitSpiderIdle(ctx)
	}
}

// watchIdle checks a shared queue while nothing runs locally, other processes may still add work
func (e *Engine[OUT]) watchIdle(ctx context.Context) {
	ticker := time.NewTicker(idleCheckInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}

		e.idleMu.Lock()
		idle := e.activeCount.Load() == 0
		if idle {
			n, err := e.taskCounter.Pending(ctx)
			if err != nil && ctx.Err() == nil {
				e.logger.Warnf("failed to count pending tasks: %v", err)
			}
			idle = err == nil && n == 0
		}
		wasIdle := e.idle.Swap(idle)
		e.idleMu.Unlock()

		// once per idle period, handlers may schedule more
		if idle && !wasIdle {
			e.signals.EmitSpiderIdle(ctx)
		}
	}
}

// ActiveCount returns current number of active tasks
func (e *Engine[OUT]) ActiveCount() int64 { return e.activeCount.Load() }

// IsStarted returns true if the engine has started
func (e *Engine[OUT]) IsStarted() bool { return e.started.Load() }

// IsIdle returns true if the engine has started and has no work left, in every process for a shared queue
func (e *Engine[OUT]) IsIdle() bool {
	if !e.started.Load() || e.activeCount.Load() != 0 {
		return false
	}
	return e.taskCounter == nil || e.idle.Load()
}

func (e *Engine[OUT]) WithLogger(loggerIn core.ILogger) core.IEngine[OUT] {
	loggerIn = logger.EnsureLogger(loggerIn)
	e.logger = loggerIn.WithName("Engine")
	return e
}
