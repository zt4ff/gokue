# Changelog

All notable changes to gokue are documented here. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and the project uses
[semantic versioning](https://semver.org). See CONTRIBUTING.md for which
packages are covered by the compatibility promise.

## [Unreleased]

## [2.5.0] - 2026-12-10

### Added

- `Queue.Resize` changes the worker count while the queue runs, and
  `Queue.Workers` reports it. Surplus workers exit after their current job
  (#40).
- `gokue.Priority` submit option. In-memory queues run the ready job with
  the highest priority first and equal priorities in submission order.
  `WithDefaultPriority` sets the queue's default, and `WithPriorityAging(d)`
  raises a waiting job's priority by one every `d` so low priorities are not
  starved (#37).
- `gokue.WithLimit` caps concurrent attempts (`Concurrency`) and start rate
  (`Rate`, `Burst`) per job name. Held-back jobs stay queued while other jobs
  run (#41).
- `Queue.Enqueue` and `Queue.TryEnqueue` return a `*Handle` with the job's
  `ID`, `Wait` for its outcome and `Cancel`. `Submit` is unchanged (#42).
- `Queue.Cancel` cancels a job by ID: queued, delayed and retrying jobs do
  not run again, and a running job's context is cancelled with cause
  `ErrCancelled`. Persistent queues mark the record `cancelled`, including
  for jobs running in another process. New `Cancelled` counters in `Stats`
  and `JobStats`, and `backend.StatusCancelled` (#36).
- Typed jobs: `TypedJob[T]`, `TypedFunc[T]`, `EnqueueTyped` and
  `TryEnqueueTyped` return a `*Future[T]` whose `Wait` returns the job's
  result without type assertions. In-memory queues only (#43).
- `Queue.EnqueueBatch` and `Group` submit, wait for and cancel related jobs
  together; `Group.Wait` joins the failures with `errors.Join` (#44).
- `IdempotencyKey(key, ttl)` submit option: a job whose key was accepted
  within `ttl` is not queued and `Submit` returns `ErrDuplicate`;
  `Enqueue` also returns a `Handle` for the earlier job. Persistent queues
  derive the record ID from the key, so the check holds across processes
  sharing a store (#38).
- Recurring jobs: `Queue.Recur(name, schedule, job)` submits a job on a
  `Schedule` from `Every(d)` or a five-field cron expression parsed by
  `ParseCron`/`ParseCronIn`. On persistent queues every process can register
  the same recurring job and each run still happens once, keyed by name and
  run time. `Close` stops recurring jobs (#39).
- New module `github.com/zt4ff/gokue/backend/sqlite/v2`: a SQLite
  `JobStore` on the pure-Go `modernc.org/sqlite` driver (no cgo), for
  single-host persistence. It passes the `backend/storetest` suite and runs in
  CI. Released as `backend/sqlite/v2.4.0`, which works with core `v2.4.0` and
  later (#32).

### Changed

- In-memory queues hand every accepted job to the scheduler goroutine, which
  orders ready jobs by priority, instead of a buffered channel (#37).

## [2.4.0] - 2026-11-30

### Added

- `Queue.JobStats` returns `stats.JobSnapshot` counters per job name, with
  total and maximum duration of finished jobs, also served by the admin
  handler at `GET /stats/jobs`. `stats.Collector` gains `Record*` methods that
  update both the totals and the per-name counters (#3).
- `metrics/prometheus`: a Prometheus collector in its own module
  (`github.com/zt4ff/gokue/metrics/prometheus/v2`) that exports `Stats` and
  `JobStats` as `gokue_*` metrics labelled by job name (#46).
- `WithMiddleware` wraps every job attempt (`gokue.Middleware`,
  `gokue.ProcessFunc`, `gokue.Attempt`) for tracing, logging or metrics (#46).
- `otel`: OpenTelemetry module (`github.com/zt4ff/gokue/otel/v2`) with a span
  per job attempt (`Middleware`) and observable metrics for `Stats` and
  `JobStats` (`RegisterMetrics`) (#46).
- `backend/storetest`: a conformance test suite for `backend.JobStore`
  implementations, run by `MemoryStore` and the MongoDB store. It replaces
  their duplicated contract tests (#32).
- `backend/postgres`: a PostgreSQL `JobStore` in its own module
  (`github.com/zt4ff/gokue/backend/postgres/v2`) using pgx and
  `FOR UPDATE SKIP LOCKED` claims, with `Open`, `New`, `WithTable` and
  `Migrate`. It passes `backend/storetest` against PostgreSQL 16 in CI (#32).

## [2.3.0] - 2026-11-27

### Added

- `Queue.Health` reports `ok`, `saturated` or `closed` with queue depth,
  capacity and worker gauges, and `Queue.HealthHandler` serves it as JSON
  (200 when ok, 503 otherwise) for readiness probes (#45).
- `Queue.AdminHandler` serves `GET /stats`, `GET /dead` (the dead-letter queue,
  without payloads) and `POST /dead/{id}/replay` as JSON for operators (#47).
- Delayed jobs: `Delay` and `RunAt` submit options. Persistent queues save the
  run time as `backend.JobRecord.RunAt` (`run_at` in MongoDB), so delayed jobs
  survive restarts. New `Scheduled` gauge in `stats.Snapshot` (#35).

### Changed

- Retries no longer hold a worker during their backoff; the job waits in the
  scheduler (in memory) or as a pending record with `RunAt` (persistent), so
  pending retries of persistent queues survive restarts. `Running` no longer
  counts jobs waiting between attempts, and jobs can finish out of submission
  order while another job backs off (#35).
- `JobStore.Claim` must not claim pending records whose `RunAt` is in the
  future. Custom stores that ignore `RunAt` run delayed jobs and retries early
  (#35).
- Persistent queues: each attempt is a separate claim, so `JobRecord.Attempts`
  counts attempts, and a job requeued after a crash uses up one attempt (#35).
- Delayed jobs count against `QueueSize` and towards `Health` saturation (#35).

## [2.2.0] - 2026-11-26

### Added

- `backend/mongodb` integration tests against a real MongoDB server, run in CI
  and locally when `GOKUE_MONGODB_URI` is set (#31).
- Dead-letter queue for persistent queues: `Queue.DeadJobs` lists jobs that
  failed for good and `Queue.Replay` runs one again with its attempts reset.
  `backend.JobRecord` gains `LastError`, the final error of a failed record,
  saved by the MongoDB store as `last_error`. New errors `ErrNotPersistent` and
  `ErrNotFailed` (#33).
- Examples: `examples/http-offload` (HTTP server handing work to a queue) and
  `examples/persistence` (a queue running jobs left in the store by an earlier
  one). CI now runs the examples (#52).

### Fixed

- The MongoDB module path is now `github.com/zt4ff/gokue/backend/mongodb/v2`.
  The path announced in 2.1.0, `github.com/zt4ff/gokue/v2/backend/mongodb`,
  could not be installed because Go requires the major-version suffix at the
  end of a module path. Import the new path and install it with
  `go get github.com/zt4ff/gokue/backend/mongodb/v2`.

## [2.1.0] - 2026-11-26

### Added

- Persistent queues: `WithStore(store, codec)` saves jobs to a
  `backend.JobStore` on submit and workers claim them from it, giving
  at-least-once delivery and recovery of jobs left unfinished by a crash.
  `WithLease` and `WithPollInterval` tune it. `config.Config` gains `Store`,
  `Codec`, `Lease`, `PollInterval` and the `config.Persistent` memory type.
  The in-memory queue is unchanged. See ADR 0001 (#28, #29).
- README: delivery guarantees per backend (#34).
- README: "Why gokue?" comparison with asynq, River, gocraft/work and errgroup (#49).

### Changed

- `backend/mongodb` is now its own Go module,
  `github.com/zt4ff/gokue/v2/backend/mongodb`, so the core module no longer
  depends on the MongoDB driver. The import path is unchanged; projects that
  import it need `go get github.com/zt4ff/gokue/v2/backend/mongodb` (#30).

## [2.0.0] - 2026-11-26

First release covered by this changelog. It includes everything in v1.0.1 plus
the changes below. Because of the breaking changes, the module path is now
`github.com/zt4ff/gokue/v2`:

```sh
go get github.com/zt4ff/gokue/v2@v2.0.0
```

and imports change from `github.com/zt4ff/gokue/...` to
`github.com/zt4ff/gokue/v2/...`.

### Features (carried over from v1.0.1)

- Bounded in-memory queue with a fixed pool of worker goroutines.
- Blocking `Submit`, non-blocking `TrySubmit`, and fire-and-forget `Run`.
- Retries with `Constant`, `Linear`, `Exponential` and `ExponentialJitter`
  backoff, per-attempt `JobTimeout`, and per-submission retry overrides.
- Job panic recovery, atomic `Stats` counters, optional structured JSON logging,
  and graceful drain-on-close shutdown.
- `backend.JobStore` interface with in-memory and MongoDB implementations (not
  yet wired into `Queue`).

### Added

- Lifecycle hooks `WithOnSuccess`, `WithOnFailure`, `WithOnRetry` receiving a
  `gokue.JobEvent` (#24).
- Live `QueueDepth`, `Running` and `IdleWorkers` gauges in `stats.Snapshot` (#26).
- `Queue.CloseWithMode` with `gokue.DrainMode` / `gokue.ImmediateMode` (#23).
- `WithRetryPredicate` and per-submission `RetryIf` options (#16).
- Public `gokue.Logger` / `gokue.Level` so external code can pass its own logger
  to `NewQueueWithLogger` (#14).
- Sentinel errors on `gokue` (`ErrClosed`, `ErrQueueFull`, `ErrNilJob`,
  `ErrNilCtx`, `ErrInvalidTask`, `ErrInvalidConfig`, `ErrInvalidShutdownMode`,
  `ErrNilQueue`) usable with `errors.Is` (#15).
- `*gokue.PanicError` with the panic value and stack trace; panics are logged as
  a `job_panic` event including the stack (#25).
- Job contexts carry the values of the `Submit` context (not its cancellation) (#25).
- Runnable Godoc examples (#6) and a benchmark suite with published numbers (#27).

### Changed

- **Breaking:** module path is `github.com/zt4ff/gokue/v2` (#7).
- **Breaking:** the `dispatcher` package moved to `internal/dispatcher`; use the
  re-exported `gokue` types instead (#23).
- **Breaking:** `Queue.Run` returns an `error` (#17).
- **Breaking:** `Close` now honours `ShutdownTimeout` (default 10s) when its
  context has no deadline; `WithShutdownTimeout(0)` waits forever (#13).
- **Breaking:** `WithMongoDB` / `config.MongoDB` make `NewQueue` fail with
  `ErrInvalidConfig` instead of silently staying in memory; `WithMongoDB` is
  deprecated until persistence is wired in (#12).
- Shutdown modes are a typed `ShutdownMode` (#20).
- `MaxRetryDelay` caps every backoff strategy, not just exponential (#19).
- The retry predicate is not called when no retries remain (#18).
- The logger closer no longer closes `os.Stdout` / `os.Stderr` (#60).

### Fixed

- `Close` ignored its timeout while a `Submit` was blocked on a full queue.
- `ImmediateMode` still ran every queued job.
- A negative per-submission `MaxRetries` skipped the job but counted it failed.
- A panic inside the dispatcher killed the worker permanently.
- Exponential backoff overflowed without `MaxRetryDelay` (negative delay, or a
  panic with jitter).
- MongoDB `Claim` returned jobs in nondeterministic order.
- Zero-delay retries still ran after `Close` timed out (#59).
- The logger closer failed with `EINVAL` when stdout is a pipe (#60).
- `examples/multiple-jobs` panicked on shutdown (#61).

### Removed

- `todo.txt` and the `.vscode/` directory from the repository (#22).

## [1.0.1] - 2026-10-12

- License update.

## [1.0.0] - 2026-10-12

- Initial tagged version.

[Unreleased]: https://github.com/zt4ff/gokue/compare/v2.5.0...HEAD
[2.5.0]: https://github.com/zt4ff/gokue/compare/v2.4.0...v2.5.0
[2.4.0]: https://github.com/zt4ff/gokue/compare/v2.3.0...v2.4.0
[2.3.0]: https://github.com/zt4ff/gokue/compare/v2.2.0...v2.3.0
[2.2.0]: https://github.com/zt4ff/gokue/compare/v2.1.0...v2.2.0
[2.1.0]: https://github.com/zt4ff/gokue/compare/v2.0.0...v2.1.0
[2.0.0]: https://github.com/zt4ff/gokue/compare/v1.0.1...v2.0.0
[1.0.1]: https://github.com/zt4ff/gokue/compare/v1.0.0...v1.0.1
[1.0.0]: https://github.com/zt4ff/gokue/releases/tag/v1.0.0
