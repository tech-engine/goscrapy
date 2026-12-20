# GoScrapy: Web Scraping Framework in Go

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="./assets/logo-dark.png">
    <img width="800" src="./assets/logo.png" alt="GoScrapy">
  </picture>
</p>

<p align="center">
  <a href="https://github.com/tech-engine/goscrapy/actions/workflows/tests.yml"><img src="https://github.com/tech-engine/goscrapy/actions/workflows/tests.yml/badge.svg?branch=main" alt="Tests"></a>
  <a href="https://github.com/tech-engine/goscrapy/tags"><img src="https://img.shields.io/github/v/tag/tech-engine/goscrapy?filter=v*&sort=semver&label=version" alt="Version"></a>
  <a href="https://go.dev/"><img src="https://img.shields.io/badge/Go-%3E%3D1.26-00ADD8.svg?logo=go" alt="Go Version"></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/License-BSL-blue.svg" alt="License: BSL"></a>
  <a href="https://discord.gg/FPvxETjYPH"><img src="https://img.shields.io/badge/Discord-Join%20Us-5865F2?logo=discord&logoColor=white" alt="Discord"></a>
</p>

<p align="center">
  <a href="https://goscrapy.com"><b>Docs</b></a> ·
  <a href="#getting-started"><b>Getting Started</b></a> ·
  <a href="./_examples"><b>Examples</b></a> ·
  <a href="CHANGELOG.md"><b>Changelog</b></a> ·
  <a href="https://discord.gg/FPvxETjYPH"><b>Discord</b></a>
</p>

**GoScrapy** is a web scraping framework for Go, designed with the familiar architecture of Python's Scrapy. You write spiders that parse pages and yield items, GoScrapy schedules the requests, runs them concurrently, retries the ones that fail, drops duplicates and exports your items to CSV, JSON, MongoDB, Google Sheets or Firebase. Pages that build their content with JavaScript are rendered in Chrome, and a crawl can be shared across processes.

GoScrapy v1 is stable, everything exported stays backward compatible until v2.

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

- 🚀 **Blazing Fast** - Built on Go's concurrency model, with a worker pool that scales with the load
- 🐍 **Scrapy-inspired** - Spiders, middlewares and pipelines, familiar to anyone coming from Python's Scrapy
- 🛠️ **CLI Scaffolding** - Generate project structure instantly with `goscrapy startproject`
- 🔍 **CSS & XPath Selectors** - Flexible HTML parsing with chainable selectors
- 🧬 **Declarative Mapping** - Fill your structs from CSS, XPath and JSON paths with struct tags
- 🌐 **Browser Rendering** - Render JavaScript pages in Chrome, locally or on a hosted browser
- 🤖 **Captcha Solving** - Out of the box integration with captcha solving providers
- 🥷 **TLS Fingerprints** - Send requests as Chrome, Firefox, Safari or Edge with the AzureTLS downloader
- 🔁 **Smart Retry** - Automatic retries with exponential back-off on failures
- 🧹 **Duplicate Filtering** - Requests already seen are dropped before they take a worker
- 🍪 **Cookie Management** - A cookie jar per session, e.g. one per account, saved between runs if you like
- 🗄️ **Distributed** - Share a crawl across processes with a task queue, e.g. on Redis
- 📦 **Built-in Pipelines** - Export to CSV, JSON, MongoDB, Google Sheets, and Firebase out of the box
- 📡 **Signal-Driven** - Typed hooks for engine, spider, request and item events
- 🧠 **Auto-Discovery** - Automatic detection of spider lifecycle methods (Open, Close, Idle)
- 🎛️ **Telemetry & TUI** - Real-time terminal dashboard and global metrics monitoring
- 🔌 **Extensible** - Every layer (Scheduler, WorkerPool, Engine) is swappable and extensible

## Getting Started

> [!IMPORTANT]
> GoScrapy requires **Go 1.26** or higher.

Install the CLI, it installs both `goscrapy` and the shorter `gos` alias:

```sh
go install github.com/tech-engine/goscrapy/cmd/...@latest
```

Then create a project in an empty directory:

```sh
goscrapy startproject books_to_scrape
```

`startproject` initializes the Go module, generates the project and offers to resolve dependencies (`go mod tidy`):

```sh
🚀 GoScrapy generating project files. Please wait!

📦 Initializing Go module: books_to_scrape...
✔️  books_to_scrape\base.go
✔️  books_to_scrape\constants.go
✔️  books_to_scrape\errors.go
✔️  books_to_scrape\job.go
✔️  main.go
✔️  books_to_scrape\record.go
✔️  books_to_scrape\settings.go
✔️  books_to_scrape\spider.go

📦 Do you want to resolve dependencies now (go mod tidy)? [Y/n]: Y
📦 Resolving dependencies...

✨ Congrats, books_to_scrape created successfully.
```

The generated files show what you can set up, with examples, so they work as documentation too. Keep what you need and remove the rest before you build it.

- `spider.go` - your requests and the callbacks that parse them
- `record.go` - the item your spider yields
- `settings.go` - middlewares, pipelines, the dupe store and engine settings, in one place
- `base.go` - wires them up with `gos.New`, generated but yours to change

### Your First Crawl

Replace `spider.go` with this spider. It follows every book on the site, page after page:

```go
package books_to_scrape

import (
	"context"

	"github.com/tech-engine/goscrapy/pkg/builtin/gosm"
	"github.com/tech-engine/goscrapy/pkg/core"
)

type Listing struct {
	Books []string `gos_css:"article.product_pod h3 a@href"`
	Next  string   `gos_css:"li.next a@href"`
}

func (s *Spider) Open(ctx context.Context) {
	s.Parse(s.Request(ctx).Url("https://books.toscrape.com"), s.parse)
}

func (s *Spider) parse(ctx context.Context, resp core.IResponseReader) {
	var page Listing
	_ = gosm.Map(resp, &page)

	for _, href := range page.Books {
		s.follow(ctx, resp, href, s.parseBook)
	}
	if page.Next != "" {
		s.follow(ctx, resp, page.Next, s.parse)
	}
}

func (s *Spider) parseBook(ctx context.Context, resp core.IResponseReader) {
	var book Record
	_ = gosm.Map(resp, &book)
	s.Yield(&book)
}

// links are relative to the page they're on
func (s *Spider) follow(ctx context.Context, resp core.IResponseReader, href string, cb core.ResponseCallback) {
	if u, err := resp.Request().URL.Parse(href); err == nil {
		s.Parse(s.Request(ctx).Url(u), cb)
	}
}
```

And tell `Record` in `record.go` where its fields are on a book's page:

```go
type Record struct {
	J     *Job   `json:"-" csv:"-"`
	Title string `json:"title" csv:"title" gos_css:".product_main h1"`
	Price string `json:"price" csv:"price" gos_css:".price_color"`
}
```

Remove the imports nothing uses yet, `json` and `pm` in `settings.go` and `gos` in `main.go`. Gosm is a new dependency, so tidy before you run it:

```sh
go mod tidy
go run .
```

All 1000 books end up in the CSV with their prices. See the [docs](https://goscrapy.com) for everything else.

## Examples

For practical examples and real-world use cases, check the [_examples](./_examples) directory:

- [Google Maps Scraper](./_examples/google_maps_scraper) - Complete scraper for businesses on Google Maps.
- [Google Finance Scraper](./_examples/google_finance) - A real-world example of extracting real-time market quotes, company profiles, and historical charts from Google Finance.
- [Books to Scrape](./_examples/books.toscrape.com) - Standard scraping example for a book catalog.
- [JSON API](./_examples/scrapejsp) - Scrapes a JSON API instead of HTML pages.
- [JS Rendering](./_examples/js_rendering) - Scrapes pages that build their content with JavaScript, rendered in a browser.
- [Captcha Solving](./_examples/captcha_solving) - Solves reCAPTCHA, Turnstile, image captchas and a Cloudflare challenge, a scenario each, in renders and plain HTTP.
- [Fingerprint Spoofing](./_examples/fingerprint_spoofing) - Sends requests with a browser's TLS fingerprint through the AzureTLS downloader.
- [Distributed Scraping](./_examples/distributed_scraping) - Shares a crawl across processes with a task queue on Redis.
- [Signals](./_examples/use_signals) - Hooks into engine, spider, request and item events.
- [TUI Stats Integration](./_examples/with_tui_stats) - Example showing how to use the built-in TUI for real-time monitoring.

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
    Price    string   `gos_css:".price_color" json:"price" csv:"price"`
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

and add `"DOWNLOADER_BROWSER": DOWNLOADER_BROWSER` to the settings map in `init`. Then declare once what a page needs, and render requests with it:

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

Steps run in order: `WaitFor`, `WaitReady`, `WaitIdle`, `Sleep`, `Click`, `ClickIfVisible`, `Type`, `Press`, `ScrollDown`, `Eval`, `Screenshot` and `Run`. `InitScript`, `Capture`, `Block`, `BlockURL` and `Timeout` cover the whole render. A spec is a value, so it's safe to share and extend, e.g. `quotesPage.Click("#more")`.

When a page needs some logic, `Run` drives it from Go, and a script that's a spider method can `Yield` and `Parse` as it goes, while the page is still open. Requests with the same `CookieJar` and proxy share a browser session, so a login done in the browser carries over, a browser profile keeps it between runs, and a request renders with its method and body, e.g. a POST. The browser can be a local one, one started with `--remote-debugging-port` or a hosted one, and renders run on workers of their own, so other requests don't wait behind them.

See the [browser docs](https://goscrapy.com/downloaders/browser) for scripts, sessions, profiles and the DSN options, and the [JS Rendering example](./_examples/js_rendering).

## Captcha Solving

GoScrapy hands captchas to a captcha solving service you have an API key with, and passes Cloudflare and AWS WAF challenges the same way. Like rendering, it lives in modules of its own:

```sh
go get github.com/tech-engine/goscrapy/captcha github.com/tech-engine/goscrapy/captcha/tasks
```

Point a solver at your service in `settings.go`, like a downloader:

```go
// registers the supported services
import _ "github.com/tech-engine/goscrapy/captcha/tasks"

// Example: <service>://?key=XXX, set it in the environment to keep the key out of the code
const CAPTCHA_SOLVER = ""
```

and add `"CAPTCHA_SOLVER": CAPTCHA_SOLVER` to the settings map in `init`. Then solve in a render, where the page shows its captcha:

```go
var searchPage = browser.Steps().
    Run(captcha.Solve).
    Click("#search").
    WaitFor(".results, .error").
    Timeout(2 * time.Minute)

func (s *Spider) parse(ctx context.Context, resp core.IResponseReader) {
    ok := resp.Css(".results").Get() != nil

    // tells the solver service whether its answer worked
    if err := captcha.Report(ctx, resp, ok); err != nil {
        s.Logger().Errorf("report: %v", err)
    }
}
```

`Solve` finds the captcha in the page's markup, gets its token from the solver and gives it to the page the way the page takes it, in its form fields or its callback. A page that sets up its captcha in its own JavaScript, e.g. reCAPTCHA v3, needs `captcha.With(spec)`, and `Solve` then goes after the step that makes the page ask for its token. A solve can take a minute, so give the render a `Timeout` that leaves time for it.

Without a browser, `captcha.Find(resp)` reads the captchas from any response's markup, and the `captcha.Clearance()` middleware passes Cloudflare and AWS WAF challenges, it solves a challenged request for its cookies and sends it again with them.

See the [captcha docs](https://goscrapy.com/captchas/overview) for the supported services, the DSN options, plain HTTP, challenges and solvers of your own, and the [Captcha Solving example](./_examples/captcha_solving) for a scenario of each.
 
## Duplicate Requests

A request already seen is dropped when it's scheduled, before it takes a queue slot or a worker. Projects from `goscrapy startproject` set it up in `settings.go` and pass it to `gos.New` in `base.go`:

```go
// Drops duplicate requests when they're scheduled, nil keeps them.
// Fetch a page again with req.DontFilter().
var DUPESTORE = engine.NewDupeStore(0)
```

A request is a duplicate when its method, URL, headers, body, downloader, hints and cookie jar match one seen before, see `req.Fingerprint()`. A dropped one emits `RequestDropped` with `engine.ErrDuplicateRequest`. `engine.NewDupeStore` keeps the keys in memory, `0` for no limit. With a task queue shared across processes, a shared store that implements `engine.IDupeStore`, e.g. on Redis, dedupes across all of them.

The `DupeFilter` middleware still works and has the same keys. Use one or the other, a store shared by both would drop every request.
 
## Distributed Crawling

A crawl can be shared across processes and machines. Pass a task queue that implements `scheduler.ITaskQueue`, e.g. on Redis, to `gos.Config.TaskQueue`, every process then pushes the requests it schedules to it and pulls the next one from it. Callbacks are found by their name, so export the ones another process may run. A shared `engine.IDupeStore` drops duplicates across all of them.

The [Distributed Scraping example](./_examples/distributed_scraping) has a Redis queue, see the [docs](https://goscrapy.com/advanced/distributed) for the rest.

## Status Note

**GoScrapy v1 is stable.** Everything exported outside `internal/` stays backward compatible until v2. We welcome community use, feedback, and Pull Requests to help us shape the future of scraping in Go!

Check the [changelog](CHANGELOG.md) for what changed in each release and how we handle breaking changes.

## License

**GoScrapy** is offered under the Business Source License (BSL). 

**What does this mean for developers?**  
We want you to build amazing things with GoScrapy! You are completely free to use this framework in production, build your own commercial SaaS products that rely on it, and scrape data for your business without paying any licensing fees. 

The BSL is simply in place to ensure the sustainability of the project. To protect the core framework, we ask that you respect a few common-sense boundaries: please avoid offering GoScrapy as a competitive, managed "Scraper-as-a-Service," repackaging the framework under a new name, or commercializing direct codebase ports into other languages (whether translated manually or AI or via any other tooling) as your own work.

By contributing to the GoScrapy project, you agree to the terms of the license.

The GoScrapy mascot is based on the Go gopher, designed by [Renée French](https://reneefrench.blogspot.com/) and licensed under [CC BY 4.0](https://creativecommons.org/licenses/by/4.0/).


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
