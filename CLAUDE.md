# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## What Nova is

Nova is a policy-driven, cloud-agnostic fleet manager for Kubernetes. A central **Nova Control Plane**
evaluates `SchedulePolicy` resources and decides which **workload cluster(s)** in the fleet a given
Kubernetes resource (Deployment, StatefulSet, Job, Service, custom resources like NIMService/Dynamo/
LeaderWorkerSet/KServe, etc.) should be placed on. A **Nova Agent** runs in each workload cluster,
talking to the control plane exclusively through the Kubernetes API server (agents never call the
scheduler or other control-plane components directly). See `docs/intro.md` for the conceptual overview
and `docs/contribution.md` for the contributor guide.

## Repo layout

- `pkg/nova` — the core library: schedule/cluster/status controllers, the scheduler, policy evaluation,
  group/spread scheduling logic, resource estimation, webhooks (`pkg/nova/webhook`), and `novactl`
  helper code (`pkg/nova/ctl`). This is where almost all business logic lives; most files here have a
  co-located `_test.go`, and some also have `_bench_test.go` / `_envtest_test.go` variants.
- `pkg/apis` — CRD Go types, one subpackage per API group (`cluster`, `policy`, `recovery`, `nimservice`),
  each versioned (`v1alpha1`). `zz_generated.*.go` files here are code-generated — never hand-edit them.
- `pkg/generated` — client-go generated clientset/informers/listers for the CRDs above (also generated,
  do not hand-edit).
- `pkg/kubernetes` — shared low-level k8s helpers.
- `pkg/e2etest/nova` — end-to-end test suite (build-tagged `e2etest`), run against real/Kind clusters.
- `cmd/nova/scheduler`, `cmd/nova/agent` — thin entry-point binaries for the two main Nova components
  (nova-scheduler runs in the control plane, nova-agent runs in each workload cluster); logic should live
  in `pkg/`, not here.
- `cmd/nova/cli` — the `novactl` / `kubectl-nova` CLI.
- `cmd/host-execute` — `nova-jit-helper` binary used by the Just-in-Time cluster feature.
- `manifests/` — Kubernetes YAML for deploying Nova; `charts/` — Helm charts (`agent`, `scheduler`).
- `systest/` — Kind/cloud end-to-end test orchestration scripts (see `systest/README.md`).
- `scaletest/` — scale-testing tooling.
- `scripts/` — codegen and dev-utility scripts (`update-codegen.sh`, `update-crdgen.sh`, `reload_*.sh`).

## Common commands

Build:
```bash
make nova-agent           # build nova-agent binary
make nova-scheduler       # build nova-scheduler binary
make novactl              # build novactl / kubectl-nova binary
make all                  # nova-agent + nova-scheduler
```

Test:
```bash
make test                                          # go test ./... (all unit tests)
make test-race                                     # race detector, 60s timeout
make test-envtest                                  # Tier 1 envtest integration tests (pkg/nova, run='^TestEnvtest_')
make test-envtest-pprof                            # Tier 2 envtest benchmarks with pprof output

# Single unit test:
cd pkg/nova && go test -v --run TestGetTargetCluster

# Single envtest test (requires setup-envtest; see `make setup-envtest`):
eval $(setup-envtest use <k8s-version> -p env) && go test -tags envtest -v -run '^TestEnvtest_Foo$' ./pkg/nova
```
Unit tests run with `KUBE_FEATURE_WatchListClient=false` and a pinned `GOTOOLCHAIN`; use `make test` rather
than a bare `go test ./...` where possible so these are set consistently.

Format & lint:
```bash
make format    # goimports -w over all non-vendor, non-generated .go files
make lint      # go vet ./... && golangci-lint run ./...
make check     # format + lint + test
```
`.golangci.yml` enables `cyclop` (max-complexity 15), `gocritic`, `copyloopvar`, `makezero`, `prealloc`,
`promlinter`, `wastedassign`, plus `goimports` formatting.

CRD/codegen changes — when editing types under `pkg/apis/*/types.go`:
```bash
./scripts/update-codegen.sh     # regenerate clientset/informers/listers in pkg/generated
./scripts/update-crdgen.sh      # regenerate CRD manifests
./scripts/reload_novactl.sh     # reload local novactl with the new CRDs
```
(`make codegen` runs the first two.) Then set up a local Kind env with
`./systest/nova/setup_e2e_test_novactl.sh` to exercise the change.

Kubernetes versions — all K8s versions (Kind node image, e2e release matrix, control-plane
apiserver/controller-manager images, kubectl, envtest) live in `k8s-versions.env`. Edit only that file, then:
```bash
make sync-k8s-versions    # copy into chart values, Dockerfile.nova-scheduler, try-nova scripts
make check-k8s-versions   # CI (lint job) fails if these drift
```

End-to-end tests (Kind):
```bash
./systest/nova/run_nova_e2e_novactl.sh                       # full spin-up/test/teardown
./systest/nova/run_nova_e2e_novactl.sh -run TestPopulatingDeployment  # single e2e test
KEEP_CLUSTERS=yes ./systest/nova/run_nova_e2e_novactl.sh      # keep Kind clusters after run
./systest/nova/teardown_kind_cluster.sh                       # manual teardown
```
On Apple Silicon, export `DOCKER_BUILD_EXTRA_ARGS=--platform=linux/arm64` first or images will be
unusable amd64 builds. E2E tests live in `pkg/e2etest/nova` (build tag `e2etest`) and expect a `cp`
cluster (control plane) plus workload cluster(s); see `systest/README.md` for running against existing
clusters via `CP_KUBECONFIG` / `WORKLOAD_KUBECONFIG_*` / `NOVA_KUBECONFIG` env vars.

On a PR, e2e/tutorial suites are triggered via PR comments: `/test kind`, `/test jit`,
`/test tutorials`, `/test all` (runs all three), `test nova EKS`, `test nova GKE`.

Docker images:
```bash
make nova-images          # build agent+scheduler images
make push-nova-images     # push them
DOCKER_BUILD_EXTRA_ARGS="--platform=linux/amd64,linux/arm64" DOCKER_LOAD="--push" make nova-images
```

## Architecture notes

- **Control plane vs. agent split**: `nova-scheduler` (control plane) and `nova-agent` (per-workload-cluster)
  are separate binaries built from the same `pkg/nova` library, packaged as `pkg/nova/ctl/nova-agent.tgz`
  and `pkg/nova/ctl/nova-scheduler.tgz` (helm chart bundles built by the Makefile and required as
  prerequisites for `test`/`lint`). Communication between them is *only* via the Kubernetes API — the
  agent watches/writes resources that the scheduler on the control plane also watches, there is no
  direct RPC between them.
- **Controllers**: business logic is organized as controller-runtime style reconcilers in `pkg/nova`
  (`schedule_controller.go`, `cluster_controller.go`, `status_controller.go`, `status_merger_controller.go`,
  `policy_controller.go`, `cluster_registration_controller.go`, `recovery_run_controller.go`,
  `received_alert_controller.go`, `cp_rbac_controller.go`). `controller_factory.go` provides a generic
  `ControllerFactory` that lazily instantiates a `Controller` per-GVK via a `ControllerInitFunc` —
  this is how Nova adds reconciliation for arbitrary/dynamically-discovered resource kinds (see
  `dynamicinformer/`, `watchedgvrs.go`).
  - Status flows back from workload cluster → control plane through `status_merger_controller.go` /
    `status_merge_util.go`, which merge per-cluster object status (e.g. ReplicaSet `observedGeneration`,
    conditions) into the control-plane copy of the resource.
- **Scheduling**: `scheduler.go` + `pkg/nova/scheduler` implement placement decisions;
  `schedule_group_order.go`, `group_util.go`, and `spread_util.go` implement Group and Spread scheduling
  semantics; `resource_estimation.go` / `pod_requests.go` compute capacity requirements for
  capacity-based scheduling; `cluster_cloudprovider_scale.go` handles JIT (Just-in-Time) cluster
  create/standby/resume behavior.
- **API types** (`pkg/apis/<group>/v1alpha1/types.go`): `policy` defines `SchedulePolicy`
  (`ResourceSelectors`, `NamespaceSelector`, `ClusterSelector`/`OrderedClusterSelector`, grouping/spread
  config); `cluster` defines the `Cluster` CRD representing a registered workload cluster; `recovery`
  defines disaster-recovery resources (Postgres/FerretDB automation); `nimservice` defines the
  NIMService CRD for NVIDIA NIM placement (SkyNIM/SuperSkyNIM). Files matching `zz_generated.*.go` and
  everything under `pkg/generated` are produced by `scripts/update-codegen.sh` — edit `types.go`, then
  regenerate; never hand-edit generated files.
- **Webhooks** (`pkg/nova/webhook`): admission/mutating webhooks for SchedulePolicy validation, recovery
  plan validation, alertmanager alert ingestion, and a Luna-autoscaler mutating webhook.
- **novactl** (`cmd/nova/cli`, backed by `pkg/nova/ctl`): the `kubectl-nova` plugin used to install/manage
  the control plane and agents (Helm-based install/upgrade logic lives in `pkg/nova/ctl/*_helm.go` and
  `control_plane*.go`/`agent_helm.go`).

## Open-source prep: audited and intentionally kept (Nov 2026)

Do not flag these again in open-source readiness reviews:
- `602401143452` ECR refs (AWS's public EKS registry) and the `123456789012` placeholder are not real account IDs.
- `@elotl.co` addresses (`info@`, `support@`, `robot@`, `security@`, `conduct@`) are public contacts.
- Named TODOs (`jlanford`, `vagababov`, `jonesdl`) come from upstream code/manifests.
- People's names in `README.md` and `blogs/` are public talk/author credits.
- `blogs/`, `profiling/`, `try-nova-public-dir/` and `experiments/` ship publicly by decision.
- `.idea/` and local `novactl-*` binaries are gitignored, not tracked.
- `elotl-dev` in GKE CI/systest/scaletest scripts: known, deferred to the fresh public repo.
- The docs-publishing runbook (CONTRIBUTING.md, "Publishing the docs") references the `elotl/docs` repo,
  which is public.

New instances of these patterns (e.g. a new real account ID or personal name) should still be flagged.
