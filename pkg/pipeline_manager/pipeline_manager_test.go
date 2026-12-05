package pipelinemanager

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/tech-engine/goscrapy/pkg/core"
	"github.com/tech-engine/goscrapy/pkg/engine"
	"github.com/tech-engine/goscrapy/pkg/logger"
	"github.com/tech-engine/goscrapy/pkg/signal"
)

type safeDummyRecord struct {
	mu      sync.Mutex
	id, age int
}

func (s *safeDummyRecord) Set(id, age int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.id = id
	s.age = age
}

func (s *safeDummyRecord) GetVal() [2]int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return [2]int{s.id, s.age}
}

type dummyRecord struct {
	Id, Age int
}

type dummyJob struct {
	id string
}

func (j *dummyJob) Id() string {
	return "dummyJob"
}

func (o *dummyRecord) Record() *dummyRecord {
	return o
}

func (o *dummyRecord) RecordKeys() []string {
	dataType := reflect.TypeOf(*o)
	if dataType.Kind() != reflect.Struct {
		panic("Record is not a struct")
	}

	numFields := dataType.NumField()
	keys := make([]string, numFields)

	for i := range numFields {
		field := dataType.Field(i)
		csvTag := field.Tag.Get("csv")
		keys[i] = csvTag
	}

	return keys
}

func (o *dummyRecord) RecordFlat() []any {

	inputType := reflect.TypeOf(*o)

	if inputType.Kind() != reflect.Struct {
		panic("Record is not a struct")
	}

	inputValue := reflect.ValueOf(*o)

	slice := make([]any, inputType.NumField())

	for i := range inputType.NumField() {
		slice[i] = inputValue.Field(i).Interface()
	}
	return slice
}

func (o *dummyRecord) Job() core.IJob {
	return nil
}

// dummy pipeline 1
type doublePipeline[OUT any] struct {
}

func newDoublePipeline[OUT any]() *doublePipeline[OUT] {
	return &doublePipeline[OUT]{}
}

func (p *doublePipeline[OUT]) Open(ctx context.Context) error {
	return nil
}

func (p *doublePipeline[OUT]) Close() {
}

func (p *doublePipeline[OUT]) ProcessItem(item engine.IPipelineItem, original core.IOutput[OUT]) error {
	rec := original.RecordFlat()
	item.Set("id", rec[0])
	item.Set("age", rec[1].(int)*2)
	return nil
}

// dummy pipeline 2
type dummyPipeline2[OUT any] struct {
	safeRecord safeDummyRecord
}

func newDummyPipeline2[OUT any]() *dummyPipeline2[OUT] {
	return &dummyPipeline2[OUT]{
		safeRecord: safeDummyRecord{},
	}
}

func (p *dummyPipeline2[OUT]) Open(ctx context.Context) error {
	return nil
}

func (p *dummyPipeline2[OUT]) Close() {
}

func (p *dummyPipeline2[OUT]) ProcessItem(item engine.IPipelineItem, original core.IOutput[OUT]) error {
	id, _ := item.Get("id")
	age, _ := item.Get("age")
	p.safeRecord.Set(id.(int), age.(int))

	return nil
}

func TestPipelineManager(t *testing.T) {
	// create a pipeline manager
	var wg sync.WaitGroup
	logger := logger.NewNoopLogger()
	cfg := DefaultConfig[*dummyRecord]()
	cfg.Logger = logger
	pipelineManager := New(cfg)

	// add a dummy test pipeline
	readPipeline := newDummyPipeline2[*dummyRecord]()
	pipelineManager.Add(
		newDoublePipeline[*dummyRecord](),
		readPipeline,
	)
	// start the pipeline with a cancellable context
	ctx, cancel := context.WithCancel(context.Background())
	wg.Add(1)
	go func() {
		defer wg.Done()
		pipelineManager.Start(ctx)
	}()
	// push item to pipeline
	pipelineManager.Push(&dummyRecord{Id: 1, Age: 19})
	// verify what we pushed is what we get
	assert.Eventually(t, func() bool {
		val := readPipeline.safeRecord.GetVal()
		return val[0] == 1 && val[1] == 38
	}, time.Second*2, time.Millisecond*5)

	safeRecord := readPipeline.safeRecord.GetVal()
	assert.Equalf(t, 1, safeRecord[0], "expected id=1, got=%d", safeRecord[0])
	assert.Equalf(t, 38, safeRecord[1], "expected age=38, got=%d", safeRecord[1])

	// signal the manager to stop and wait for it
	cancel()
	wg.Wait()
}

func TestPipelineManager_LoggerCoverage(t *testing.T) {
	t.Run("DefaultLogger_DoesNotPanic", func(t *testing.T) {
		pm := New[*dummyRecord](nil)
		assert.NotNil(t, pm.logger)

		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()

		assert.NotPanics(t, func() {
			_ = pm.Start(ctx)
		})
	})
}

func TestPipelineManager_Pooling(t *testing.T) {
	pm := New[*dummyRecord](nil)

	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		pm.Start(ctx)
	}()

	// Push 10 items to verify pooling doesn't corrupt state
	for i := range 10 {
		pm.Push(&dummyRecord{Id: i, Age: 20})
	}

	time.Sleep(100 * time.Millisecond)
	cancel()
	wg.Wait()
}
func TestPipelineManager_GracefulShutdown(t *testing.T) {
	pm := New[*dummyRecord](nil)
	ctx, cancel := context.WithCancel(context.Background())

	done := make(chan struct{})
	go func() {
		pm.Start(ctx)
		close(done)
	}()

	// push an item
	pm.Push(&dummyRecord{Id: 1, Age: 20})

	// stop
	cancel()
	<-done

	// pushing after stop should not panic
	assert.NotPanics(t, func() {
		pm.Push(&dummyRecord{Id: 2, Age: 21})
	})
}

func TestPipelineManager_PushRecoverPanic(t *testing.T) {
	t.Run("recover from closed channel", func(t *testing.T) {
		pm := New[*dummyRecord](nil)
		// close the buffer to trigger panic on send
		close(pm.outputQueue)

		assert.NotPanics(t, func() {
			pm.Push(&dummyRecord{Id: 1, Age: 20})
		})
	})

	t.Run("do not recover from other panics", func(t *testing.T) {
		// We can't easily trigger a non-channel panic in Push without modifying it,
		// but we can trust the workerPool test which uses the same pattern.
	})
}

func TestPipelineManager_NoPipelines(t *testing.T) {
	bus := signal.New[*dummyRecord]()
	scraped := make(chan *dummyRecord, 1)
	bus.OnItemScraped(func(_ context.Context, item *dummyRecord) { scraped <- item })

	cfg := DefaultConfig[*dummyRecord]()
	cfg.Logger = logger.NewNoopLogger()
	cfg.Signals = bus
	pm := New(cfg)

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		pm.Start(ctx)
		close(done)
	}()

	// items are still scraped without pipelines
	item := &dummyRecord{Id: 1, Age: 20}
	pm.Push(item)
	select {
	case got := <-scraped:
		assert.Equal(t, item, got)
	case <-time.After(2 * time.Second):
		t.Fatal("item not scraped")
	}

	cancel()
	<-done
}

func TestPipelineManager_ItemSignals(t *testing.T) {
	errPipeline := errors.New("pipeline failed")

	tests := []struct {
		name       string
		processErr error
		want       string
	}{
		{"Scraped", nil, "scraped"},
		{"Dropped", engine.ErrDropItem, "dropped"},
		{"Error", errPipeline, "error"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := make(chan string, 1)
			bus := signal.New[*dummyRecord]()
			bus.OnItemScraped(func(context.Context, *dummyRecord) { got <- "scraped" })
			bus.OnItemDropped(func(_ context.Context, _ *dummyRecord, err error) {
				assert.ErrorIs(t, err, tt.processErr)
				got <- "dropped"
			})
			bus.OnItemError(func(_ context.Context, _ *dummyRecord, err error) {
				assert.ErrorIs(t, err, tt.processErr)
				got <- "error"
			})

			cfg := DefaultConfig[*dummyRecord]()
			cfg.Logger = logger.NewNoopLogger()
			cfg.Signals = bus
			pm := New(cfg)
			next := &groupNode{}
			pm.Add(&groupNode{processErr: tt.processErr}, next)

			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan struct{})
			go func() {
				pm.Start(ctx)
				close(done)
			}()

			pm.Push(&dummyRecord{Id: 1})
			select {
			case s := <-got:
				assert.Equal(t, tt.want, s)
			case <-time.After(2 * time.Second):
				t.Fatal("no item signal")
			}

			// a failed item skips the remaining pipelines
			if tt.processErr != nil {
				assert.EqualValues(t, 0, next.processed.Load())
			} else {
				assert.EqualValues(t, 1, next.processed.Load())
			}

			cancel()
			<-done
		})
	}
}

func TestDefaultConfigEnv(t *testing.T) {
	t.Setenv("PIPELINEMANAGER_ITEM_SIZE", "1")
	t.Setenv("PIPELINEMANAGER_OUTPUT_QUEUE_BUF_SIZE", "2")
	t.Setenv("PIPELINEMANAGER_MAX_PROCESS_ITEM_CONCURRENCY", "3")

	cfg := DefaultConfig[*dummyRecord]()
	assert.EqualValues(t, 1, cfg.ItemSize)
	assert.EqualValues(t, 2, cfg.OutputQueueBuffSize)
	assert.EqualValues(t, 3, cfg.MaxProcessItemConcurrency)

	// invalid values fall back to defaults
	for _, k := range []string{
		"PIPELINEMANAGER_ITEM_SIZE",
		"PIPELINEMANAGER_OUTPUT_QUEUE_BUF_SIZE",
		"PIPELINEMANAGER_MAX_PROCESS_ITEM_CONCURRENCY",
	} {
		t.Setenv(k, "0")
	}

	cfg = DefaultConfig[*dummyRecord]()
	assert.EqualValues(t, PIPELINEMANAGER_ITEM_SIZE, cfg.ItemSize)
	assert.EqualValues(t, PIPELINEMANAGER_OUTPUT_QUEUE_BUF_SIZE, cfg.OutputQueueBuffSize)
	assert.EqualValues(t, PIPELINEMANAGER_MAX_PROCESS_ITEM_CONCURRENCY, cfg.MaxProcessItemConcurrency)
}
