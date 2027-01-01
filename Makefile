# Copyright The Nova Authors
#
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#
#     http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.
#
# SPDX-License-Identifier: Apache-2.0

GOCMD?=go
# Go release from go.mod's go line; tests run on it (GOTOOLCHAIN) so they match CI.
GO_VERSION := $(shell awk '/^go /{print $$2}' go.mod)
DOCKER?=docker
KUBECTL?=kubectl
DOCKER_LOAD?=--load
ENVSUBST?=envsubst

# Kubernetes versions (K8S_VERSION, ENVTEST_K8S_VERSION, ...) from k8s-versions.env,
# loaded as `?=` so environment/command-line overrides still win.
$(foreach kv,$(shell grep -E '^[A-Z0-9_]+=' k8s-versions.env),$(eval $(subst =, ?= ,$(kv))))

CGO_ENABLED ?= 0
GOOS ?= $(shell $(GOCMD) env GOOS)
GOARCH ?= $(shell $(GOCMD) env GOARCH)

GO_BUILD_ENV = CGO_ENABLED=$(CGO_ENABLED) GOOS=$(GOOS) GOARCH=$(GOARCH)

PKG_SRC=$(shell find . -type f -name '*.go')

# set this to 0 to disable fetching cache from dockerhub, it speeds up local dev
NOVA_REMOTE_DOCKER_CACHE_ENABLED?=1

PREFIXED_NOVA_VERSION?=$(shell git describe --tags --match "nova-v*" 2>/dev/null)

# With no nova-v* tag reachable (e.g. a fresh clone of a new repository),
# fall back to a placeholder SemVer so the charts still build and lint.
NOVA_VERSION?=$(if $(PREFIXED_NOVA_VERSION),$(subst nova-,,$(PREFIXED_NOVA_VERSION)),v0.0.0-dev-$(shell git rev-parse --short HEAD 2>/dev/null || echo unknown))

GIT_COMMIT?=$(shell git rev-parse --short HEAD)
CURRENT_TIME?=$(shell date +%Y%m%d%H%M%S)

GOOS=$(shell $(GOCMD) env GOOS)
GOARCH=$(shell $(GOCMD) env GOARCH)

# Registry and namespace of the Nova images: "elotl" (Docker Hub) or e.g.
# "ghcr.io/elotl-nova". Every Nova image name derives from it: builds and
# pushes, the novactl defaults, release packages, test scripts (which read it
# with `make -s --no-print-directory print-<VARIABLE>`) and CI registry logins.
# The chart defaults in charts/*/values.yaml must match it.
NOVA_IMAGE_REGISTRY?=ghcr.io/elotl-nova
# Registry host for logins and pull secrets: the first path element when it
# names a host (contains "." or ":"), otherwise Docker Hub.
NOVA_IMAGE_REGISTRY_FIRST=$(firstword $(subst /, ,$(NOVA_IMAGE_REGISTRY)))
NOVA_IMAGE_REGISTRY_HOST=$(if $(findstring .,$(NOVA_IMAGE_REGISTRY_FIRST))$(findstring :,$(NOVA_IMAGE_REGISTRY_FIRST)),$(NOVA_IMAGE_REGISTRY_FIRST),docker.io)

NOVA_SCHEDULER_REPO=$(NOVA_IMAGE_REGISTRY)/nova-scheduler-dev
NOVA_SCHEDULER_RELEASE_REPO=$(NOVA_IMAGE_REGISTRY)/nova-scheduler
NOVA_AGENT_REPO=$(NOVA_IMAGE_REGISTRY)/nova-agent-dev
NOVA_AGENT_RELEASE_REPO=$(NOVA_IMAGE_REGISTRY)/nova-agent
# Registry credentials baked into novactl and the release charts. Provide them
# via the environment (CI secrets or a local export); empty means no pull secret.
NOVA_DOCKER_USERNAME?=
NOVA_DOCKER_PASSWORD?=
NOVA_CLI_BIN_NAME=novactl-$(GOOS)-$(GOARCH)-$(NOVA_VERSION)
NOVA_JIT_HELPER_BIN_NAME=nova-jit-helper-$(GOOS)-$(GOARCH)-$(NOVA_VERSION)

DOCKER_BUILD_EXTRA_ARGS?=--platform=linux/amd64

NOVA_LDFLAGS=-ldflags "\
-X main.NovaAgentImageRepository=$(NOVA_AGENT_RELEASE_REPO) \
-X main.NovaSchedulerImageRepository=$(NOVA_SCHEDULER_RELEASE_REPO) \
-X main.BuildVersion=$(NOVA_VERSION) \
-X main.BuildTime=$(CURRENT_TIME) \
-X main.BuildCommit=$(GIT_COMMIT)"

# novactl only: adds the registry credentials on top of NOVA_LDFLAGS.
NOVA_CTL_LDFLAGS=-ldflags "\
-X main.NovaAgentImageRepository=$(NOVA_AGENT_RELEASE_REPO) \
-X main.NovaSchedulerImageRepository=$(NOVA_SCHEDULER_RELEASE_REPO) \
-X main.BuildVersion=$(NOVA_VERSION) \
-X main.BuildTime=$(CURRENT_TIME) \
-X main.BuildCommit=$(GIT_COMMIT) \
-X github.com/elotl-nova/elotl-nova/pkg/nova/ctl.DockerUsername=$(NOVA_DOCKER_USERNAME) \
-X github.com/elotl-nova/elotl-nova/pkg/nova/ctl.DockerPassword=$(NOVA_DOCKER_PASSWORD)"

NOVA_IMAGE_TAG=$(NOVA_VERSION)

# Helm requires a valid SemVer 2 for Chart.yaml's `version`/`appVersion`.
# NOVA_VERSION is used verbatim for image tags (where "dev" is fine), but for
# the chart we normalize non-SemVer values (e.g. "dev") to "0.0.0-<value>" so
# `helm lint`/`helm package` accept it.
CHART_VERSION=$(if $(shell echo "$(NOVA_VERSION)" | grep -E '^(v)?[0-9]+\.[0-9]+\.[0-9]'),$(NOVA_VERSION),0.0.0-$(NOVA_VERSION))

# Build args passed into the Docker build so the in-container make reuses the
# host-computed version metadata instead of shelling out to git (which is not
# installed in the builder images).
NOVA_VERSION_BUILD_ARGS=--build-arg NOVA_VERSION=$(NOVA_VERSION) \
--build-arg GIT_COMMIT=$(GIT_COMMIT) \
--build-arg CURRENT_TIME=$(CURRENT_TIME)

##@ General

.PHONY: help
help: ## Display this help.
	@awk 'BEGIN {FS = ":.*##"; printf "\nUsage:\n  make \033[36m<target>\033[0m\n"} /^[a-zA-Z_0-9-]+:.*?##/ { printf "  \033[36m%-15s\033[0m %s\n", $$1, $$2 } /^##@/ { printf "\n\033[1m%s\033[0m\n", substr($$0, 5) } ' $(MAKEFILE_LIST)

##@ Build

all: ## Build all binaries
all: nova-agent nova-scheduler

pkg/nova/ctl/nova-agent.tgz:  ## Archive of the nova agent helm chart
pkg/nova/ctl/nova-agent.tgz: charts/agent/Chart.yaml charts/agent/values.yaml charts/agent/templates/*
	helm package charts/agent --version $(CHART_VERSION)
	mv nova-agent-$(CHART_VERSION).tgz $@

pkg/nova/ctl/nova-scheduler.tgz:  ## Archive of the nova scheduler helm chart
pkg/nova/ctl/nova-scheduler.tgz: charts/scheduler/Chart.yaml charts/scheduler/values.yaml charts/scheduler/templates/*
	helm package charts/scheduler --version $(CHART_VERSION)
	mv nova-scheduler-$(CHART_VERSION).tgz $@

nova-scheduler: ## Build nova-scheduler bin
nova-scheduler: $(PKG_SRC) cmd/nova pkg/nova/ctl/nova-agent.tgz pkg/nova/ctl/nova-scheduler.tgz
	$(GO_BUILD_ENV) $(GOCMD) build $(NOVA_LDFLAGS) -o $@ ./cmd/nova/scheduler

nova-jit-helper: ## Build nova-jit-helper bin
nova-jit-helper: $(PKG_SRC) cmd/host-execute
	@echo "Building $(NOVA_JIT_HELPER_BIN_NAME)"
	$(GO_BUILD_ENV) $(GOCMD) build $(NOVA_LDFLAGS) -o $(NOVA_JIT_HELPER_BIN_NAME) ./cmd/host-execute

nova-agent: ## Build nova-agent bin
nova-agent: $(PKG_SRC) cmd/nova pkg/nova/ctl/nova-agent.tgz pkg/nova/ctl/nova-scheduler.tgz
	$(GO_BUILD_ENV) $(GOCMD) build $(NOVA_LDFLAGS) -o $@ ./cmd/nova/agent

novactl: ## Build novactl bin
novactl: $(PKG_SRC) cmd/nova pkg/nova/ctl/nova-agent.tgz pkg/nova/ctl/nova-scheduler.tgz
	# Force regenerate the nova-agent chart
	-rm -f pkg/nova/ctl/nova-agent.tgz
	$(MAKE) pkg/nova/ctl/nova-agent.tgz
	-rm -f pkg/nova/ctl/nova-scheduler.tgz
	$(MAKE) pkg/nova/ctl/nova-scheduler.tgz
	@echo "Building $(NOVA_CLI_BIN_NAME)"
	$(GO_BUILD_ENV) $(GOCMD) build $(NOVA_CTL_LDFLAGS) -o $(NOVA_CLI_BIN_NAME) ./cmd/nova/cli

novactl-docs:  ## Re-generate novactl docs, which are stored in docs/KubectlNovaReference. Use it with NOVA_VERSION=vX.Y.Z to generate help text with correct default for version tags.
novactl-docs: novactl
novactl-docs:
	NOVACTL_DOCS_AUTOGENERATE=true ./$(NOVA_CLI_BIN_NAME) --help
	@echo "novactl docs updated"

codegen: ## Generate files
	env GO=$(GOCMD) bash -ex ./scripts/update-codegen.sh
	env GO=$(GOCMD) bash -ex ./scripts/update-crdgen.sh

clean: ## Clean build files
	-rm -f ./nova-agent ./nova-scheduler ./novactl*
	-rm -f ./nova-jit-helper-*
	-rm -f charts/agent/Chart.yaml charts/scheduler/Chart.yaml
	-rm -f pkg/nova/ctl/nova-agent.tgz pkg/nova/ctl/nova-scheduler.tgz
	-rm -f nova-agent-*.tgz nova-scheduler-*.tgz

##@ Test

test: pkg/nova/ctl/nova-agent.tgz pkg/nova/ctl/nova-scheduler.tgz
	KUBE_FEATURE_WatchListClient=false GOTOOLCHAIN=go$(GO_VERSION)+auto $(GOCMD) test -p 4 -v -cover ./...

test-asan: pkg/nova/ctl/nova-agent.tgz pkg/nova/ctl/nova-scheduler.tgz
	KUBE_FEATURE_WatchListClient=false GOTOOLCHAIN=go$(GO_VERSION)+auto $(GOCMD) test -p 4 -v -cover -asan ./...

test-race: pkg/nova/ctl/nova-agent.tgz pkg/nova/ctl/nova-scheduler.tgz
	KUBE_FEATURE_WatchListClient=false GOTOOLCHAIN=go$(GO_VERSION)+auto $(GOCMD) test -p 4 -v -cover -race -timeout=60s ./...

bench-regression: pkg/nova/ctl/nova-agent.tgz pkg/nova/ctl/nova-scheduler.tgz ## Run benchmarks with allocation reporting (-benchmem)
	KUBE_FEATURE_WatchListClient=false KLOG_LEVEL=0 GOTOOLCHAIN=go$(GO_VERSION)+auto $(GOCMD) test -run=^$$ -bench=. -benchmem -count=6 ./pkg/nova/... 2>/dev/null | tee bench.txt

##@ Envtest

ENVTEST_VERSION ?= latest
ENVTEST_ASSETS_DIR ?= $(HOME)/.cache/envtest

.PHONY: setup-envtest
setup-envtest: ## Install setup-envtest tool (binaries downloaded on first use by test targets)
	$(GOCMD) install sigs.k8s.io/controller-runtime/tools/setup-envtest@$(ENVTEST_VERSION)

.PHONY: test-envtest
test-envtest: ## Run envtest integration tests (Tier 1: logic tests)
	@eval $$(setup-envtest use $(ENVTEST_K8S_VERSION) -p env --bin-dir $(ENVTEST_ASSETS_DIR)) && \
	GOTOOLCHAIN=go$(GO_VERSION)+auto $(GOCMD) test -tags envtest -v -count=1 -timeout=300s -run '^TestEnvtest_' ./pkg/nova

.PHONY: test-envtest-pprof
test-envtest-pprof: ## Run envtest benchmarks with pprof (Tier 2: profiling)
	@mkdir -p test-results && \
	eval $$(setup-envtest use $(ENVTEST_K8S_VERSION) -p env --bin-dir $(ENVTEST_ASSETS_DIR)) && \
	GOTOOLCHAIN=go$(GO_VERSION)+auto $(GOCMD) test -tags envtest -run='^$$' -bench='^BenchmarkEnvtest_' -benchmem \
		-cpuprofile test-results/envtest-cpu.prof \
		-memprofile test-results/envtest-mem.prof \
		-timeout=600s ./pkg/nova
	@echo "\nProfiles written to test-results/envtest-cpu.prof and test-results/envtest-mem.prof"
	@echo "Analyze with: go tool pprof test-results/envtest-cpu.prof"

##@ Kubernetes versions

.PHONY: sync-k8s-versions
sync-k8s-versions: ## Propagate k8s-versions.env into chart values, Dockerfile and try-nova scripts
	./scripts/sync-k8s-versions.sh

.PHONY: check-k8s-versions
check-k8s-versions: ## Fail if files are out of sync with k8s-versions.env
	./scripts/sync-k8s-versions.sh --check

format:
	goimports -w $$(find . -type f -name '*.go' -not -path "./vendor/*" -not -path "./.git/*" -not -name "*_data.go")

lint: pkg/nova/ctl/nova-agent.tgz pkg/nova/ctl/nova-scheduler.tgz
	$(GOCMD) vet ./...
	golangci-lint run ./...

check: ## Run format, lint and tests
check: format check-k8s-versions lint test

.PHONY: scan-secrets
scan-secrets: ## Scan repo files for secrets with gitleaks (needs Docker; same image and config as CI)
	./scripts/scan-secrets.sh

.PHONY: check-licenses
check-licenses: ## Check dependency licenses are allowed and NOTICE is up to date (same as CI)
check-licenses: pkg/nova/ctl/nova-agent.tgz pkg/nova/ctl/nova-scheduler.tgz
	./scripts/check-licenses.sh

build-tractor:
	find . -name '*.go' | entr $(GOCMD) build ./...

test-tractor:
	find . -name '*.go' | entr $(GOCMD) test -v ./...

kubescore: kubescore-scheduler kubescore-agent

kubescore-scheduler:
	helm template charts/scheduler \
		--set scheduler.image.repository=nova-scheduler-dev \
		--set scheduler.image.tag=dev-no-jit \
		--set imagePullSecret.create=false | \
	kube-score score \
		--color auto \
		-vv \
		--exit-one-on-warning \
		-

kubescore-agent:
	helm template charts/agent \
		--set controlPlaneKubeconfig.kubeconfig=1234 \
		--set clusterName=foobar | \
	kube-score score \
		--color auto \
		-vv \
		--exit-one-on-warning \
		-

charts/scheduler/Chart.yaml: charts/scheduler/Chart.yaml.template charts/scheduler/values.yaml
	env NOVA_VERSION=$(CHART_VERSION) $(ENVSUBST) < charts/scheduler/Chart.yaml.template > $@
	helm lint \
    	charts/scheduler

charts/agent/Chart.yaml: charts/agent/Chart.yaml.template charts/agent/values.yaml
	env NOVA_VERSION=$(CHART_VERSION) $(ENVSUBST) < charts/agent/Chart.yaml.template > $@
	helm lint \
    	--set clusterName=test \
    	--set controlPlaneKubeconfig.create=false \
    	charts/agent

##@ Docker build

ifeq ($CI, true)
    $(info Setting up Docker cache)
    DOCKER_NOVA_CACHE_ARGS=--cache-from=type=gha --cache-to=type=gha
else
    DOCKER_NOVA_CACHE_ARGS=
endif

image-nova-agent: # Build nova-agent docker image
image-nova-agent: Dockerfile.nova-agent
ifeq ($(NOVA_REMOTE_DOCKER_CACHE_ENABLED),0)
	docker build \
		--build-arg MAKE_TARGET=nova-agent \
		$(NOVA_VERSION_BUILD_ARGS) \
		-f Dockerfile.nova-agent \
		-t $(NOVA_AGENT_REPO):$(NOVA_IMAGE_TAG) .
else
	$(DOCKER) build \
		$(DOCKER_BUILD_EXTRA_ARGS) \
		--build-arg MAKE_TARGET=nova-agent \
		$(NOVA_VERSION_BUILD_ARGS) \
		$(DOCKER_LOAD) \
		$(DOCKER_NOVA_CACHE_ARGS) \
		-f Dockerfile.nova-agent \
		-t $(NOVA_AGENT_REPO):$(NOVA_IMAGE_TAG) .
endif

image-nova-scheduler: # Build nova-scheduler docker image
image-nova-scheduler: Dockerfile.nova-scheduler
ifeq ($(NOVA_REMOTE_DOCKER_CACHE_ENABLED),0)
	docker build \
		-f Dockerfile.nova-scheduler \
		--build-arg NOVA_JIT_HELPERS=enabled \
		$(NOVA_VERSION_BUILD_ARGS) \
		-t $(NOVA_SCHEDULER_REPO):$(NOVA_IMAGE_TAG) .
else
	$(DOCKER) build \
		$(DOCKER_BUILD_EXTRA_ARGS) \
		$(DOCKER_LOAD) \
		$(DOCKER_NOVA_CACHE_ARGS) \
		-f Dockerfile.nova-scheduler \
		--build-arg NOVA_JIT_HELPERS=enabled \
		$(NOVA_VERSION_BUILD_ARGS) \
		-t $(NOVA_SCHEDULER_REPO):$(NOVA_IMAGE_TAG) .
endif

image-nova-scheduler-no-jit: # Build nova-scheduler docker no-jit image
image-nova-scheduler-no-jit: Dockerfile.nova-scheduler
ifeq ($(NOVA_REMOTE_DOCKER_CACHE_ENABLED),0)
	docker build \
		-f Dockerfile.nova-scheduler \
		--build-arg NOVA_JIT_HELPERS=disabled \
		$(NOVA_VERSION_BUILD_ARGS) \
		-t $(NOVA_SCHEDULER_REPO):$(NOVA_IMAGE_TAG)-no-jit .
else
	$(DOCKER) build \
		$(DOCKER_BUILD_EXTRA_ARGS) \
		$(DOCKER_LOAD) \
		$(DOCKER_NOVA_CACHE_ARGS) \
		--build-arg NOVA_JIT_HELPERS=disabled \
		$(NOVA_VERSION_BUILD_ARGS) \
		-f Dockerfile.nova-scheduler \
		-t $(NOVA_SCHEDULER_REPO):$(NOVA_IMAGE_TAG)-no-jit .
endif

nova-images: ## Build nova images
nova-images: image-nova-agent image-nova-scheduler

scan-nova-images: ## Build nova images and scan them for vulnerabilities (needs grype and jq)
scan-nova-images: nova-images
	./scripts/scan-image.sh $(NOVA_AGENT_REPO):$(NOVA_IMAGE_TAG)
	./scripts/scan-image.sh $(NOVA_SCHEDULER_REPO):$(NOVA_IMAGE_TAG)

##@ Docker push

push-image-nova-agent:
	$(DOCKER) push $(NOVA_AGENT_REPO):$(NOVA_IMAGE_TAG)

push-image-nova-scheduler:
	$(DOCKER) push $(NOVA_SCHEDULER_REPO):$(NOVA_IMAGE_TAG)

push-nova-images: ## Push nova images to registry
push-nova-images: push-image-nova-agent push-image-nova-scheduler

##@ Docker release

release-nova-images: ## Release nova images
	$(DOCKER) tag $(NOVA_SCHEDULER_REPO):$(NOVA_IMAGE_TAG) $(NOVA_SCHEDULER_RELEASE_REPO):$(NOVA_IMAGE_TAG)
	$(DOCKER) tag $(NOVA_AGENT_REPO):$(NOVA_IMAGE_TAG) $(NOVA_AGENT_RELEASE_REPO):$(NOVA_IMAGE_TAG)
	$(DOCKER) push $(NOVA_SCHEDULER_RELEASE_REPO):$(NOVA_IMAGE_TAG)
	$(DOCKER) push $(NOVA_AGENT_RELEASE_REPO):$(NOVA_IMAGE_TAG)

##@ Install

export NOVA_VERSION GOOS GOARCH NOVA_CLI_BIN_NAME NOVA_JIT_HELPER_BIN_NAME
export NOVA_AGENT_RELEASE_REPO NOVA_SCHEDULER_RELEASE_REPO NOVA_IMAGE_REGISTRY_HOST
export NOVA_DOCKER_USERNAME NOVA_DOCKER_PASSWORD

package-nova: ## Package nova artifact
package-nova: novactl nova-jit-helper charts/agent/Chart.yaml charts/scheduler/Chart.yaml
	./scripts/package-nova.sh

nova-agent-manifest: novactl
	./$(NOVA_CLI_BIN_NAME) create agent --dry-run workload-cluster-1 > nova-agent.yaml

get-nova-image-tag: ## Get the current NOVA_IMAGE_TAG value
get-nova-image-tag:
	@echo $(NOVA_IMAGE_TAG)

# Print one variable, e.g. `make -s --no-print-directory print-NOVA_AGENT_REPO`.
# Scripts and workflows use it so image names have a single source.
print-%:
	@echo '$($*)'

.PHONY: all test test-race bench-regression lint check format build-tractor test-tractor clean nova-images push-nova-images
