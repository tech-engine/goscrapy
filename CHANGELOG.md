# Changelog

What changed in each GoScrapy release. Releases before v0.28.0 aren't listed here, check the commit history for those.

## Versioning

GoScrapy follows [semver](https://semver.org). While we are on v0.x, a minor release (v0.x.0) can contain breaking changes. We list them here along with what to use instead. Patch releases (v0.x.y) are for fixes and won't break your code.

From v1.0.0 onwards, everything exported outside `internal/` stays backward compatible until v2. The `_examples`, log messages and the TUI layout aren't covered by this.

## v1.11.4 (2027-01-01)

- Fixed retry waiting after its last attempt, and not backing off when a request is slow to fail.
- Fixed `MaxRetries(255)` sending no request.

## v1.11.3 (2026-12-24)

- Fixed `Css` and `gos_css` matching nothing for a selector list, e.g. `resp.Css("h1, h2")`.

## v1.11.2 (2026-12-24)

- Fixed gosm tags with an `@` inside the selector mapping to nothing, e.g. `gos_css:"a[href*='@']"` or `gos_xpath:"//a/@href"`.
- Bumped x/ansi to v0.12.2 and gjson to v1.22.1.

## v1.11.1 (2026-12-20)

- Fixed MultiCookieJar and PersistentCookieJar dropping the cookies of a host with a non ASCII label and an underscore, e.g. `my_host.bücher.example`, or a label like `-a` or `ab--cd`.
- Fixed them keying an IPv6 host apart when it came without a port or written another way, as net/http's cookiejar does. A browser has it as one host, so a browser's cookies there didn't sync with the jar.
- New projects' settings have PersistentCookieJar commented out next to MultiCookieJar.
- Bumped gocsv.

## v1.11.0 (2026-12-20)

- The request's jar also tells the cookies PersistentCookieJar loaded from its store, as it loaded them, so a downloader with cookies of its own, like a browser's profile, can tell what changed in the run.
- Bumped gocsv.

## v1.10.1 (2026-12-19)

- Fixed MultiCookieJar and PersistentCookieJar dropping a cookie's `Partitioned` attribute, so a browser can set the cookie back in the site's partition.

## v1.10.0 (2026-12-19)

- MultiCookieJar and PersistentCookieJar put the request's jar in its context, so a downloader that sets cookies itself, like a browser, reads the jar when its page opens and sets what the page changed. The cookies it set aren't taken from its response again.

## v1.9.0 (2026-12-18)

### New

- `middlewares.PersistentCookieJar` keeps MultiCookieJar's jars between runs, so a login survives a restart. `middlewares.NewFileCookieStore(dir)` keeps each jar in a json file, on unix only the user can read it. A store that implements `middlewares.ICookieStore` keeps them elsewhere, e.g. on Redis. A jar is loaded on its first request, then saved every minute while it changes and when the app stops, `CookieJarOpts` changes that. A jar that fails to load fails its requests and isn't saved over.
- Middlewares that implement `io.Closer` are closed when the app stops, before the downloaders. `MiddlewareManager.Close` closes them.
- MultiCookieJar puts the cookies it sends in the request's context with their domain, path, expiry and flags, for downloaders that set cookies themselves, like a browser.
- Bumped Bubble Tea to v2.4.1 and x/crypto to v0.62.0.

### Fixes

- MultiCookieJar adds its cookies to a copy of the request, it changed the caller's. With MultiCookieJar before Retry in `MIDDLEWARES`, a retried request sent each cookie twice.

## v1.8.0 (2026-12-15)

- Fixed `gos.New()` and `gos.DefaultHTTPClient()` panicking when `http.DefaultTransport` was replaced, e.g. by a mock. They now use a transport with Go's default settings.
- Bumped htmlquery to v1.4.0.

## v1.7.0 (2026-12-15)

- The TUI shows any stats collector whose snapshot implements `stats.IRowsSnapshot`, a panel with its `Rows()` under the collector's name. It only showed the HTTP stats and the lanes.
- Bumped x/ansi to v0.12.1, the Google API client to v0.319.0 and gocsv.

## v1.6.0 (2026-12-11)

- Bumped the MongoDB driver to v2.11.0, x/crypto to v0.61.0 and x/net to v0.65.0.

## v1.5.0 (2026-12-09)

- The TUI uses version 2 of Bubble Tea and Lip Gloss, and the MongoDB pipeline version 2 of the MongoDB driver. Their v1 modules are deprecated, projects no longer pull them in. The TUI looks the same.

## v1.4.0 (2026-12-09)

### New

- Each named downloader's requests get a queue of their own, a lane, pulled on its own. All requests came through one pull loop, so once a lane of workers had 1000 requests waiting, e.g. browser renders, the rest waited behind them.
- A task queue shared across processes can implement `scheduler.ILaneQueue`, whose `Lane(name)` returns the queue of a downloader's requests. A process then only pulls the lanes of the downloaders it has, so one without a browser leaves the renders to one with it, they no longer fail with `unknown downloader`. A lane of workers takes a request only once a worker is free, so renders no longer wait in a process past the queue's visibility timeout and run twice. `Pending` has to count every lane in one read. The Redis queue in `_examples/distributed_scraping` implements it. A shared queue without lanes is shared by all of them as before, with a warning.
- When you build them yourself, `scheduler.Config.Lanes` sets the lanes, the scheduler implements `engine.ILaneScheduler`, and `worker.LanesConfig.Unbuffered` makes a lane take a request only for a free worker.

## v1.3.0 (2026-12-08)

### New

- `gos.Config.DupeStore` drops duplicate requests when they're scheduled, before they take a queue slot or a worker. A dropped one emits `RequestDropped` with `engine.ErrDuplicateRequest`, it's no longer a failed request with an error log and `Spider.Error`. `engine.NewDupeStore` keeps the keys in memory, a store that implements `engine.IDupeStore` and is shared, e.g. on Redis, dedupes across processes.
- `req.Fingerprint()` returns the key, the same one the DupeFilter middleware uses, so a store keeps its keys when you move over. `req.DontFilter()` lets a request through, e.g. to fetch a page again.
- Projects from `goscrapy startproject` drop duplicates this way instead of with the DupeFilter middleware.

### Fixes

- `RequestDropped` is emitted when the scheduler rejects a request, e.g. a full queue, it was never emitted. The "schedule rejected" warning is logged once, as it says.
- The DupeFilter middleware counts the cookie jar, so the same URL fetched with two jars, e.g. two accounts, is no longer a duplicate. Requests with a jar get new keys.

## v1.2.0 (2026-12-08)

### New

- A named downloader that implements `downloader.IConcurrencyLimiter` gets a lane, `MaxConcurrency` workers of its own. Its requests wait in the lane instead of holding the shared workers, so other requests no longer wait behind slow ones, e.g. browser renders. When you build the worker pool yourself, `worker.Config.Lanes` sets them.
- The TUI shows each lane's busy workers and queued requests. A lane is a stats collector named `Lane/<downloader>`, its snapshot a `worker.LaneSnapshot`.

## v1.1.1 (2026-12-08)

### Fixes

- Fixed a process not finding a callback another process scheduled on a shared task queue, e.g. Redis, so the task was dropped with `callback not found`. Exported spider methods are now found by their name. Unexported ones still run only in a process that scheduled them itself.
- Fixed closures made from the same function literal, e.g. in a loop, all running as the first one scheduled. A request now runs the callback it was scheduled with.

## v1.1.0 (2026-12-07)

### New

- Downloaders opened from a `DOWNLOADER_<NAME>` DSN are closed once the engine stops, if they implement `io.Closer`. Named downloaders that implement `stats.IStatsCollector` are added to the telemetry hub. The ones you bind in code with `gos.Config.Downloaders` are yours to close.
- `downloader.Router` has `Named()`, which lists the named downloaders, and `Close()`.
- Detached responses keep the request's context values, only the cancellation is dropped.

### Fixes

- Fixed the DupeFilter dropping a request sent with `req.Downloader(name)` or `req.Hint` as a duplicate of the same request sent without them. Plain requests keep the same key, so existing dupe stores still work.

## v1.0.0 (2026-12-06)

GoScrapy is stable. Everything exported outside `internal/` stays backward compatible until v2. Nothing changed since v1.0.0-rc.1.

## v1.0.0-rc.1 (2026-12-06)

The first release candidate for v1. Its API is what we plan to ship in v1.0.0, so please try it and tell us if anything should change before then.

### Breaking changes

- `ERR_DUPEFILTER_BLOCKED` has been removed, use `ErrDupeFilterBlocked` instead.
- `SCHEDULER_DEFAULT_WORKER_MULTIPLIER` has been removed, it was never used.

## v0.35.0 (2026-12-06)

- Fixed the Firebase, Google Sheets and MongoDB pipelines panicking on the first item when they couldn't connect. They connect in `Open` now, so the error stops the engine and `Wait()` returns it.
- Fixed the Google Sheets and MongoDB pipelines exporting fields tagged `csv:"-"`, like the job. Each sheet row got an extra value and each MongoDB document a `-` field.
- The Firebase pipeline uses version 4 of the Firebase SDK, so regional database URLs (`*.firebasedatabase.app`) work too.

## v0.34.0 (2026-12-06)

### Breaking changes

- `core.IEngine` has a new `IsIdle()` method. This only matters if you implement the engine yourself.

### New

- Task queues shared across processes, e.g. Redis, can implement `engine.ITaskCounter`, whose `Pending(ctx)` returns the tasks queued or in flight in every process. `Wait(true)` then exits once every process is done. Before, each process only counted the requests it scheduled itself, so the seeding process never exited and the others could exit mid-crawl. The Redis queue in `_examples/distributed_scraping` implements it. A process that seeds nothing and starts on an empty queue exits right away, use `Wait()` for those.

### Fixes

- `Wait(true)` shut down even when the spider's `Idle` scheduled more requests.

## v0.33.0 (2026-12-06)

### Breaking changes

- `middlewares.AzureTLS` has been removed, along with `AzureTLSOptions`, `WithAzureTLSOptions` and the `Browser` constants. Use the `downloader/azuretls` module added in v0.32.0 instead. GoScrapy itself no longer depends on azuretls-client.

## v0.32.0 (2026-12-06)

### New

- AzureTLS is now a downloader in its own module, `github.com/tech-engine/goscrapy/downloader/azuretls`. Import it, bind it to a name with `DOWNLOADER_STEALTH=azuretls://?profile=firefox` and send requests with `req.Downloader("stealth")`. It runs under the middlewares, so it no longer has to be listed first. An unknown profile now fails the request instead of falling back to Chrome.

### Deprecated

- `middlewares.AzureTLS`, use the `downloader/azuretls` module instead. It will be removed before v1, along with GoScrapy's own azuretls dependency.

## v0.31.0 (2026-12-06)

### New

- `req.Downloader(name)` sends a request with a named downloader, e.g. `stealth`. Bind the name in code with `gos.Config.Downloaders`, or with a `DOWNLOADER_<NAME>` DSN in the env. Requests without a name use the default client as before. An unknown name fails the request, it never falls back to the default client.
- `downloader.Register(scheme, factory)` adds a DSN scheme, the same way `database/sql` drivers register.
- `core.Permanent(err)` marks an error that retrying won't fix, Retry returns it right away.

## v0.30.0 (2026-12-05)

### New

- `req.Proxy(url)` sets the proxy for a single request. It's saved with the request, so it works with distributed queues like Redis too. The default client and AzureTLS honor it, with a custom client its transport has to read it from the context.
- `req.Hint(key, value)` passes a setting to one downloader, the others ignore it. AzureTLS reads `azuretls.profile` and `azuretls.ja3`.
- AzureTLS uses the request's `CookieJar(key)` as its session, so each cookie jar gets its own session.

### Deprecated

- `middlewares.WithAzureTLSOptions`, its options were lost with distributed queues. Use `req.Proxy`, `req.CookieJar` and `req.Hint` instead.

## v0.29.1 (2026-12-05)

- Fixed AzureTLS sending requests directly, without the proxy, when the proxy was invalid. It now returns an error.
- Fixed AzureTLS ignoring the `Proxy`, `Browser` and `JA3` set with `WithAzureTLSOptions` once a session for that `SessionKey` existed. A session is now reused only for the same options.
- AzureTLS closes sessions that haven't been used for 5 minutes. Before, every session stayed open for the whole run.

## v0.29.0 (2026-12-05)

`MIDDLEWARE_HTTP_TIMEOUT_MS` now applies to each attempt instead of the whole request, so there are a few breaking changes.

### Breaking changes

- `MIDDLEWARE_HTTP_TIMEOUT_MS` is now per attempt. Before, it covered every retry of a request, so a slow first attempt left little or no time for the rest.
- `gos.DefaultHTTPClient()` no longer sets `Client.Timeout`, its transport applies the timeout instead. Code that type asserts the client's `Transport` to `*http.Transport` will break.
- AzureTLS now uses `MIDDLEWARE_HTTP_TIMEOUT_MS` too, so its default timeout goes from 30s to 10s.

### Fixes

- Retry ignored the `MIDDLEWARE_HTTP_RETRY_*` values set in `settings.go`.
- AzureTLS ignored the request context, so in-flight requests kept running after the spider was stopped.

## v0.28.3 (2026-12-05)

- Fixed `Wait(true)` never exiting when the spider yields items but no pipelines are registered. Those items now fire `OnItemScraped` like any other.
- Fixed `goscrapy pipeline` generating code that didn't compile once a project had two pipelines. Generated constructors are now named after the pipeline, e.g. `NewExportA`.

## v0.28.2 (2026-12-05)

- Fixed `gos.RoundRobin()` panicking when called with no proxies. It now connects directly.
- Fixed `Wait()` hanging until Ctrl+C when the engine stopped on its own, for example when a pipeline failed to open.
- Fixed `Wait(true)` hanging if the spider was already idle by the time it was called.

## v0.28.1 (2026-12-05)

- Fixed `Wait(true)` never exiting once the spider made a request. It was broken since v0.27.12.
- Bumped go-jose to v4.1.6 for the recent security advisories.

## v0.28.0 (2026-12-04)

This release cleans up the request API ahead of v1, so there are a few breaking changes.

### Breaking changes

- `Request.Meta_` is now a plain `map[string]any` and `IResponseWriter.WriteMeta` takes a map as well.
- Requests are no longer reused, `Release` has been removed from `core.IRequestPool`.
- The `X-Goscrapy-Middleware-Max-Retry` header is gone. Use `req.MaxRetries(n)` instead.

### New

- `req.MaxRetries(n)` sets the max retries for a single request. It survives serialization, so it works with distributed queues like Redis too.

### Deprecated

- `ERR_DUPEFILTER_BLOCKED`, use `ErrDupeFilterBlocked` instead.
- `SCHEDULER_DEFAULT_WORKER_MULTIPLIER`, it was never used.

### Fixes

- Request meta silently dropped keys past 24, and `resp.Meta()` panicked when the request had no meta.
- `Request.Clone` shared the body with the original, so whichever request was sent second went out with an empty body.
- Request bodies are buffered before sending. They get a proper Content-Length, are replayed on retry, and the DupeFilter can tell different payloads apart.
- Retry middleware closes the response bodies it discards, so connections get reused.
- HTTP adapter errors are wrapped with `%w`, so `errors.Is` works on them.
- `resp.Request()` returns the final request after redirects.
- Bumped otel to v1.47.0, brotli to v1.2.7 and compress to v1.20.2 (GO-2026-6974, GO-2026-6888, GO-2026-6865).
