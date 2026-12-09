package fingerprint_spoofing

import (
	"os"

	// registers azuretls:// for DOWNLOADER_STEALTH
	_ "github.com/tech-engine/goscrapy/downloader/azuretls"
	"github.com/tech-engine/goscrapy/pkg/builtin/middlewares"
	"github.com/tech-engine/goscrapy/pkg/builtin/pipelines/csv"
	// "github.com/tech-engine/goscrapy/pkg/builtin/pipelines/json"
	"github.com/tech-engine/goscrapy/pkg/engine"
	"github.com/tech-engine/goscrapy/pkg/middlewaremanager"
	pm "github.com/tech-engine/goscrapy/pkg/pipeline_manager"
)

// Default: 10000
const MIDDLEWARE_HTTP_TIMEOUT_MS = ""

// Default: 1000
const MIDDLEWARE_HTTP_MAX_IDLE_CONN = ""

// Default: 1000
const MIDDLEWARE_HTTP_MAX_CONN_PER_HOST = ""

// Default: 1000
const MIDDLEWARE_HTTP_MAX_IDLE_CONN_PER_HOST = ""

// Inbuilt Retry middleware settings

// Default: 3
const MIDDLEWARE_HTTP_RETRY_MAX_RETRIES = ""

// Default: 500, 502, 503, 504, 522, 524, 408, 429
const MIDDLEWARE_HTTP_RETRY_CODES = ""

// Default: 1s
const MIDDLEWARE_HTTP_RETRY_BASE_DELAY = ""

// Default: num of CPU * 8 (min 16)
const AUTOSCALER_MAX_WORKERS = ""

// Default: AUTOSCALER_MAX_WORKERS / 2
const AUTOSCALER_MIN_WORKERS = ""

// Default: 1.0 (aggressive scaling)
const AUTOSCALER_SCALING_FACTOR = ""

// Default: runtime.NumCPU (min 4)
const ENGINE_RESULT_HANDLERS = ""

// Default: 100000
const SCHEDULER_WORK_QUEUE_SIZE = ""

// Default: INFO
// Options: DEBUG, INFO, WARN, ERROR, NONE
// NONE will disable all logging
const GOS_LOG_LEVEL = "INFO"

// Pipeline Manager settings

// Default: 24
const PIPELINEMANAGER_ITEM_SIZE = ""

// Default: 5000
const PIPELINEMANAGER_OUTPUT_QUEUE_BUF_SIZE = ""

// Default: 150
const PIPELINEMANAGER_MAX_PROCESS_ITEM_CONCURRENCY = ""

// Named downloaders, used with req.Downloader(name)
const DOWNLOADER_STEALTH = "azuretls://?profile=firefox"

// Middlewares here
// Executed in reverse order from bottom to top.
var MIDDLEWARES = []middlewaremanager.Middleware{
	middlewares.Retry(),
	// middlewares.MultiCookieJar, // disable when using azureTLS as azureTLS handles cookie management
}

// Drops duplicate requests when they're scheduled, nil keeps them.
// Fetch a page again with req.DontFilter().
var DUPESTORE = engine.NewDupeStore(0)

var export2CSV = csv.New[*Record](csv.Options{
	Filename: "itstimeitsnowornever.csv",
})

// use export 2 json pipeline
// var export2Json = json.New[*Record](json.Options{
// 	Filename:  "itstimeitsnowornever.json",
// 	Immediate: true,
// })

// add pipeline to group
func myCustomPipelineGroup() *pm.Group[*Record] {
	pipelineGroup := pm.NewGroup[*Record]()
	// pipelineGroup.Add(export2CSV)
	// pipelineGroup.Add(export2Json)
	return pipelineGroup
}

// Pipelines here
// Executed in the order they appear.
var PIPELINES = []engine.IPipeline[*Record]{
	// export2CSV,
	// export2Json,
	myCustomPipelineGroup(),
}

func init() {
	var settings = map[string]string{
		"GOS_LOG_LEVEL":                                GOS_LOG_LEVEL,
		"MIDDLEWARE_HTTP_TIMEOUT_MS":                   MIDDLEWARE_HTTP_TIMEOUT_MS,
		"MIDDLEWARE_HTTP_MAX_IDLE_CONN":                MIDDLEWARE_HTTP_MAX_IDLE_CONN,
		"MIDDLEWARE_HTTP_MAX_CONN_PER_HOST":            MIDDLEWARE_HTTP_MAX_CONN_PER_HOST,
		"MIDDLEWARE_HTTP_MAX_IDLE_CONN_PER_HOST":       MIDDLEWARE_HTTP_MAX_IDLE_CONN_PER_HOST,
		"MIDDLEWARE_HTTP_RETRY_MAX_RETRIES":            MIDDLEWARE_HTTP_RETRY_MAX_RETRIES,
		"MIDDLEWARE_HTTP_RETRY_CODES":                  MIDDLEWARE_HTTP_RETRY_CODES,
		"MIDDLEWARE_HTTP_RETRY_BASE_DELAY":             MIDDLEWARE_HTTP_RETRY_BASE_DELAY,
		"AUTOSCALER_MAX_WORKERS":                        AUTOSCALER_MAX_WORKERS,
		"AUTOSCALER_MIN_WORKERS":                       AUTOSCALER_MIN_WORKERS,
		"AUTOSCALER_SCALING_FACTOR":                    AUTOSCALER_SCALING_FACTOR,
		"ENGINE_RESULT_HANDLERS":                       ENGINE_RESULT_HANDLERS,
		"SCHEDULER_WORK_QUEUE_SIZE":                    SCHEDULER_WORK_QUEUE_SIZE,
		"PIPELINEMANAGER_ITEM_SIZE":                    PIPELINEMANAGER_ITEM_SIZE,
		"PIPELINEMANAGER_OUTPUT_QUEUE_BUF_SIZE":        PIPELINEMANAGER_OUTPUT_QUEUE_BUF_SIZE,
		"PIPELINEMANAGER_MAX_PROCESS_ITEM_CONCURRENCY": PIPELINEMANAGER_MAX_PROCESS_ITEM_CONCURRENCY,
		"DOWNLOADER_STEALTH":                           DOWNLOADER_STEALTH,
	}

	for key, value := range settings {
		if value != "" {
			os.Setenv(key, value)
		}
	}
}
