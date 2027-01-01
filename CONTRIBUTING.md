# Contributor Documentation

Thank you for your interest in contributing to Nova! Please read the
[Code of Conduct](CODE_OF_CONDUCT.md) and [Governance](GOVERNANCE.md) documents.
To report a security vulnerability, follow [SECURITY.md](SECURITY.md) instead of opening an issue.

- [How to contribute](#how-to-contribute)
  * [Developer Certificate of Origin (DCO)](#developer-certificate-of-origin-dco)
- [Nova Components](#nova-components)
  * [Repo structure](#repo-structure)
- [Local dev setup](#local-dev-setup)
  * [Working with Makefile](#working-with-makefile)
  * [Prerequisites](#prerequisites)
  * [Local testing](#local-testing)
  * [End to end testing](#end-to-end-testing)
  * [What you can run without Elotl cloud accounts](#what-you-can-run-without-elotl-cloud-accounts)
  * [Push dev images](#push-dev-images)
  * [Dev workflows](#dev-workflows)
  * [Releasing](#releasing) (maintainers)

## How to contribute

1. For anything beyond a small fix, open an issue first (a bug report or a
   [feature request](.github/ISSUE_TEMPLATE/feature_request.md)) so the approach can be discussed.
2. Fork the repository and create a branch for your change.
3. Make your change and run `make check`. Add or update tests for every code change: new
   functionality must come with tests for it in the automated test suites (unit tests, or envtest
   and end-to-end tests where unit tests can't cover it), and bug fixes with a test that would
   have caught the bug.
4. Sign off every commit (see below) and open a pull request using the pull request template.
5. A maintainer will review your pull request. See [MAINTAINERS.md](MAINTAINERS.md) and
   [GOVERNANCE.md](GOVERNANCE.md) for who reviews and how decisions are made.

### Developer Certificate of Origin (DCO)

Nova requires every commit to be signed off under the
[Developer Certificate of Origin](https://developercertificate.org/). By signing off, you certify that you
wrote the change or otherwise have the right to submit it under the project's license (Apache 2.0).

Sign off by adding a `Signed-off-by` line to each commit message, which `git` does for you with `-s`:

```bash
git commit -s -m "Describe your change"
```

The sign-off must use your real name and an email address you can be reached at. To sign off commits you
already made on your branch, run `git rebase --signoff main` and force-push.

The DCO check on each pull request fails until every commit in it is signed off.


## Nova components
The two main components in Nova are as follows:
* [nova-agent](cmd/nova/agent)
* [nova-scheduler](cmd/nova/scheduler)

### Repo structure

* [pkg](pkg/) is the place for library functions.
* [cmd](cmd/) is the place for entry points of services/applications, which should be thin wrappers around pkg.
* [manifests](manifests/) is the place to put k8s yaml files for deployment
* [scripts](scripts/) contains bash scripts that are useful for manual runs, integration testing, etc.
* [docs](docs/) contains documentation for installing and using Nova


# Local dev setup

## Working with Makefile

Makefile has a `help` target included, which will print all Makefile comments with descriptions

```bash
make help
```

```text
Usage:
  make <target>

General
  help             Display this help.

Build
  all              Build all binaries
  nova-scheduler   Build nova-scheduler bin
  nova-jit-helper  Build nova-jit-helper bin
  nova-agent       Build nova-agent bin
  novactl          Build novactl bin
  novactl-docs     Re-generate novactl docs, which are stored in docs/KubectlNovaReference. Use it with NOVA_VERSION=vX.Y.Z to generate help text with correct default for version tags.
  codegen          Generate files
  clean            Clean build files

Test
  check            Run format, lint and tests

Docker build
  nova-images      Build nova images

Docker push
  push-nova-images  Push nova images to registry

Docker release
  release-nova-images  Release nova images

Install
  package-nova     Package nova artifact

Docs
  docs-prepare     Prepare local env for working with Docusaurus
  docs-start       Start local docs server
  docs-clean       Clean local env after docs development
```

Note:
* To build and push a specific single platform build, use DOCKER_BUILD_EXTRA_ARGS, e.g.:
  * DOCKER_BUILD_EXTRA_ARGS="--platform=linux/amd64" make nova-images; make push-nova-images
* To build and push a multi-platform build, use DOCKER_BUILD_EXTRA_ARGS and DOCKER_LOAD, e.g.:
  * DOCKER_BUILD_EXTRA_ARGS="--platform=linux/amd64,linux/arm64" DOCKER_LOAD="--push" make nova-images
* Image names come from `NOVA_IMAGE_REGISTRY` in the [Makefile](Makefile) (registry and namespace,
  `ghcr.io/elotl-nova` by default). Set it to build and push to your own registry, e.g.
  `NOVA_IMAGE_REGISTRY=ghcr.io/<you> make nova-images push-nova-images`; the test scripts read the same value.

## Prerequisites

* Go, at the version declared in [go.mod](go.mod) (the Makefile pins `GOTOOLCHAIN`, so a recent Go will
  download the right toolchain automatically)
* Docker
  * `docker buildx` needs to be setup (see [docs](https://github.com/docker/buildx#installing) for help)
  * On Apple Silicon, export `DOCKER_BUILD_EXTRA_ARGS=--platform=linux/arm64` before building images for
    local Kind clusters, or you will get unusable amd64 images.
* [goimports](https://pkg.go.dev/golang.org/x/tools/cmd/goimports): `go install golang.org/x/tools/cmd/goimports@latest`
* [golangci-lint](https://golangci-lint.run/usage/install/)
* For end-to-end tests: [kind](https://kind.sigs.k8s.io/), `kubectl`, `jq` and `envsubst`
* [grype](https://github.com/anchore/grype#installation) and `jq` to scan the Docker images for known vulnerabilities
  (`make scan-nova-images`). A weekly workflow runs the same scan on the latest release's images.

## Local testing

* `make test`: unit tests
* `make check`: code format, lint, and unit tests
* `make scan-secrets`: scan for committed secrets with gitleaks (requires Docker; also runs in CI). Allowlists for
  known fake values live in `.gitleaks.toml`.
* `make check-licenses`: check that dependency licenses are allowed (no forbidden, restricted or unknown
  licenses) and that [NOTICE](NOTICE) reproduces every dependency's NOTICE file (also runs in CI). When a new
  dependency ships a NOTICE file, add a `--- <module> ---` section with its text to NOTICE.

To catch credentials before they are committed, install the optional [pre-commit](https://pre-commit.com/)
hook. It runs the same gitleaks scan as `make scan-secrets` on your staged changes each time you commit, and
needs Go but not Docker:

```bash
pip install pre-commit
pre-commit install
```

## End to end testing

See [systest/README.md](systest/README.md) for running the end-to-end tests locally on Kind.

To run systests via Github actions, add a comment to the pull request you
want to run the systests against with the string "/test kind" (systests),
"/test jit" (JIT systests), "/test tutorials" (tutorials), or "/test all"
(all of the above). These runs use repository secrets, so only users with
write access to the repository can trigger them, and only on pull requests from
branches in this repository; comments from other users get a confused emoji and
are ignored. On a pull request from a fork, the trigger is refused with a comment
explaining why: a maintainer reviews the change and pushes it to a branch here
to run these tests. Pull requests from forks still get the lint and unit checks, once a
maintainer approves the workflow run.

The Kind end-to-end tests don't run automatically on pull requests: comment `/test kind`
(or `/test all`) to run them. They also run after each merge to `main` that changes Nova
code (`charts/`, `cmd/nova/`, `pkg/`, `systest/nova/`, the Dockerfiles or the Makefile).

A rocket emoji on the comment will confirm that the request is processed.
After the run has completed a comment with the results and a link to the
build will be posted in the pull request.

Maintainers can also run the end-to-end tests on AKS by commenting `test nova AKS`. This uses
the project's Azure account and is not required before merge, because of its cost.

## What you can run without Elotl cloud accounts

Everything except the cloud end-to-end suites runs on your machine or on Kind clusters, using
images you build locally. No Elotl registry, cloud or Docker Hub account is needed.

| Suite | Command | Needs |
| --- | --- | --- |
| Format, lint, unit tests | `make check` | Go, goimports, golangci-lint |
| Unit tests only | `make test` | Go |
| Envtest integration tests | `make setup-envtest && make test-envtest` | Go (downloads envtest binaries) |
| End-to-end tests on Kind | `./systest/nova/kind/run.sh` (what CI runs) or `./systest/nova/run_nova_e2e_novactl.sh` | Docker, kind, kubectl, jq, envsubst; see [systest/README.md](systest/README.md) |
| Just-in-Time (JIT) tests on Kind | `./systest/nova/setup_e2e_test_novactl.sh`, then `./systest/nova/run_tests_jit.sh` | Same as Kind end-to-end |
| Tutorials on Kind | `./systest/nova/run_tutorials.sh` | Kind end-to-end tools plus `novactl`, [runme](https://docs.runme.dev/installation/cli), [cmctl](https://cert-manager.io/docs/reference/cmctl/) and [kubectl-argo-rollouts](https://argo-rollouts.readthedocs.io/en/stable/installation/) |
| End-to-end tests on AKS | `test nova AKS` PR comment | Project Azure account (maintainers only) |

Notes:

* `./systest/nova/kind/run.sh` creates a pool of Kind clusters, 15 by default. On a laptop, lower it,
  for example `NOVA_POOL_SIZE=4 ./systest/nova/kind/run.sh -run TestPopulatingDeployment`. CI runs it on
  standard GitHub runners (4 vCPUs) with `NOVA_POOL_SIZE=6`.
* Docker Hub limits anonymous image pulls. If Kind clusters hit pull-rate limits, run `docker login`
  with any Docker Hub account; CI does the same.

## Push dev images

To test images on remote clusters, build them and push them to a registry you can write to. Image
names default to `ghcr.io/elotl-nova/nova-agent-dev` and `ghcr.io/elotl-nova/nova-scheduler-dev`; override them for your registry:

```shell
make nova-images push-nova-images \
  NOVA_AGENT_REPO=<registry>/nova-agent-dev \
  NOVA_SCHEDULER_REPO=<registry>/nova-scheduler-dev
```

Local Kind clusters don't need a registry; the end-to-end scripts build images and load them into Kind
directly.

## Dev workflows

### Making changes to Nova CRDs

1) Update the CRD in types.go under pkg/apis/
2) run ./scripts/update-codegen.sh
3) run ./scripts/update-crdgen.sh
4) run ./scripts/reload_novactl.sh
5) Setup the Nova Kind env locally using this script: ./systest/nova/setup_e2e_test_novactl.sh

### Running a single unit test

```bash
cd pkg/nova && go test -v --run TestGetTargetCluster
```

### Verbose logs in a unit test

Add this snippet to the test you are running to see klog output:

```go
flag.Parse()
klog.InitFlags(nil)
flag.Set("v", "4")
flag.Set("logtostderr", "true")
```

## Releasing

This section is for maintainers.

Before releasing, make sure the release commit has passed the integration test.

### Bumping Docker base images

Before tagging a release, bump the pinned base images (alpine, golang, alpine/helm) in
`Dockerfile.nova-scheduler` and `Dockerfile.nova-agent`. The script uses Renovate (run via Docker, no
GitHub token needed) to look up newer tags and digests per `renovate.json`, and edits the Dockerfiles in
place; it does not create branches or PRs.

```bash
./scripts/bump-base-images.sh --dry-run      # show proposed updates, change nothing
./scripts/bump-base-images.sh                # apply all updates
./scripts/bump-base-images.sh --patch-only   # only patch bumps and digest refreshes (e.g. stay on current Go minor)
```

Requires docker, jq and perl. Review the result with `git diff`. If the golang image moves to a new Go
minor version, check that it is compatible with the `go` version in go.mod and `GOTOOLCHAIN` in the
Makefile. Then open a PR with the changes as usual.

### Tagging the release

Tag the release commit with `nova-vX.Y.Z` and push the tag. Only repository admins can create, move or
delete `nova-v*` tags (the "release tags" ruleset). Release a candidate first: a tag with a suffix, such
as `nova-v1.6.0-rc1`, is published as a pre-release and never becomes "Latest". Then tag the same commit
as the release:

```bash
git tag -a nova-v1.6.0-rc1 origin/main -m 'Nova version v1.6.0-rc1'
git push origin nova-v1.6.0-rc1
# after checking the release candidate:
git tag -a nova-v1.6.0 'nova-v1.6.0-rc1^{}' -m 'Nova version v1.6.0'
git push origin nova-v1.6.0
```

Don't move or delete a tag that has been pushed: if a release candidate needs a fix, tag the next one
(`-rc2`).

The [release workflow](https://github.com/elotl-nova/elotl-nova/actions/workflows/nova_release.yml) builds and
publishes the images, packages and novactl binaries; release artifacts appear on the
[releases page](https://github.com/elotl-nova/elotl-nova/releases). Each release also includes SPDX SBOMs
(`*.spdx.json`), generated with [syft](https://github.com/anchore/syft): one per image and platform, and one per
novactl binary.

### Publishing the docs

The docs at [docs.elotl.co](https://docs.elotl.co/) are built from the public
[elotl/docs](https://github.com/elotl/docs) repository. Its `dino-files/build.sh` takes the docs of each
Nova version from 1.6 on from that version's newest release tag in this repository
(`nova-vX.Y.<patch>`; release candidates are skipped), so there is nothing to push here: tag the release
first, then publish its docs from a clone of `elotl/docs`. (Nova 1.5 and earlier come from the
`nova-vX.Y` release branches in the old `elotl/nova` repository.)

1. For a new minor version, for example 1.7, add `"v1.7"` at the top of `dino-files/nova_versions.json`,
   add its sidebar in `dino-files/nova_versioned_sidebars` and update `dino-files/sidebarsNova.js` (see
   `dino-files/README.md`). A patch release (1.6.1) needs no change here: the build picks up the newest
   `nova-v1.6.<patch>` tag.

2. Build the docs on a new branch, check them locally, and open a PR. Run this in the `elotl/docs`
   clone, whose default branch is `master` (not `main`). Replace `1.6.0` with the release version:

   ```bash
   cd docs           # your clone of https://github.com/elotl/docs
   git checkout master && git pull
   git checkout -b nova-v1.6.0
   cd dino-files
   ./build.sh
   ./serve.sh        # check the rendered docs in a local browser
   cd ..
   git add docs dino-files
   git commit -s -m "Update docs for Nova v1.6.0"
   git push origin nova-v1.6.0
   ```

   See [elotl/docs#228](https://github.com/elotl/docs/pull/228) (a patch release) and
   [elotl/docs#232](https://github.com/elotl/docs/pull/232) (Luna's new minor version, with the version
   list and sidebar) for example PRs. Merging it runs the
   "pages build and deployment" workflow, and the updated docs appear on docs.elotl.co when it finishes.
