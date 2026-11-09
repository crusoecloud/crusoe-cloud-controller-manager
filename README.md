# Crusoe Cloud Controller Manager (CCM)

This repository defines the official Cloud Controller Manager (CCM) for use with [Crusoe Cloud](https://crusoecloud.com/), the world's first carbon-reducing, low-cost GPU cloud platform.

## Getting Started

Please follow the [Helm installation instructions](https://github.com/crusoecloud/crusoe-cloud-controller-manager-helm-charts) to install the CCM.

## VPC-native pod routing

For VPC-native (non-overlay) pod routing the CCM uses the **upstream
cloud-provider route controller** (`node-route-controller`), backed by a Crusoe
`cloudprovider.Routes` implementation that programs one SDN pod CIDR allocation
per node, plus a small `crusoe-podcidr-mirror` controller that copies each
node's cilium-assigned v4 `/24` from `CiliumNode.spec.ipam.podCIDRs` into
`node.spec.podCIDR`/`podCIDRs` (write-once).

Everything is gated by the `CRUSOE_ROUTING_MODE` environment variable:

- `overlay` (default, or unset): `Cloud.Routes()` reports no route support, so
  the upstream route controller self-disables, and the mirror is not started.
  This is the behavior for existing clusters, no flags required.
- `native`: routes are reconciled every `--route-reconciliation-period`
  (default 10s). When a node first appears the mirror sets the
  `NodeNetworkUnavailable` condition to `True`; the kube-controller-manager
  node-lifecycle controller translates it to the standard
  `node.kubernetes.io/network-unavailable:NoSchedule` taint, and the route
  controller flips the condition to `False` once the node's route is
  programmed, which lifts the taint. Nothing else may write that condition:
  the cilium operator must run with `--set-cilium-is-up-condition=false`
  (Helm `operator.setNodeNetworkStatus: false`), otherwise it clears the
  condition as soon as the agent is up and pods schedule before the route
  exists.

In native mode the deployment must also set `CRUSOE_VPC_ID` and
`CRUSOE_VPC_PREFIX_RESERVATION_IDS` (comma-separated reservation ids in creation
order, one at cluster create, more after a pod-range expansion). These three
routing variables are all-or-none: a partial set fails CCM startup loudly (it
indicates misrendered config). The SDN project id comes from `CRUSOE_PROJECT_ID`
and the cluster location is resolved at startup from the cluster object, then
mapped to the SDN's internal location name via its `ListLocations` RPC (the
region coordinator accepts internal names only; an unknown location is fatal);
`--cluster-name` must carry the Crusoe cluster id (UUID), which the deployment
already passes.

In native mode `--cluster-cidr` is optional: when unset, the CCM fetches the
VPC network's CIDR at startup and uses that (an explicitly set flag wins; a
failed lookup is fatal). The flag only scopes which stale routes the upstream
controller may delete, and VPC prefix reservations are carved from the VPC
range, so the VPC CIDR always covers them. It never needs updating, in
particular not when a pod range is added after cluster creation (a second
cilium cluster-pool CIDR): that expansion is handled by appending the new
reservation id to `CRUSOE_VPC_PREFIX_RESERVATION_IDS`.
`--configure-cloud-routes` is left at its default (`true`);
`--allocate-node-cidrs` must not be set (cilium cluster-pool IPAM owns pod CIDR
allocation).

The SDN gRPC endpoint is configured via:

- `REGION_ENDPOINT`, the region coordinator gRPC address as `host` or
  `host:port`. This is the value addon-controller renders from the
  cmk-addon-catalog ConfigMap's `regionEndpoint` key, a bare host, so a value
  without a port gets the default region port `9090` appended.
- `CRUSOE_SDN_USE_FAKE`, set to `true` to run an **in-memory logging fake**
  instead of dialing an endpoint (local development only: SDN state lives in
  the process and is not persisted).
- Native mode requires **exactly one** of those two. Neither set, or both set,
  fails CCM startup loudly; there is no silent fallback to the fake.
- `CRUSOE_SDN_CERT_FILE`, `CRUSOE_SDN_KEY_FILE`, `CRUSOE_SDN_CA_FILE`, client
  mTLS material. All-or-none, and they require `REGION_ENDPOINT`. Endpoint
  set with the cert trio absent uses a plaintext connection (local dev); with
  the full trio it uses mTLS.

Building the CCM pulls private `gitlab.com/crusoeenergy/*` modules, so set
`GOPRIVATE=gitlab.com/crusoeenergy/*` (or the equivalent git/netrc auth) when
building from source.

See [`docs/designs/vpc-native-pod-routing-ccm.md`](docs/designs/vpc-native-pod-routing-ccm.md)
for the full design, including the flags contract and the RBAC the controllers
need (section 14). In v2 the CCM Deployment is rendered by addon-controller, which
owns the flag/env/RBAC manifests.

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
