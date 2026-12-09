# GoScrapy: Web Scraping Framework in Go

<p align="center">
  <img width="800" src="./assets/logo.webp">
</p>

<p align="center">
  <a href="LICENSE"><img src="https://img.shields.io/badge/License-BSL-blue.svg" alt="License: BSL"></a>
  <a href="https://go.dev/"><img src="https://img.shields.io/badge/Go-%3E%3D1.26-00ADD8.svg?logo=go" alt="Go Version"></a>
  <a href="https://discord.gg/FPvxETjYPH"><img src="https://img.shields.io/badge/Discord-Join%20Us-5865F2?logo=discord&logoColor=white" alt="Discord"></a>
  <a href="https://goreportcard.com/badge/github.com/tech-engine/goscrapy"><img src="https://goreportcard.com/badge/github.com/tech-engine/goscrapy" alt="Go Report Card"></a>
</p>

**GoScrapy** is a high-performance web scraping framework for Go, designed with the familiar architecture of Python's Scrapy. It provides a robust, developer-centric experience for building sophisticated data extraction systems, purposefully crafted for those making the leap from Python to the Go ecosystem.

## Why GoScrapy?

While low-level scraping libraries are powerful, many teams require the high-level architectural framework established by Scrapy. **GoScrapy** brings this architectural discipline natively to Go, organizing your request callbacks, middlewares, and pipelines into a structured, manageable workflow.

Instead of manually orchestrating retries, cookie isolation, or database handoffs, GoScrapy provides the engine that powers your spiders. You focus purely on the extraction logic; the framework manages the high-throughput lifecycle and concurrency in the background.

<p align="center">
  <img width="800" src="./docs/assets/tui.gif">
</p>

## 🥇 Platinum Sponsors

<table>
  <tr>
    <td width="200" valign="middle" align="center">
      <a href="https://go.nodemaven.com/techengineweboct" target="_blank" title="NodeMaven - Proxies with the Highest IP Scores">
        <img src="./docs/assets/nodemaven.png" width="200">
      </a>
    </td>
    <td valign="middle">
      <a href="https://go.nodemaven.com/techengineweboct" target="_blank"><b>NodeMaven</b></a>: The most efficient proxy provider for Web Scraping and Automation with the Highest Quality IP on the market and unique free tools: Proxy Bandwidth Checker, Meta Tag Checker, IP Lookup and others! 
      Special codes for GoScrapy users:
      <b>GOSCRAPY35</b> - 35% off to Mobile and Residential Proxies
      <b>GOSCRAPY40</b> - 40% off to ISP (Static) Proxies
      <b>GOSCRAPY2X</b> - 2X traffic for Black Friday
    </td>
  </tr>
  <tr>
    <td width="200" valign="middle" align="center">
      <a href="https://byteful.com/?utm_source=github&utm_medium=github-sponsor&utm_campaign=goscrapy_github_sponsorship" target="_blank" title="Byteful supplies ethical residential, mobile, ISP, and datacenter proxies, plus scraping and AI automation tools.">
        <img src="./docs/assets/byteful.svg" width="200">
      </a>
    </td>
    <td valign="middle">
      <a href="https://byteful.com/?utm_source=github&utm_medium=github-sponsor&utm_campaign=goscrapy_github_sponsorship" target="_blank"><b>Byteful</b></a>: Byteful supplies ethical residential, mobile, ISP, and datacenter proxies, plus scraping and AI automation tools.
      Special codes for GoScrapy users:
      <b>GOSCRAPY10</b> - 10% off residential proxies.
    </td>
  </tr>
</table>


> **Want to be featured here?** Reach out via [GitHub Sponsors](https://github.com/sponsors/tech-engine) or our [Discord](https://discord.gg/FPvxETjYPH) to discuss Platinum, Gold, and Silver tiers.

---

## Features

- 🚀 **Blazing Fast** — Built on Go's concurrency model for high-throughput parallel scraping
- 🐍 **Scrapy-inspired** — Familiar architecture for anyone coming from Python's Scrapy
- 🛠️ **CLI Scaffolding** — Generate project structure instantly with `goscrapy startproject`
- 📡 **Signal-Driven** — Decoupled, event-driven architecture using a central signal bus
- 🧠 **Auto-Discovery** — Automatic detection of spider lifecycle methods (Open, Close, Idle)
- 🔁 **Smart Retry** — Automatic retries with exponential back-off on failures
- 🍪 **Cookie Management** — Maintains separate cookie sessions per scraping target
- 🔍 **CSS & XPath Selectors** — Flexible HTML parsing with chainable selectors
- 📦 **Built-in Pipelines** — Export to CSV, JSON, MongoDB, Google Sheets, and Firebase out of the box
- 🧩 **Built-in Middleware** — Plug in robust middlewares like advanced Dupefilters and downloaders like Azure TLS
- 🌐 **Browser Rendering** — Render JavaScript pages in Chrome, locally or on a hosted browser
- 🎛️ **Telemetry & TUI** — Real-time terminal dashboard and global metrics monitoring
- 🔌 **Extensible** — Every layer (Scheduler, WorkerPool, Engine) is swappable and extensible
## Examples

For practical examples and real-world use cases, check the [_examples](./_examples) directory:

- [Google Maps Scraper](./_examples/google_maps_scraper) — Complete scraper for businesses on Google Maps.
- [Google Finance Scraper](./_examples/google_finance) — A real-world example of extracting real-time market quotes, company profiles, and historical charts from Google Finance.
- [Books to Scrape](./_examples/books.toscrape.com) — Standard scraping example for a book catalog.
- [TUI Stats Integration](./_examples/with_tui_stats) — Example showing how to use the built-in TUI for real-time monitoring.
- [Fingerprint Spoofing](./_examples/fingerprint_spoofing) — advanced usage for bypassing bot detection.
- [JS Rendering](./_examples/js_rendering) — Scrapes pages that build their content with JavaScript, rendered in a browser.

## Architecture

GoScrapy's data flow is designed for clarity and concurrent execution:

```mermaid
flowchart LR
    Spider(((Spider)))
    Engine{Engine}
    Scheduler[(Scheduler)]
    WorkerPool[Worker Pool]
    Middlewares[[Middlewares]]
    HTTPAdapter([HTTP Adapter])
    PipelineManager[Pipeline Manager]
    Pipelines[(Pipelines)]
    SignalBus{{Signal Bus}}

    %% Main Request/Response Loop
    Spider -- 1. Requests --> Engine
    Engine -- 2. Schedule --> Scheduler
    Scheduler -- 3. Next --> Engine
    Engine -- 4. Submit --> WorkerPool
    WorkerPool -- 5. Execute --> Middlewares
    Middlewares -- 6. Fetch --> HTTPAdapter
    HTTPAdapter -- 7. Response --> Middlewares
    Middlewares -- 8. Return --> WorkerPool
    WorkerPool -- 9. Result --> Engine
    Engine -- 10. Callback --> Spider

    %% Data Export Loop
    Spider -- 11. Yield Items --> Engine
    Engine -- 12. Push --> PipelineManager
    PipelineManager -- 13. Export --> Pipelines

    %% Signal Bus (Event System)
    SignalBus -.-> |Auto-Discovery| Spider
    SignalBus -.-> |Engine Events| Engine
    SignalBus -.-> |Data Events| PipelineManager

    %% Styling
    style SignalBus fill:#FFDFD3,stroke:#E27D60,stroke-width:2px,color:#8B4513
    style Spider fill:#F5C4B3,stroke:#993C1D,stroke-width:2px,color:#711B0C
    style Engine fill:#B5D4F4,stroke:#185FA5,stroke-width:2px,color:#0C447C
    style Scheduler fill:#CECBF6,stroke:#534AB7,stroke-width:1px,color:#3C3489
    style WorkerPool fill:#D3D1C7,stroke:#5F5E5A,stroke-width:1px,color:#444441
    style Middlewares fill:#E5B8F3,stroke:#842B9E,stroke-width:1px,color:#4B1161
    style HTTPAdapter fill:#C0DD97,stroke:#3B6D11,stroke-width:1px,color:#27500A
    style PipelineManager fill:#F4C0D1,stroke:#993556,stroke-width:1px,color:#72243E
    style Pipelines fill:#D3D1C7,stroke:#5F5E5A,stroke-width:1px,color:#444441
```

## Signals

GoScrapy uses a central signal bus to decouple various components and provide hooks for custom logic. You can connect to these signals to monitor the engine, track item progress, or handle errors.

### Supported Signals

| Category | Signal | Triggered when... |
| :--- | :--- | :--- |
| **Engine** | `EngineStarted` | The engine has finished initialization and is starting. |
| | `EngineStopped` | The engine has finished all work and completed its shutdown. |
| **Spider** | `SpiderOpened` | A spider is registered and ready to begin (auto-calls `Open` method). |
| | `SpiderClosed` | A spider has finished all its tasks (auto-calls `Close` method). |
| | `SpiderIdle` | A spider has no active requests or pending items (auto-calls `Idle` method). |
| | `SpiderError` | A spider encounters an unhandled error (auto-calls `Error` method). |
| **Item** | `ItemScraped` | An item has successfully passed through all configured pipelines. |
| | `ItemDropped` | An item was explicitly dropped by a pipeline using `engine.ErrDropItem`. |
| | `ItemError` | A pipeline returned a non-nil error while processing an item. |
| **Request** | `RequestScheduled` | A new request has been added to the scheduler. |
| | `RequestDropped` | A request was dropped as a duplicate or because the queue was full. |
| | `RequestError` | A request failed during execution (e.g., network timeout). |
| | `ResponseReceived` | A response has been received from the downloader and is about to be parsed. |

### Using Signals

Signals are now strongly-typed and can be subscribed to using a fluent builder pattern. This provides compile-time safety and IDE auto-completion.

```go
app, _ := gos.New[*MyRecord]()
 
app.OnEngineStarted(func(ctx context.Context) {
    log.Println("engine started")
}).
OnItemScraped(func(ctx context.Context, item *MyRecord) {
    log.Printf("item scraped: %s", item.Title)
}).
OnSpiderError(func(ctx context.Context, err error) {
    log.Printf("spider error: %v", err)
})
```
 
## Declarative Mapping (Gosm)
 
Stop writing boilerplate extraction code. **Gosm** is GoScrapy's declarative mapping engine that lets you define your data model using struct tags. It automatically traverses nested JSON, CSS, and XPath selectors to populate your records.
 
### The Power of Gosm
 
Whether you're dealing with deeply nested JSON arrays or complex HTML structures, Gosm handles the heavy lifting recursively.
 
```go
type Record struct {
    // Extract from JSON path 
    Title    string   `gos:"0.1.title" json:"title" csv:"title"` 
    
    // Extract from HTML using CSS or XPath
    Price    float64  `gos_css:".price_color" json:"price" csv:"price"`
    InStock  bool     `gos_xpath:"//p[@class='instock availability']" json:"in_stock" csv:"in_stock"`
    
    // Extract attributes using @attr syntax
    ImageURL string   `gos_css:"img.thumbnail@src" json:"image_url" csv:"image_url"`
    Link     string   `gos_xpath:"//a[@class='title']@href" json:"link" csv:"link"`
    
    // Recursive mapping for nested structures
    Authors  []Author `gos:"authors" json:"authors" csv:"authors"` 
}
 
type Author struct {
    Name string `gos:"name"`
}
 
func (s *Spider) parse(ctx context.Context, resp core.IResponseReader) {
    var book Record
    // One line to map EVERYTHING
    _ = gosm.Map(resp, &book) 
    
    s.Yield(&book)
}
```

## Browser Rendering

Some pages build their content with JavaScript. GoScrapy can render them in a browser first, so selectors and Gosm see the page as a user does. Rendering lives in its own modules, so GoScrapy doesn't depend on a browser library unless you use one.

```sh
go get github.com/tech-engine/goscrapy/browser github.com/tech-engine/goscrapy/browser/cdp
```

Bind a browser like any other downloader, in `settings.go`:

```go
import _ "github.com/tech-engine/goscrapy/browser/cdp"

// launches Chrome, or Edge on Windows
const DOWNLOADER_BROWSER = "cdp://local"
```

Then declare once what a page needs, and render requests with it:

```go
var quotesPage = browser.Steps().
    WaitFor(".quote").
    ClickIfVisible("#cookie-accept").
    ScrollDown(3).
    Screenshot().
    Capture("*/api/*")

func (s *Spider) Open(ctx context.Context) {
    req := s.Request(ctx).Url("https://quotes.toscrape.com/js/")
    s.Parse(quotesPage.Render(req), s.parse)
}

func (s *Spider) parse(ctx context.Context, resp core.IResponseReader) {
    // resp is the rendered page, selectors and Gosm work as usual

    if r, ok := browser.ResultFrom(resp); ok {
        _ = r.Screenshots // PNGs, in step order
        _ = r.Captured    // responses matched by Capture, e.g. the page's API calls
    }
}
```

Steps run in order: `WaitFor`, `WaitReady`, `WaitIdle`, `Sleep`, `Click`, `ClickIfVisible`, `Type`, `Press`, `ScrollDown`, `Eval`, `Screenshot` and `Run`. `Capture`, `Block` and `Timeout` cover the whole render. A spec is a value, so it's safe to share and extend, e.g. `quotesPage.Click("#more")`.

When a page needs some logic, `Run` drives it from Go:

```go
// clicks "load more" until it's gone, then counts the items
func loadAll(ctx context.Context, p *browser.Page) error {
    for {
        more, err := p.Visible(".load-more")
        if err != nil {
            return err
        }
        if !more {
            break
        }
        if err := p.Click(".load-more"); err != nil {
            return err
        }
        if err := p.WaitIdle(); err != nil {
            return err
        }
    }

    var n int
    if err := p.Eval("document.querySelectorAll('.item').length", &n); err != nil {
        return err
    }
    p.Set("items", n) // r.Values["items"]
    return nil
}

var listPage = browser.Steps().WaitFor(".item").Run(loadAll)
```

`Run` takes a named func or a method, not a closure, as the spec carries its name. Its errors are retried unless wrapped with `core.Permanent`.

A script that's a spider method can `Yield` and `Parse` as it goes, while the page is still open. `p.Snapshot()` returns the page as it is now as a response, so selectors and Gosm work on it:

```go
// clicks through results that change in place, yielding each page as it shows
func (s *Spider) allPages(ctx context.Context, p *browser.Page) error {
    for {
        snap, err := p.Snapshot()
        if err != nil {
            return err
        }
        for _, title := range snap.Css(".result .title").Text() {
            s.Yield(&Record{Title: title})
        }

        next, err := p.Visible(".next")
        if err != nil || !next {
            return err
        }
        if err := p.Click(".next"); err != nil {
            return err
        }
        if err := p.WaitIdle(); err != nil {
            return err
        }
    }
}
```

A method needs its spider, so build its spec in `New`, e.g. `spider.listPage = browser.Steps().WaitFor(".result").Run(spider.allPages)`. Items it yielded aren't taken back when the render fails, so a retry yields them again.

`req.Proxy` works per request. Without a `CookieJar` each render gets a browser context of its own, so cookies don't carry over. Requests with the same `CookieJar` and proxy share a session instead, a context whose cookies and storage last between renders, so a login done in the browser carries over. The browser's cookies also come back as `Set-Cookie`, so with `middlewares.MultiCookieJar` plain requests in that jar send them too.

A request renders with its method and body, e.g. the POST a search form sends:

```go
req := s.Request(ctx).Url("https://example.com/search").
    Method("POST").
    SetHeader("Content-Type", "application/x-www-form-urlencoded").
    Body("q=go+scraping")

s.Parse(browser.Render(req), s.parse)
```

`Content-Type` only goes on the page's request, not the ones the page makes. `Origin` is the site's own unless set, as its own form would send it. Chrome refuses CONNECT, TRACE and TRACK.

| DSN | |
|---|---|
| `cdp://local` | Launches a local browser. Takes `headless=false`, `exec_path=/path/to/chrome` and `sandbox=false`, which Chrome needs as root, e.g. in Docker |
| `cdp+ws://127.0.0.1:9222` | A browser started with `--remote-debugging-port=9222` |
| `cdp+wss://host?token=...` | A hosted browser, the query is passed on as it is |

Every DSN also takes `max_pages` (default 4), `page_timeout` (45s), `retire_after` (pages before the browser is restarted, 0 never), `block` (e.g. `image,font`), `max_sessions` (sessions kept open, 16) and `session_idle` (5m). Renders run on `max_pages` workers of their own, so other requests don't wait behind them. See the [JS Rendering example](./_examples/js_rendering).
 
## Duplicate Requests

A request already seen is dropped when it's scheduled, before it takes a queue slot or a worker. Projects from `goscrapy startproject` set it up in `settings.go` and pass it to `gos.New` in `base.go`:

```go
// Drops duplicate requests when they're scheduled, nil keeps them.
// Fetch a page again with req.DontFilter().
var DUPESTORE = engine.NewDupeStore(0)
```

A request is a duplicate when its method, URL, headers, body, downloader, hints and cookie jar match one seen before, see `req.Fingerprint()`. A dropped one emits `RequestDropped` with `engine.ErrDuplicateRequest`. `engine.NewDupeStore` keeps the keys in memory, `0` for no limit. With a task queue shared across processes, a shared store that implements `engine.IDupeStore`, e.g. on Redis, dedupes across all of them.

The `DupeFilter` middleware still works and has the same keys. Use one or the other, a store shared by both would drop every request.
 
## Getting Started

> [!IMPORTANT]
> GoScrapy requires **Go 1.26** or higher.

### 1. Install GoScrapy CLI

```sh
go install github.com/tech-engine/goscrapy/cmd/...@latest
```
> [!TIP]
> This command installs both `goscrapy` and the shorter `gos` alias. You can use either command to run the scaffolding tool!

### 2. Verify Installation

```sh
gos -v
# or
goscrapy -v
```

### 3. Create a New Project

```sh
goscrapy startproject books_to_scrape
```
This will automatically initialize a new Go module and generate all necessary files. You will also be prompted to resolve dependencies (`go mod tidy`) instantly.

```sh
\tech-engine\go\go-test-scrapy> goscrapy startproject books_to_scrape

🚀 GoScrapy generating project files. Please wait!

📦 Initializing Go module: books_to_scrape...
✔️  books_to_scrape\base.go
✔️  books_to_scrape\constants.go
✔️  books_to_scrape\errors.go
✔️  books_to_scrape\job.go
✔️  main.go
✔️  books_to_scrape\record.go
✔️  books_to_scrape\spider.go

📦 Do you want to resolve dependencies now (go mod tidy)? [Y/n]: Y
📦 Resolving dependencies...

✨ Congrats, books_to_scrape created successfully.
```

## Quick Look: Powerful Features

GoScrapy streamlines your workflow by allowing you to configure middlewares and export pipelines in a centralized `settings.go` file.

### settings.go
This file is automatically generated by the CLI and allows you to configure middlewares and export pipelines in a centralized location.
```go
package myspider

import (
	"time"

	"github.com/tech-engine/goscrapy/pkg/engine"
	"github.com/tech-engine/goscrapy/pkg/middlewaremanager"
	"github.com/tech-engine/goscrapy/pkg/builtin/middlewares"
	"github.com/tech-engine/goscrapy/pkg/builtin/pipelines/csv"
)

// Prepare CSV export pipeline
var export2CSV = csv.New[*Record](csv.Options{
	Filename: "itstimeitsnowornever.csv",
})

// Export to CSV instantly
var PIPELINES = []engine.IPipeline[*Record]{
	export2CSV,
}
```

### base.go
The boilerplate engine setup is hidden away in `base.go`, which is generated by the CLI but still configurable if needed.

```go
package myspider

import (
	"context"
	"github.com/tech-engine/goscrapy/pkg/gos"
)

type Spider struct {
	gos.ICoreSpider[*Record]
}

func New(ctx context.Context) (*Spider, error) {
	// Initialize the application, DUPESTORE from settings.go drops duplicate requests
	app, err := gos.New[*Record](&gos.Config{DupeStore: DUPESTORE})
	if err != nil {
		return nil, err
	}

	app.WithMiddlewares(MIDDLEWARES...).
		WithPipelines(PIPELINES...)

	spider := &Spider{
		ICoreSpider: app,
	}

	// Auto-discovery: Engine will find Open/Close methods via reflection
	app.RegisterSpider(spider)

	go func() {
		_ = app.Start(ctx)
	}()

	return spider, nil
}
```

### spider.go
Your `spider.go` (also scaffolded by the CLI) remains clean and focused entirely on parsing.

```go
package myspider

import (
	"context"
	"encoding/json"

	"github.com/tech-engine/goscrapy/pkg/core"
)

// open is auto-called by goscrapy during engine startup
func (s *Spider) Open(ctx context.Context) {
	req := s.Request(ctx).Url("https://httpbin.org/get")
	s.Parse(req, s.parse)
}

func (s *Spider) parse(ctx context.Context, resp core.IResponseReader) {
	s.Logger().Infof("status: %d", resp.StatusCode())

	var data Record
	if err := json.Unmarshal(resp.Bytes(), &data); err != nil {
		s.Logger().Errorf("failed to unmarshal record: %v", err)
		return
	}

	// Yield sends the data securely to your configured pipelines
	s.Yield(&data)
}

// close is auto-called by goscrapy during engine shutdown
func (s *Spider) Close(ctx context.Context) {
}
```

<p align="center">
  <img width="600" src="./assets/demo.gif">
</p>

## Status Note

**GoScrapy v1 is stable.** Everything exported outside `internal/` stays backward compatible until v2. We welcome community use, feedback, and Pull Requests to help us shape the future of scraping in Go!

Check the [changelog](CHANGELOG.md) for what changed in each release and how we handle breaking changes.

## License

**GoScrapy** is offered under the Business Source License (BSL). 

**What does this mean for developers?**  
We want you to build amazing things with GoScrapy! You are completely free to use this framework in production, build your own commercial SaaS products that rely on it, and scrape data for your business without paying any licensing fees. 

The BSL is simply in place to ensure the sustainability of the project. To protect the core framework, we ask that you respect a few common-sense boundaries: please avoid offering GoScrapy as a competitive, managed "Scraper-as-a-Service," repackaging the framework under a new name, or commercializing direct codebase ports into other languages (whether translated manually or AI or via any other tooling) as your own work.

By contributing to the GoScrapy project, you agree to the terms of the license.


## Logging

GoScrapy includes a built-in logging system that defaults to `INFO` level. You can control the framework's output using the `GOS_LOG_LEVEL` environment variable:

- `DEBUG`: Detailed execution trace.
- `INFO`:  Basic startup/shutdown info (Default).
- `WARN`:  Warnings and retry notifications.
- `ERROR`: Fatal errors.
- `NONE`:  Completely disable framework logging.

You can also pass a custom implementation of the `core.ILogger` interface using the `.WithLogger()` method during application setup.

## Roadmap

- ~~Cookie management~~
- ~~Builtin & Custom Middlewares support~~
- ~~Css & Xpath Selectors~~
- ~~Logging & Custom Logger Support~~
- Increasing E2E test coverage

## Partners

<a href="https://dashboard.mangoproxy.com/signup?promo=v7omc7">
	<img src="https://mangoproxy.com/assetsfile/images/logomango.webp" width="200">
</a>

## Our Platform (New) 🚀🚀🚀

Build & Deploy Serverless polyglot workflows in **TypeScript** | **Python** | **Golang** like a PRO without worrying about servers, queues, webhooks, etc.

*Turn the scripts behind your reports and syncs into workflows, deployed from GitHub.*

<p align="center">
    <a href="https://dagflows.com/">
    	<img src="./docs/assets/dagflows.jpg" width="500">
    </a>
</p>


## Get in touch
[Join our Discord Community](https://discord.gg/FPvxETjYPH)
