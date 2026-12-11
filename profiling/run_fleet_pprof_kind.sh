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

# Fleet-scale pprof capture: grows the number of Nova-connected vClusters
# (scaletest/'s registration path) inside a Kind workload cluster and measures
# nova-scheduler at each fleet size, with no workload objects.
#
# Usage: ./profiling/run_fleet_pprof_kind.sh <total_vclusters> [batch_size]
# Needs a pprof-enabled Kind Nova install, vcluster and novactl on PATH, and
# KUBECONFIG covering the control-plane and workload contexts.
# Env:
#   SCHEDULER_CONTEXT  default kind-cp
#   W_CONTEXT          cluster hosting the vClusters (default kind-workload-1)
#   AGENT_IMAGE_TAG    nova-agent image tag for the vClusters (default dev)
#   OUTPUT_DIR         default profiling/pprof_fleet_<ts>
#   IDLE_WINDOW_SEC    idle window per checkpoint (default 180; a multiple of
#                      the agents' 30s full reconcile, 60s gave ±50% noise)
#   READY_TIMEOUT      max wait for a batch to become Ready (default 300)
#
# Per checkpoint N (Ready vClusters): scheduler snapshots settled-N-{a,b}, an
# idle window apart (see pprof_common.sh), and window_settled-N.txt.
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
TOTAL="${1:?usage: $0 <total_vclusters> [batch_size]}"
BATCH="${2:-2}"
SCHEDULER_CONTEXT="${SCHEDULER_CONTEXT:-kind-cp}"
W_CONTEXT="${W_CONTEXT:-kind-workload-1}"
NOVA_NS="${NOVA_NS:-elotl}"
AGENT_IMAGE_TAG="${AGENT_IMAGE_TAG:-dev}"
OUTPUT_DIR="${OUTPUT_DIR:-${REPO_ROOT}/profiling/pprof_fleet_$(date +%Y%m%d_%H%M%S)}"
IDLE_WINDOW_SEC="${IDLE_WINDOW_SEC:-180}"
READY_TIMEOUT="${READY_TIMEOUT:-300}"
NOVA_API_LOCAL_PORT="${NOVA_API_LOCAL_PORT:-18443}"

log() { echo "[fleet-pprof] $*"; }

command -v vcluster >/dev/null || { echo "vcluster CLI not found on PATH." >&2; exit 1; }
NOVACTL="$(command -v novactl || command -v kubectl-nova || true)"
[ -n "$NOVACTL" ] || { echo "novactl/kubectl-nova not found on PATH." >&2; exit 1; }
mkdir -p "$OUTPUT_DIR"

# create_vcluster wants a kubeconfig file for the workload cluster.
W_KUBECONFIG="${OUTPUT_DIR}/workload-kubeconfig.yaml"
kubectl config view --minify --flatten --context="$W_CONTEXT" > "$W_KUBECONFIG"

NOVA_PF_PID=""
cleanup() {
    [ -n "$NOVA_PF_PID" ] && kill "$NOVA_PF_PID" 2>/dev/null || true
    kubectl --context="$W_CONTEXT" get ns -o name 2>/dev/null | grep -E '^namespace/vc-[0-9]+$' \
        | xargs -r kubectl --context="$W_CONTEXT" delete --wait=false >/dev/null 2>&1 || true
    rm -f "${REPO_ROOT}"/kubeconfig-vcluster-*
}
trap cleanup EXIT

# Reach Nova's API through a port-forward (its LB IP isn't reachable on macOS).
kubectl --context="$SCHEDULER_CONTEXT" -n "$NOVA_NS" port-forward svc/apiserver \
    "${NOVA_API_LOCAL_PORT}:443" > "${OUTPUT_DIR}/nova-apiserver-portforward.log" 2>&1 &
NOVA_PF_PID=$!
deadline=$(( $(date +%s) + 30 ))
until curl -sk --max-time 2 "https://127.0.0.1:${NOVA_API_LOCAL_PORT}/" >/dev/null 2>&1; do
    if [ "$(date +%s)" -ge "$deadline" ]; then
        echo "Nova apiserver port-forward never became reachable (see ${OUTPUT_DIR}/nova-apiserver-portforward.log)" >&2
        exit 1
    fi
    sleep 1
done
NOVA_KUBECONFIG="${OUTPUT_DIR}/nova-kubeconfig.yaml"
"$NOVACTL" get kubeconfig --context="$SCHEDULER_CONTEXT" -n "$NOVA_NS" > "$NOVA_KUBECONFIG"
sed -i.bak "s#server: \".*\"#server: \"https://127.0.0.1:${NOVA_API_LOCAL_PORT}\"#" "$NOVA_KUBECONFIG"
rm -f "${NOVA_KUBECONFIG}.bak"

# shellcheck source=scaletest/vcluster_common.sh
source "${REPO_ROOT}/scaletest/vcluster_common.sh"
# shellcheck source=profiling/pprof_common.sh
source "${REPO_ROOT}/profiling/pprof_common.sh"
export AGENT_IMAGE_PULL_POLICY=IfNotPresent  # images are only kind-loaded

ready_vclusters() { # -> vcluster-* Nova clusters with Ready=True
    KUBECONFIG="$NOVA_KUBECONFIG" kubectl get clusters.cluster.elotl.co -o \
        jsonpath='{range .items[*]}{.metadata.name}{" "}{.status.conditions[?(@.type=="Ready")].status}{"\n"}{end}' \
        2>/dev/null | awk '$1 ~ /^vcluster-/ && $2 == "True"' | wc -l | tr -d ' '
}

# Wait for Ready instead of a fixed sleep, so every run measures the same state.
wait_ready() { # expected
    local deadline=$(( $(date +%s) + READY_TIMEOUT ))
    # -ge: a vCluster whose create_vcluster "failed" can still register.
    until [ "$(ready_vclusters)" -ge "$1" ]; do
        [ "$(date +%s)" -ge "$deadline" ] && { log "WARNING: not all $1 vClusters Ready; measuring anyway."; break; }
        sleep 5
    done
    sleep 15
}

# Snapshots an idle window apart: deltas are the steady-state cost of this
# fleet size, independent of process age or earlier work.
measure_checkpoint() {
    local label a b
    label="settled-$(ready_vclusters)"
    # Ready count didn't advance (failed batch or kubectl hiccup): keep the earlier point.
    [ -f "${OUTPUT_DIR}/window_${label}.txt" ] && { log "WARNING: ${label} already measured; skipping."; return; }
    log "Measuring ${label} (${IDLE_WINDOW_SEC}s idle window)..."
    snapshot_role scheduler "$SCHEDULER_CONTEXT" nova-scheduler scheduler 6060 "${label}-a"
    a=$(date +%s)
    sleep "$IDLE_WINDOW_SEC"
    snapshot_role scheduler "$SCHEDULER_CONTEXT" nova-scheduler scheduler 6060 "${label}-b"
    b=$(date +%s)
    printf 'a_epoch=%s\nb_epoch=%s\n' "$a" "$b" > "${OUTPUT_DIR}/window_${label}.txt"
    [ -f "${OUTPUT_DIR}/scheduler_heap_${label}-b.txt" ] \
        || { log "No scheduler pprof; install Nova with NOVA_SCHEDULER_PPROF_ADDR=0.0.0.0:6060."; exit 1; }
}

wait_ready 0
measure_checkpoint
created=0 failed=0
while [ "$created" -lt "$TOTAL" ]; do
    for ((i = created + 1; i <= created + BATCH && i <= TOTAL; i++)); do
        create_vcluster "$i" "$REPO_ROOT" "$W_KUBECONFIG" "$NOVA_KUBECONFIG" "$AGENT_IMAGE_TAG" \
            || { log "WARNING: vcluster-${i} failed"; failed=$((failed + 1)); }
    done
    created=$(( created + BATCH < TOTAL ? created + BATCH : TOTAL ))
    wait_ready $((created - failed))
    measure_checkpoint
done
log "Done. Capture: ${OUTPUT_DIR}"
