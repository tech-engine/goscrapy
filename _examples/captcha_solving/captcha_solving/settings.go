package captcha_solving

import (
	"os"

	// registers cdp:// for DOWNLOADER_BROWSER
	_ "github.com/tech-engine/goscrapy/browser/cdp"
	"github.com/tech-engine/goscrapy/captcha"
	// registers anticaptcha://, capmonster://, capsolver:// and twocaptcha:// for CAPTCHA_SOLVER
	_ "github.com/tech-engine/goscrapy/captcha/tasks"
	"github.com/tech-engine/goscrapy/pkg/builtin/middlewares"
	"github.com/tech-engine/goscrapy/pkg/builtin/pipelines/csv"
	// "github.com/tech-engine/goscrapy/pkg/builtin/pipelines/json"
	"github.com/tech-engine/goscrapy/pkg/engine"
	"github.com/tech-engine/goscrapy/pkg/middlewaremanager"
	// pm "github.com/tech-engine/goscrapy/pkg/pipeline_manager"
)

// Default: INFO
// Options: DEBUG, INFO, WARN, ERROR, NONE
const GOS_LOG_LEVEL = "INFO"

// To enable stats collection, uncomment the Stats middleware below.
// The HttpStats object will automatically record metrics globally.
var HttpStats = middlewares.NewStatsCollector()

// HTTP Transport settings

// Per attempt, each retry gets its own
// Default: 10000
const MIDDLEWARE_HTTP_TIMEOUT_MS = ""

// Default: 1000
const MIDDLEWARE_HTTP_MAX_IDLE_CONN = ""

// Default: 1000
const MIDDLEWARE_HTTP_MAX_CONN_PER_HOST = ""

// Default: 1000
const MIDDLEWARE_HTTP_MAX_IDLE_CONN_PER_HOST = ""

// Default: none
// Example: http://user:pass@host:port,http://host:port
// const PROXY_LIST = ""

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

// Default: 24
const PIPELINEMANAGER_ITEM_SIZE = ""

// Default: 5000
const PIPELINEMANAGER_OUTPUT_QUEUE_BUF_SIZE = ""

// Default: 150
const PIPELINEMANAGER_MAX_PROCESS_ITEM_CONCURRENCY = ""

// Named downloaders, used with req.Downloader(name)
// launches Chrome, or Edge on Windows, browser.Render sends requests to it
const DOWNLOADER_BROWSER = "cdp://local"

// Named solvers, used with captcha.SolveWith(ctx, p, name), captcha.Solve uses CAPTCHA_SOLVER
// Default: none, set it in the environment to keep the key out of the code
// Example: <service>://?key=XXX, the services are listed in the docs
const CAPTCHA_SOLVER = ""

// Middlewares here
// Executed in reverse order from bottom to top.
var MIDDLEWARES = []middlewaremanager.Middleware{
	// middlewares.Stats(HttpStats),
	// passes Cloudflare and AWS WAF challenges in plain HTTP, first so it runs inside Retry
	captcha.Clearance(),
	middlewares.Retry(),
	middlewares.MultiCookieJar,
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
//func myCustomPipelineGroup() *pm.Group[*Record] {
//	pipelineGroup := pm.NewGroup[*Record]()
//	pipelineGroup.Add(export2CSV)
//	// pipelineGroup.Add(export2Json)
//	return pipelineGroup
//}

// Pipelines here
// Executed in the order they appear.
var PIPELINES = []engine.IPipeline[*Record]{
	export2CSV,
	// export2Json,
	// myCustomPipelineGroup(),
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
		"AUTOSCALER_MAX_WORKERS":                       AUTOSCALER_MAX_WORKERS,
		"AUTOSCALER_MIN_WORKERS":                       AUTOSCALER_MIN_WORKERS,
		"AUTOSCALER_SCALING_FACTOR":                    AUTOSCALER_SCALING_FACTOR,
		"ENGINE_RESULT_HANDLERS":                       ENGINE_RESULT_HANDLERS,
		"SCHEDULER_WORK_QUEUE_SIZE":                    SCHEDULER_WORK_QUEUE_SIZE,
		"PIPELINEMANAGER_ITEM_SIZE":                    PIPELINEMANAGER_ITEM_SIZE,
		"PIPELINEMANAGER_OUTPUT_QUEUE_BUF_SIZE":        PIPELINEMANAGER_OUTPUT_QUEUE_BUF_SIZE,
		"PIPELINEMANAGER_MAX_PROCESS_ITEM_CONCURRENCY": PIPELINEMANAGER_MAX_PROCESS_ITEM_CONCURRENCY,
		// "PROXY_LIST":                                   PROXY_LIST,
		"DOWNLOADER_BROWSER": DOWNLOADER_BROWSER,
		"CAPTCHA_SOLVER":     CAPTCHA_SOLVER,
	}

	for key, value := range settings {
		if value != "" {
			os.Setenv(key, value)
		}
	}
}
