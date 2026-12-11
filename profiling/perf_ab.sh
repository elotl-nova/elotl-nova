#!/usr/bin/env bash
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

# A/B pprof comparison of two Nova refs on one set of Kind clusters.
# Builds both refs, then alternates their runs (A B, B A, ...) with a fresh
# install each, so host drift hits both sides equally. No stored baseline.
#
# Usage: ./profiling/perf_ab.sh <load|fleet> <base_ref> <candidate_ref> [runs_per_side]
# Env:
#   OUT_DIR                  default profiling/perf_ab_<test>_<ts>
#   LOAD_ITERATIONS          load namespaces (default 50)
#   LOAD_REPLICAS            replicas per Deployment (default 2)
#   FLEET_TOTAL              vClusters (default 8; 8 CPUs saturate above ~11)
#   FLEET_BATCH              vClusters per checkpoint (default 2)
#   DOCKER_BUILD_EXTRA_ARGS  e.g. --platform=linux/arm64 on Apple Silicon
#   KEEP_CLUSTERS=yes        keep the Kind clusters at the end
#   BASE_LABEL, CAND_LABEL   display names (default: the refs), e.g. when refs are SHAs
# Output: $OUT_DIR/{base,candidate}/run<i>/, report.md, verdict.txt, logs/
set -euo pipefail
(( BASH_VERSINFO[0] >= 4 )) || { echo "needs bash >= 4 (macOS: brew install bash)" >&2; exit 1; }

TEST="${1:?usage: $0 <load|fleet> <base_ref> <candidate_ref> [runs_per_side]}"
BASE_REF="${2:?usage: $0 <load|fleet> <base_ref> <candidate_ref> [runs_per_side]}"
CAND_REF="${3:?usage: $0 <load|fleet> <base_ref> <candidate_ref> [runs_per_side]}"
RUNS="${4:-2}"
BASE_LABEL="${BASE_LABEL:-$BASE_REF}"
CAND_LABEL="${CAND_LABEL:-$CAND_REF}"
case "$TEST" in load|fleet) ;; *) echo "test must be load or fleet" >&2; exit 2 ;; esac
[[ "$RUNS" =~ ^[1-9][0-9]*$ ]] || { echo "runs_per_side must be a positive integer" >&2; exit 2; }

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
# Nova image names come from the Makefile (NOVA_IMAGE_REGISTRY).
SCHEDULER_IMAGE_REPO="${SCHEDULER_IMAGE_REPO:-$(make -s --no-print-directory -C "${REPO_ROOT}" print-NOVA_SCHEDULER_REPO)}"
AGENT_IMAGE_REPO="${AGENT_IMAGE_REPO:-$(make -s --no-print-directory -C "${REPO_ROOT}" print-NOVA_AGENT_REPO)}"

# Never adopt (and later delete) someone else's clusters.
for c in cp workload-1 workload-2; do
    if kind get clusters 2>/dev/null | grep -qx "$c"; then
        echo "Kind cluster '$c' already exists; delete it first (./systest/nova/teardown_kind_cluster.sh)." >&2
        exit 1
    fi
done
OUT_DIR="${OUT_DIR:-${REPO_ROOT}/profiling/perf_ab_${TEST}_$(date +%Y%m%d_%H%M%S)}"
LOAD_ITERATIONS="${LOAD_ITERATIONS:-50}"
LOAD_REPLICAS="${LOAD_REPLICAS:-2}"
FLEET_TOTAL="${FLEET_TOTAL:-8}"
FLEET_BATCH="${FLEET_BATCH:-2}"
NOVA_NS=elotl
LOGS="${OUT_DIR}/logs"
WORK="$(mktemp -d)"
mkdir -p "$LOGS"

log() { echo "[perf-ab $(date +%H:%M:%S)] $*"; }

docker_ok() { # fail fast instead of hanging on a dead daemon
    local i
    for i in 1 2 3 4 5 6; do
        docker info >/dev/null 2>&1 && return 0
        sleep 10
    done
    log "Docker daemon not responding; aborting."
    return 1
}

cleanup() {
    for side in base candidate; do
        [ -d "${WORK}/${side}" ] && git -C "$REPO_ROOT" worktree remove --force "${WORK}/${side}" 2>/dev/null || true
    done
    rm -rf "${WORK:?}"
    if [ "${KEEP_CLUSTERS:-}" != yes ]; then
        log "Deleting Kind clusters (KEEP_CLUSTERS=yes to keep)..."
        (cd "$REPO_ROOT" && ./systest/nova/teardown_kind_cluster.sh) >>"${LOGS}/teardown.log" 2>&1 || true
    fi
}
trap cleanup EXIT

resolve() { # ref -> commit SHA (accepts branch, origin/<branch>, tag, SHA)
    git -C "$REPO_ROOT" rev-parse --verify --quiet "$1^{commit}" \
        || git -C "$REPO_ROOT" rev-parse --verify --quiet "origin/$1^{commit}" \
        || { echo "cannot resolve ref '$1'" >&2; exit 1; }
}

declare -A SHA TAG
SHA[base]="$(resolve "$BASE_REF")"
SHA[candidate]="$(resolve "$CAND_REF")"
for side in base candidate; do TAG[$side]="perf-${side}-${SHA[$side]:0:8}"; done
{
    echo "base=${BASE_LABEL} ${SHA[base]}"
    echo "candidate=${CAND_LABEL} ${SHA[candidate]}"
    echo "test=${TEST} runs_per_side=${RUNS}"
} > "${OUT_DIR}/refs.txt"
log "base=${BASE_LABEL} (${SHA[base]:0:8})  candidate=${CAND_LABEL} (${SHA[candidate]:0:8})  ${TEST} x${RUNS}/side"

# --- builds, then clusters (sequential: in parallel they overload Docker Desktop) ---
build_side() { # side
    local side="$1" wt="${WORK}/$1" bin
    git -C "$REPO_ROOT" worktree add --detach -f "$wt" "${SHA[$side]}" >/dev/null
    log "Building ${side} (${SHA[$side]:0:8}): novactl + images tagged ${TAG[$side]}..."
    (cd "$wt" && make novactl) >"${LOGS}/build-${side}-novactl.log" 2>&1
    bin="$(ls "$wt"/novactl-*-*-* | head -1)"
    mkdir -p "${WORK}/bin-${side}"
    ln -sf "$bin" "${WORK}/bin-${side}/kubectl-nova"
    ln -sf "$bin" "${WORK}/bin-${side}/novactl"
    (cd "$wt" && env NOVA_VERSION="${TAG[$side]}" BUILDKIT_PROGRESS=plain \
        make -j 2 image-nova-scheduler image-nova-agent) >"${LOGS}/build-${side}-images.log" 2>&1
}
build_side base
build_side candidate

log "Creating Kind clusters..."
# Explicit names: a sourced file otherwise sees this script's args.
(cd "$REPO_ROOT" && source try-nova-public-dir/scripts/setup_kind_cluster.sh.inc cp workload-1 workload-2) \
    >"${LOGS}/kind-setup.log" 2>&1 || { log "Kind cluster setup failed; see ${LOGS}/kind-setup.log"; exit 1; }
export KUBECONFIG="${REPO_ROOT}/kubeconfig-cp:${REPO_ROOT}/kubeconfig-workload-1:${REPO_ROOT}/kubeconfig-workload-2"
docker_ok || exit 1
# Wait per pid: a bare `wait` returns 0 even if a load failed, and a missing
# image only surfaces later as rollout timeouts.
load_pids=()
for side in base candidate; do
    kind load docker-image --name cp "${SCHEDULER_IMAGE_REPO}:${TAG[$side]}" >/dev/null & load_pids+=($!)
    kind load docker-image --name workload-1 "${AGENT_IMAGE_REPO}:${TAG[$side]}" >/dev/null & load_pids+=($!)
    kind load docker-image --name workload-2 "${AGENT_IMAGE_REPO}:${TAG[$side]}" >/dev/null & load_pids+=($!)
done
for pid in "${load_pids[@]}"; do
    wait "$pid" || { log "kind load docker-image failed; aborting."; exit 1; }
done

# --- per-run install / test / uninstall ---
install_side() { # side
    local side="$1"
    (cd "$REPO_ROOT" && env PATH="${WORK}/bin-${side}:$PATH" \
        IMAGE_TAG="${TAG[$side]}" IMAGE_PULL_POLICY=IfNotPresent \
        SCHEDULER_IMAGE_REPO="$SCHEDULER_IMAGE_REPO" AGENT_IMAGE_REPO="$AGENT_IMAGE_REPO" \
        NOVA_NAMESPACE="$NOVA_NS" NOVA_CONTROLPLANE_CONTEXT=nova \
        K8S_HOSTING_CLUSTER_CONTEXT=kind-cp K8S_HOSTING_CLUSTER=cp \
        K8S_CLUSTER_CONTEXT_1=kind-workload-1 K8S_CLUSTER_CONTEXT_2=kind-workload-2 \
        NOVA_WORKLOAD_CLUSTER_1=workload-1 NOVA_WORKLOAD_CLUSTER_2=workload-2 AGENT_NAME_PREFIX=kind- \
        NOVA_SCHEDULER_PPROF_ADDR=0.0.0.0:6060 NOVA_AGENT_PPROF_ADDR=0.0.0.0:6061 \
        bash try-nova-public-dir/scripts/setup_env_on_kind.sh) || return 1
    # `|| return 1`: callers use `if`, which disables set -e.
    kubectl --context kind-cp -n "$NOVA_NS" rollout status deployment/nova-scheduler --timeout=300s || return 1
    for ctx in kind-workload-1 kind-workload-2; do
        kubectl --context "$ctx" -n "$NOVA_NS" rollout status deployment/nova-agent --timeout=300s || return 1
    done
    sleep 60  # let startup churn settle
}

uninstall_side() { # side
    local side="$1" deadline
    (cd "$REPO_ROOT" && env PATH="${WORK}/bin-${side}:$PATH" ./systest/nova/uninstall_e2e_test_novactl.sh) || true
    # Uninstall leaves the namespace and its init secret; the next install's
    # apply of that secret then conflicts. Start from clean clusters.
    for ctx in kind-cp kind-workload-1 kind-workload-2; do
        kubectl --context "$ctx" delete ns "$NOVA_NS" --ignore-not-found --wait=true --timeout=300s \
            || log "WARNING: namespace ${NOVA_NS} still terminating on ${ctx}"
    done
    if [ "$TEST" = fleet ]; then  # vClusters are deleted with --wait=false
        deadline=$(( $(date +%s) + 600 ))
        while kubectl --context kind-workload-1 get ns -o name | grep -qE '^namespace/vc-[0-9]+$'; do
            [ "$(date +%s)" -ge "$deadline" ] && { log "WARNING: vc-* namespaces still terminating"; break; }
            sleep 5
        done
    fi
}

run_test() { # side run_dir
    local side="$1" dir="$2"
    if [ "$TEST" = load ]; then
        env PATH="${WORK}/bin-${side}:$PATH" OUTPUT_DIR="$dir" MAX_CHECKS=60 PREFLIGHT_TIMEOUT=60 \
            KUBECONFIG="${REPO_ROOT}/kubeconfig-cp:${REPO_ROOT}/kubeconfig-workload-1" \
            "${REPO_ROOT}/profiling/run_pprof_load_kind.sh" "$LOAD_ITERATIONS" "$LOAD_REPLICAS"
    else
        env PATH="${WORK}/bin-${side}:$PATH" OUTPUT_DIR="$dir" AGENT_IMAGE_TAG="${TAG[$side]}" \
            KUBECONFIG="${REPO_ROOT}/kubeconfig-cp:${REPO_ROOT}/kubeconfig-workload-1" \
            "${REPO_ROOT}/profiling/run_fleet_pprof_kind.sh" "$FLEET_TOTAL" "$FLEET_BATCH"
    fi
}

failures=0
for ((i = 1; i <= RUNS; i++)); do
    if (( i % 2 )); then order="base candidate"; else order="candidate base"; fi
    for side in $order; do
        docker_ok || exit 1
        dir="${OUT_DIR}/${side}/run${i}"
        log "Run ${i}/${RUNS}: ${side} -> ${dir}"
        if install_side "$side" >"${LOGS}/install-${side}-run${i}.log" 2>&1 \
            && run_test "$side" "$dir" >"${LOGS}/test-${side}-run${i}.log" 2>&1; then
            grep -hE 'drained|WARNING' "${LOGS}/test-${side}-run${i}.log" || true
        else
            log "Run ${i} ${side} FAILED (see ${LOGS}/*-${side}-run${i}.log); excluded from the comparison"
            rm -rf "$dir"
            failures=$((failures + 1))
        fi
        uninstall_side "$side" >"${LOGS}/uninstall-${side}-run${i}.log" 2>&1
    done
done

# --- compare ---
dirs() { { ls -d "${OUT_DIR}/$1"/run* 2>/dev/null || true; } | sort -V | paste -sd, -; }
BASE_DIRS="$(dirs base)"; CAND_DIRS="$(dirs candidate)"
if [ -z "$BASE_DIRS" ] || [ -z "$CAND_DIRS" ]; then
    log "No successful runs on one side; nothing to compare."
    echo "error" > "${OUT_DIR}/verdict.txt"
    exit 1
fi
VERDICT_FILE="${OUT_DIR}/verdict.txt" "${REPO_ROOT}/profiling/pprof_compare.py" "$TEST" \
    "$BASE_DIRS" "$CAND_DIRS" "${BASE_LABEL} (${SHA[base]:0:8})" "${CAND_LABEL} (${SHA[candidate]:0:8})" \
    > "${OUT_DIR}/report.md" || {
    log "Compare failed (e.g. no complete fleet checkpoint); see ${LOGS}/test-*.log"
    echo "error" > "${OUT_DIR}/verdict.txt"
    exit 1
}
if [ "$failures" -gt 0 ]; then
    printf '\n- **%s run(s) failed and were excluded** (see logs in the artifact).\n' "$failures" >> "${OUT_DIR}/report.md"
fi
log "Verdict: $(cat "${OUT_DIR}/verdict.txt")  Report: ${OUT_DIR}/report.md"
cat "${OUT_DIR}/report.md"
