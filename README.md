# Crusoe Cloud Controller Manager (CCM)

This repository defines the official Cloud Controller Manager (CCM) for use with [Crusoe Cloud](https://crusoecloud.com/), the world's first carbon-reducing, low-cost GPU cloud platform.

## Getting Started

Please follow the [Helm installation instructions](https://github.com/crusoecloud/crusoe-cloud-controller-manager-helm-charts) to install the CCM.

## Development

Local shared mise tasks require Crusoe GitLab read access to the private
`crusoeenergy/tools` project. The public GitHub lint and release workflows remain
independent and do not fetch those private tasks.

Install mise, then run `mise install` in this directory. The root `mise.toml` and
`mise.lock` select Go 1.26.10 and golangci-lint 2.12.2 for local commands and CI.
Use mise 2026.10.17 or newer; remote shared tasks require experimental mode,
which this project enables.

Existing Make target names remain available. `make ci` runs module tidiness,
shared coverage and race tests, lint, and formatting checks. CI invokes the shared
mise tasks directly. `make test-ci` uses shared `junit.xml`, `coverage.out`,
`coverage.html`, and `coverage.xml` outputs. `make lint` and `make lint-ci` call the
shared check and write `gl-code-quality-report.json`. The previous `tests.xml` and
`golangci-lint.json` aliases are retired. Failed invocations follow shared task
behavior: an existing report can remain if a check exits before replacing it.

The golangci-lint v2 configuration retains the explicit analyzer set. `gosimple`
and `stylecheck` checks are part of `staticcheck`, and type checking remains a
mandatory compilation step. Configured v2 formatters are checked without changing
files by `mise run go:lint:check`; `mise run go:lint` applies formatting and lint fixes.
The shared CI lint job keeps formatting blocking.

`make test-ci` and the local check workflow call `go:mod-tidy:check`,
`go:test:cover`, then `go:test:race` in order. `make precommit` runs `go:mod-tidy`, then `go:lint` for lint fixes and formatting.
Task imports use tools `master`. A manually provided
`CRUSOE_TASKS_URL` overrides the whole task-directory URL; CI does not set it
automatically.

GitLab uses the shared `mise`/`go` components on `tools@master`. Shared test,
coverage, lint, schedule, image-tag and publication dependency policies apply.
GitLab secret, SAST, IaC and dependency scans are supplied by the central security
policy. The independent Wiz dependency scan remains project-configured. The former
local container scan is retired as a separate policy change.
The shared Go build produces static Linux amd64 binaries under `bin/linux-amd64/`;
the runtime Dockerfile packages those outputs. Local `make build` keeps the
existing `dist/` output contract. No Helm charts are present in this repository.

The public GitHub semantic-tag/GoReleaser workflow and `Dockerfile.goreleaser`
remain unchanged. Internal regular builds retain the existing
`CRUSOE_CLOUD_CONTROLLER_MANAGER_VERSION`/`NAME` linker inputs; deterministic
hash builds use the shared fixed reproducible flags. Local `make build` calls
`go build` through `mise exec` without adding shared build metadata; its `PKG`,
`NAME`, and `BUILDDIR` inputs remain available. `make install` directly runs
`go install` with `PKG`. Test selection uses native `GOFLAGS`, for example
`GOFLAGS="-tags=unit,integration" make test`; the legacy `BUILDTAGS` variable is
no longer translated. Local race tests use shared `go:test:race`, including its
`CGO_ENABLED=1` setting. `make cross` and `make build-linux` call shared `go:build`
directly. `make cross` retains `GO_LDFLAGS`, `PKG`, `NAME`, and `BUILDDIR` overrides;
`make build-linux` retains `GOARCH`, `NAME`, and `LDFLAGS_LINUX`, writing to `bin/`.
Both clear shared linker defaults before applying their own linker flags; use
the target's linker variable rather than `GOFLAGS` for `-ldflags`. They also use
shared main-package discovery, which runs `go list ./...` before building the
selected package.

For local container builds, prepare the same prebuilt output consumed by CI:

```sh
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 GO_BUILD_DIR=bin/linux-amd64 mise run go:build
docker build .
```
