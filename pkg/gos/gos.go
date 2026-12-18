package gos

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	ossignal "os/signal"
	"sync"
	"sync/atomic"
	"syscall"

	"github.com/tech-engine/goscrapy/internal/request"
	"github.com/tech-engine/goscrapy/pkg/core"
	"github.com/tech-engine/goscrapy/pkg/downloader"
	"github.com/tech-engine/goscrapy/pkg/engine"
	"github.com/tech-engine/goscrapy/pkg/executor"
	httpAdapter "github.com/tech-engine/goscrapy/pkg/executor_adapters/http_native"
	"github.com/tech-engine/goscrapy/pkg/logger"
	"github.com/tech-engine/goscrapy/pkg/middlewaremanager"
	pipelinemanager "github.com/tech-engine/goscrapy/pkg/pipeline_manager"
	"github.com/tech-engine/goscrapy/pkg/scheduler"
	"github.com/tech-engine/goscrapy/pkg/signal"
	ts "github.com/tech-engine/goscrapy/pkg/telemetry/stats"
	"github.com/tech-engine/goscrapy/pkg/worker"
)

type Config struct {
	Client *http.Client
	// used by requests with req.Downloader(name), they win over DOWNLOADER_<NAME>
	Downloaders map[string]http.RoundTripper
	Logger      core.ILogger
	TaskQueue   scheduler.ITaskQueue
	Autoscaler  *worker.AutoscalerConfig
	// drops duplicate requests when they're scheduled, e.g. engine.NewDupeStore(0), nil keeps them
	DupeStore engine.IDupeStore
}

func DefaultConfig() *Config {
	return &Config{
		Client: DefaultHTTPClient(),
	}
}

type App[OUT any] struct {
	*core.Core[OUT]
	Engine            core.IEngine[OUT]
	PipelineManager   engine.IPipelineManager[OUT]
	Scheduler         engine.IScheduler
	WorkerPool        engine.IWorkerPool
	Executor          worker.IExecutor
	MiddlewareManager IMiddlewareManager
	httpClient        *http.Client
	router            *downloader.Router
	logger            core.ILogger
	hub               *ts.TelemetryHub
	cancelableSignal  *cancelableSignal
	signals           *signal.Bus[OUT]
	lastErr           error
	wg                sync.WaitGroup
	spiderOpened      atomic.Bool
}

func New[OUT any](configs ...*Config) (*App[OUT], error) {
	var config *Config
	if len(configs) > 0 {
		config = configs[0]
	}

	if config == nil {
		config = DefaultConfig()
	}

	if config.Logger == nil {
		config.Logger = logger.NewLogger()
	}

	l := config.Logger

	if config.Client == nil {
		config.Client = DefaultHTTPClient()
	}

	// innermost, so middlewares run for every downloader
	router, err := downloader.NewRouter(config.Client.Transport, config.Downloaders)
	if err != nil {
		return nil, err
	}
	config.Client.Transport = router

	// create our http adapter
	adapter, err := httpAdapter.NewAdapter(&httpAdapter.Config{
		Client: config.Client,
		Logger: l,
	})

	if err != nil {
		return nil, err
	}

	// create our executor
	exec, err := executor.New(&executor.Config{
		Adapter: adapter,
		Logger:  l.WithName("Executor"),
	})
	if err != nil {
		return nil, err
	}

	// create our engine signals
	appSignals := signal.New[OUT]()

	// named downloaders get a queue, those with a concurrency limit a lane of workers too
	var names []string
	lanes := make(map[string]int)
	for name, rt := range router.Named() {
		names = append(names, name)
		if limiter, ok := rt.(downloader.IConcurrencyLimiter); ok {
			lanes[name] = limiter.MaxConcurrency()
		}
	}

	// create our scheduler
	sched, err := scheduler.New(&scheduler.Config{
		Logger:    l.WithName("Scheduler"),
		TaskQueue: config.TaskQueue,
		Lanes:     &scheduler.LanesConfig{Downloaders: names},
	})
	if err != nil {
		return nil, err
	}

	// a shared queue knows the work left in every process
	counter, _ := config.TaskQueue.(engine.ITaskCounter)
	_, laneQueue := config.TaskQueue.(scheduler.ILaneQueue)

	// create our worker pool
	pool, err := worker.NewPool(&worker.Config{
		Executor:   exec,
		Logger:     l,
		Signals:    appSignals,
		Autoscaler: config.Autoscaler,
		Lanes:      &worker.LanesConfig{Workers: lanes, Unbuffered: counter != nil && laneQueue},
	})

	if err != nil {
		return nil, err
	}

	// create our pipeline manager
	pmCfg := pipelinemanager.DefaultConfig[OUT]()
	pmCfg.Logger = l.WithName("PipelineManager")
	pmCfg.Signals = appSignals
	pm := pipelinemanager.New(pmCfg)

	// create our engine
	engCfg := &engine.Config[OUT]{
		Scheduler:       sched,
		WorkerPool:      pool,
		PipelineManager: pm,
		Signals:         appSignals,
		Logger:          l.WithName("Engine"),
		TaskCounter:     counter,
		DupeStore:       config.DupeStore,
	}

	eng, err := engine.New(engCfg)
	if err != nil {
		return nil, err
	}

	app := &App[OUT]{
		Core:              core.New(eng, request.NewPool()),
		Engine:            eng,
		MiddlewareManager: middlewaremanager.New(config.Client),
		PipelineManager:   pm,
		Scheduler:         sched,
		WorkerPool:        pool,
		Executor:          exec,
		router:            router,
		logger:            l.WithName("GOS"),
		cancelableSignal:  newCancelableSignal(context.Background()),
		signals:           appSignals,
	}

	// set within the engine's open guard, see Wait
	appSignals.OnSpiderOpened(func(context.Context) {
		app.spiderOpened.Store(true)
	})

	return app, nil
}

func (gos *App[OUT]) WithMiddlewares(middlewares ...middlewaremanager.Middleware) *App[OUT] {
	gos.MiddlewareManager.Add(middlewares...)
	return gos
}

func (gos *App[OUT]) WithPipelines(pipelines ...engine.IPipeline[OUT]) *App[OUT] {
	gos.PipelineManager.Add(pipelines...)
	return gos
}

func (gos *App[OUT]) OnSpiderOpened(h func(context.Context)) *App[OUT] {
	gos.signals.OnSpiderOpened(h)
	return gos
}

func (gos *App[OUT]) OnSpiderClosed(h func(context.Context)) *App[OUT] {
	gos.signals.OnSpiderClosed(h)
	return gos
}

func (gos *App[OUT]) OnSpiderError(h func(context.Context, error)) *App[OUT] {
	gos.signals.OnSpiderError(h)
	return gos
}

func (gos *App[OUT]) OnSpiderIdle(h func(context.Context)) *App[OUT] {
	gos.signals.OnSpiderIdle(h)
	return gos
}

func (gos *App[OUT]) OnItemScraped(h func(context.Context, OUT)) *App[OUT] {
	gos.signals.OnItemScraped(h)
	return gos
}

func (gos *App[OUT]) OnItemDropped(h func(context.Context, OUT, error)) *App[OUT] {
	gos.signals.OnItemDropped(h)
	return gos
}

func (gos *App[OUT]) OnItemError(h func(context.Context, OUT, error)) *App[OUT] {
	gos.signals.OnItemError(h)
	return gos
}

func (gos *App[OUT]) OnRequestScheduled(h func(context.Context, *core.Request)) *App[OUT] {
	gos.signals.OnRequestScheduled(h)
	return gos
}

func (gos *App[OUT]) OnRequestDropped(h func(context.Context, *core.Request, error)) *App[OUT] {
	gos.signals.OnRequestDropped(h)
	return gos
}

func (gos *App[OUT]) OnRequestError(h func(context.Context, *core.Request, error)) *App[OUT] {
	gos.signals.OnRequestError(h)
	return gos
}

func (gos *App[OUT]) OnResponseReceived(h func(context.Context, core.IResponseReader)) *App[OUT] {
	gos.signals.OnResponseReceived(h)
	return gos
}

func (gos *App[OUT]) OnEngineStarted(h func(context.Context)) *App[OUT] {
	gos.signals.OnEngineStarted(h)
	return gos
}

func (gos *App[OUT]) OnEngineStopped(h func(context.Context)) *App[OUT] {
	gos.signals.OnEngineStopped(h)
	return gos
}

func (gos *App[OUT]) WithLogger(loggerIn core.IConfigurableLogger) *App[OUT] {
	loggerIn = logger.EnsureLogger(loggerIn).(core.IConfigurableLogger)
	gos.logger = loggerIn.WithName("GOS")
	gos.Engine.WithLogger(gos.logger.WithName("Engine"))
	return gos
}

func (gos *App[OUT]) RegisterSpider(spider any) {
	gos.Engine.RegisterSpider(spider)
}

func (gos *App[OUT]) WithTelemetry(hub *ts.TelemetryHub, config *ts.TelemetryHubConfig) *App[OUT] {
	if hub == nil {
		gos.hub = ts.NewTelemetryHub(config)
		return gos
	}
	gos.hub = hub
	return gos
}

func (gos *App[OUT]) Logger() core.ILogger {
	return gos.logger
}

func (gos *App[OUT]) Start(ctx context.Context) error {
	gos.wg.Add(1)
	defer gos.wg.Done()

	stop := context.AfterFunc(ctx, func() {
		gos.cancelableSignal.cancel()
	})
	defer stop()

	if gos.hub != nil {
		// auto register workerpool components as collectors
		if coll, ok := gos.WorkerPool.(ts.IStatsCollector); ok {
			gos.hub.AddCollector(coll)
		}
		if pool, ok := gos.WorkerPool.(interface{ Lanes() []ts.IStatsCollector }); ok {
			for _, coll := range pool.Lanes() {
				gos.hub.AddCollector(coll)
			}
		}
		for _, rt := range gos.router.Named() {
			if coll, ok := rt.(ts.IStatsCollector); ok {
				gos.hub.AddCollector(coll)
			}
		}
		go gos.hub.Start(gos.cancelableSignal.ctx)
	}
	err := gos.Engine.Start(gos.cancelableSignal.ctx)
	if errors.Is(err, engine.ErrAlreadyStarted) {
		return err
	}

	// the engine waits for its workers, so no request is in flight.
	// Middlewares wrap the downloaders, so they close first
	if c, ok := gos.MiddlewareManager.(io.Closer); ok {
		if cerr := c.Close(); cerr != nil {
			gos.logger.Errorf("failed to close middlewares: %v", cerr)
		}
	}

	if cerr := gos.router.Close(); cerr != nil {
		gos.logger.Errorf("failed to close downloaders: %v", cerr)
	}

	gos.lastErr = err
	// engine may stop on its own, unblock Wait
	gos.cancelableSignal.cancel()
	return err
}

// Wait for completion or termination. If autoExit is true, the engine will
// shut down automatically when all work is finished.
func (gos *App[OUT]) Wait(autoExit ...bool) error {
	sigCh := make(chan os.Signal, 1)
	ossignal.Notify(sigCh, os.Interrupt, syscall.SIGINT, syscall.SIGTERM)

	if len(autoExit) > 0 && autoExit[0] {
		shutdown := sync.OnceFunc(func() {
			gos.logger.Info("✅ Scraping complete. Automatic shutdown initiated.")
			if gos.cancelableSignal != nil {
				gos.cancelableSignal.cancel()
			}
		})
		// auto exit when idle, runs after the spider's Idle which may schedule more
		gos.OnSpiderIdle(func(ctx context.Context) {
			if gos.Engine.IsIdle() {
				shutdown()
			}
		})

		// engine may have gone idle before Wait was called
		if gos.spiderOpened.Load() && gos.Engine.IsIdle() {
			shutdown()
		}
	} else {
		gos.logger.Info("🕷️  GoScrapy spider is running. Press Ctrl+C to stop.")
	}

	select {
	case <-gos.cancelableSignal.ctx.Done():
		gos.wg.Wait()
		return gos.lastErr
	case sig := <-sigCh:
		gos.logger.Infof("Received termination signal: %v", sig)
		if gos.cancelableSignal != nil {
			gos.cancelableSignal.cancel()
		}
		// Wait for engine to finish cleanup and set lastErr
		gos.wg.Wait()
		return gos.lastErr
	}
}
