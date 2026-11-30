# Contributing to gokue

Thanks for helping improve gokue. Bug reports, docs fixes, and pull requests are
all welcome.

Please follow the [Code of Conduct](CODE_OF_CONDUCT.md). Report security
problems privately as described in [SECURITY.md](SECURITY.md), not as issues.

## Finding work

Planned work is tracked as [GitHub issues](https://github.com/zt4ff/gokue/issues),
grouped by [milestone](https://github.com/zt4ff/gokue/milestones). Issues labelled
`good-first-issue` are a good place to start. Comment on an issue before starting
larger changes so work isn't duplicated.

## Public API

From v2.0.0 the packages below follow [semantic versioning](https://semver.org);
breaking changes to them need a new major version (and module path suffix, e.g.
`/v3`). Record every user-visible change under `Unreleased` in CHANGELOG.md:

- `gokue` (the `Queue` API, options, errors, `ShutdownMode`, `JobEvent`)
- `config`, `stats`, `job`
- `backend`
- `backend/mongodb`, a separate Go module (`backend/mongodb/go.mod`) so the
  core module does not depend on the MongoDB driver. Run `go vet`, `staticcheck`
  and `go test` from that directory too when you change it; set
  `GOKUE_MONGODB_URI` (e.g. `mongodb://localhost:27017`) to include the
  integration tests against a real server. It is released
  with its own tags, `backend/mongodb/vX.Y.Z`.
- `backend/postgres`, a separate Go module in the same way, tested against a
  real server when `GOKUE_POSTGRES_URI` is set (e.g.
  `postgres://postgres:postgres@localhost:5432/postgres`). Tags are
  `backend/postgres/vX.Y.Z`.
- `metrics/prometheus`, a separate Go module in the same way so the core does
  not depend on the Prometheus client. Tags are `metrics/prometheus/vX.Y.Z`.
- `otel`, a separate Go module in the same way so the core does not depend on
  OpenTelemetry. Tags are `otel/vX.Y.Z`.

`internal/dispatcher` and `internal/logger` are implementation details and may
change in any release. New user-facing behaviour should be exposed through
`gokue`, re-exporting internal types with aliases where needed.

## Development setup

- Go 1.22 or newer (the minimum is set in `go.mod`).
- [staticcheck](https://staticcheck.dev) at the version pinned in
  `.github/workflows/ci.yml`:

  ```sh
  go install honnef.co/go/tools/cmd/staticcheck@v0.8.2
  ```

The MongoDB and PostgreSQL backend tests skip their integration tests unless a
server URI is set, so they do not need a running server.

## Before opening a pull request

Run the same checks as CI:

```sh
gofmt -l .            # must print nothing
go vet ./...
staticcheck ./...
go test -count=1 -race ./...
```

## Pull request guidelines

- Keep each PR focused on one issue or change, and reference it (`Closes #123`).
- Add a test that fails without your change for every bug fix.
- Update `README.md` when public behaviour or the API changes.
- Exported identifiers need doc comments.
- Avoid new dependencies in the core module; backend-specific dependencies
  belong in their backend package.

## Reporting bugs

Open an issue with the gokue and Go versions, a minimal reproduction, and the
expected versus actual behaviour.
