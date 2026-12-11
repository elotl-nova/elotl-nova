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

# Runs profiling/run_load_plain.sh against a local Kind Nova install while
# capturing pprof (pprof_monitor.sh) — deterministic release-perf comparisons,
# independent of the (parallel, shuffled) e2e suite.
#
# Prerequisites: a local Kind Nova install (kind-cp/kind-workload-1 contexts
# — e.g. ./systest/nova/setup_e2e_test_novactl.sh), novactl on PATH.
#
# Nova's apiserver LB IP isn't reachable from a Docker Desktop for Mac host
# (fine on Linux CI). So this script never talks to it directly — it
# port-forwards through kind-cp's own apiserver and points a scoped
# kubeconfig at localhost instead. Works on any host either way.
#
# Usage: ./profiling/run_pprof_load_kind.sh [iterations] [replicas]
# Env (defaults tuned against one local 50x2 run, ~5min total — retune for
# very different scale by watching monitor.log's check count vs MAX_CHECKS):
#   THROTTLE_SEC        load-script create pacing (default 0.2s)
#   CHECK_INTERVAL_SEC  seconds between pprof checks (default 20)
#   MAX_CHECKS          pprof checks to attempt (default 20)
#   OUTPUT_DIR          capture dir (default profiling/pprof_local_<ts>)
#   SCHEDULER_CONTEXT   Nova control-plane context (default kind-cp)
#   NOVA_NS             Nova control-plane namespace (default elotl)
#   NOVA_API_LOCAL_PORT local port for the apiserver port-forward (default 18443)
#   AGENT_CONTEXT       workload-cluster context (default kind-workload-1)
#   PREFLIGHT_TIMEOUT   seconds to retry the pprof-reachability check (default 30)
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"

ITERATIONS="${1:-50}"
REPLICAS="${2:-2}"
CHECK_INTERVAL_SEC="${CHECK_INTERVAL_SEC:-20}"
MAX_CHECKS="${MAX_CHECKS:-20}"
OUTPUT_DIR="${OUTPUT_DIR:-${REPO_ROOT}/profiling/pprof_local_$(date +%Y%m%d_%H%M%S)}"
SCHEDULER_CONTEXT="${SCHEDULER_CONTEXT:-kind-cp}"
NOVA_NS="${NOVA_NS:-elotl}"
NOVA_API_LOCAL_PORT="${NOVA_API_LOCAL_PORT:-18443}"
AGENT_CONTEXT="${AGENT_CONTEXT:-kind-workload-1}"

log() { echo "[pprof-load] $*"; }

NOVACTL="$(command -v novactl || command -v kubectl-nova || true)"
if [ -z "$NOVACTL" ]; then
    echo "novactl/kubectl-nova not found on PATH (needed to fetch the Nova API kubeconfig)." >&2
    exit 1
fi

kubectl config get-contexts "$SCHEDULER_CONTEXT" >/dev/null 2>&1 || {
    echo "kubectl context '${SCHEDULER_CONTEXT}' not found. Set up a local Kind Nova install first:" >&2
    echo "  ./systest/nova/setup_e2e_test_novactl.sh" >&2
    exit 1
}

LOAD_CMD="${REPO_ROOT}/profiling/run_load_plain.sh"

mkdir -p "$OUTPUT_DIR"
log "Capture dir: $OUTPUT_DIR"
log "Load: ${ITERATIONS} iterations x ${REPLICAS} replicas, throttle=${THROTTLE_SEC:-0.2}s"
log "Monitor: check every ${CHECK_INTERVAL_SEC}s, up to ${MAX_CHECKS} checks"

# --- Nova API access: port-forward + scoped kubeconfig (see header comment) ---
NOVA_PF_PID=""
MON_PID=""
cleanup() {
    if [ -n "$MON_PID" ] && kill -0 "$MON_PID" 2>/dev/null; then
        log "Stopping pprof monitor (pid $MON_PID)..."
        kill "$MON_PID" 2>/dev/null || true
        wait "$MON_PID" 2>/dev/null || true
    fi
    if [ -n "$NOVA_PF_PID" ] && kill -0 "$NOVA_PF_PID" 2>/dev/null; then
        log "Stopping Nova apiserver port-forward (pid $NOVA_PF_PID)..."
        kill "$NOVA_PF_PID" 2>/dev/null || true
        wait "$NOVA_PF_PID" 2>/dev/null || true
    fi
}
trap cleanup EXIT

log "Port-forwarding Nova apiserver (${SCHEDULER_CONTEXT}/${NOVA_NS}) to 127.0.0.1:${NOVA_API_LOCAL_PORT}..."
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
# Rewrite the discovered LB-IP server address to the local port-forward.
sed -i.bak "s#server: \".*\"#server: \"https://127.0.0.1:${NOVA_API_LOCAL_PORT}\"#" "$NOVA_KUBECONFIG"
rm -f "${NOVA_KUBECONFIG}.bak"
log "Nova API kubeconfig ready: ${NOVA_KUBECONFIG} (current-context: nova)"

# --- Preflight: pprof actually enabled on agent/scheduler? ---
# A fresh cluster may have no pprof listener at all — catch that now instead
# of burning the whole $MAX_CHECKS window on empty checks. Retries for up to
# PREFLIGHT_TIMEOUT since a slow/loaded runner can take longer than one shot.
preflight_pprof() {
    local context="$1" deployment="$2" port="$3" local_port deadline pf_pid ok
    local_port=$((port + 10000))
    start_pf() {
        kubectl --context="$context" -n "$NOVA_NS" port-forward "deployment/${deployment}" "${local_port}:${port}" \
            >/dev/null 2>&1 &
        pf_pid=$!
    }
    start_pf
    ok=1
    deadline=$(( $(date +%s) + "${PREFLIGHT_TIMEOUT:-30}" ))
    while [ "$(date +%s)" -lt "$deadline" ]; do
        # The target pod may not have been Ready yet when port-forward was
        # started, in which case kubectl exits immediately rather than
        # retrying itself — re-create it rather than polling a dead tunnel
        # for the rest of the budget.
        kill -0 "$pf_pid" 2>/dev/null || start_pf
        if curl -sf --max-time 3 "http://127.0.0.1:${local_port}/debug/pprof/" -o /dev/null; then
            ok=0
            break
        fi
        sleep 1
    done
    kill "$pf_pid" 2>/dev/null || true
    wait "$pf_pid" 2>/dev/null || true
    return "$ok"
}

if ! preflight_pprof "$SCHEDULER_CONTEXT" nova-scheduler 6060; then
    cat >&2 <<EOF
pprof not enabled on nova-scheduler (${SCHEDULER_CONTEXT}). Fix:
  kubectl --context=${SCHEDULER_CONTEXT} -n ${NOVA_NS} set env deployment/nova-scheduler NOVA_PPROF_ADDR=0.0.0.0:6060
  kubectl --context=${SCHEDULER_CONTEXT} -n ${NOVA_NS} rollout status deployment/nova-scheduler
(or bake NOVA_SCHEDULER_PPROF_ADDR=0.0.0.0:6060 into the install step for a durable fix)
EOF
    exit 1
fi
if ! preflight_pprof "$AGENT_CONTEXT" nova-agent 6061; then
    cat >&2 <<EOF
pprof not enabled on nova-agent (${AGENT_CONTEXT}). Fix:
  kubectl --context=${AGENT_CONTEXT} -n ${NOVA_NS} set env deployment/nova-agent NOVA_PPROF_ADDR=0.0.0.0:6061
  kubectl --context=${AGENT_CONTEXT} -n ${NOVA_NS} rollout status deployment/nova-agent
(or bake NOVA_AGENT_PPROF_ADDR=0.0.0.0:6061 into the install step for a durable fix)
EOF
    exit 1
fi
log "Preflight OK: pprof reachable on both scheduler and agent."

# Exact snapshots at load start, peak and end; the compare uses only these
# (periodic monitor checks land at a different load phase each run).
# shellcheck source=profiling/pprof_common.sh
source "${REPO_ROOT}/profiling/pprof_common.sh"
snapshot_all() { # tag
    snapshot_role scheduler "$SCHEDULER_CONTEXT" nova-scheduler scheduler 6060 "$1"
    snapshot_role agent "$AGENT_CONTEXT" nova-agent nova-agent 6061 "$1"
}
# run_load_plain.sh runs PEAK_HOOK while all load objects exist.
export -f log container_cpu_usec snapshot_role snapshot_all
export NOVA_NS OUTPUT_DIR SCHEDULER_CONTEXT AGENT_CONTEXT
PEAK_HOOK="KUBECONFIG='${KUBECONFIG:-}' snapshot_all loadpeak"

# --- pprof monitor ---
# Same var names as pprof_monitor.sh, so this just passes through what was
# already validated above.
CHECK_INTERVAL_SEC="$CHECK_INTERVAL_SEC" \
    SCHEDULER_CONTEXT="$SCHEDULER_CONTEXT" \
    AGENT_CONTEXT="$AGENT_CONTEXT" \
    "${REPO_ROOT}/profiling/pprof_monitor.sh" "$OUTPUT_DIR" 6061 6060 "$MAX_CHECKS" \
    > "${OUTPUT_DIR}/monitor.log" 2>&1 &
MON_PID=$!
log "Monitor started (pid $MON_PID), logging to ${OUTPUT_DIR}/monitor.log"

# Give the monitor a moment to establish its own port-forwards before load starts.
sleep 5

snapshot_all loadstart
LOAD_START_EPOCH=$(date +%s)

log "Starting load..."
if ! KUBECONFIG="$NOVA_KUBECONFIG" PEAK_HOOK="$PEAK_HOOK" "$LOAD_CMD" "$ITERATIONS" "$REPLICAS"; then
    log "Load FAILED (see output above). Not running post-load settle."
    exit 1
fi
log "Load finished."

# Cleanup deletes namespaces with --wait=false; wait for the cascade so the
# end snapshot always includes it.
load_ns_left() { # kubectl args... -> remaining load namespaces, "?" if unreadable
    local out
    out=$(kubectl "$@" get ns --no-headers -o custom-columns=:metadata.name 2>/dev/null) || { echo "?"; return; }
    grep -c "^${NS_PREFIX:-nova-load}-" <<< "$out" || true
}
deadline=$(( $(date +%s) + ${QUIESCE_TIMEOUT:-300} ))
until [ "$(load_ns_left --kubeconfig "$NOVA_KUBECONFIG")" = 0 ] && [ "$(load_ns_left --context "$AGENT_CONTEXT")" = 0 ]; do
    [ "$(date +%s)" -ge "$deadline" ] && { log "WARNING: load namespaces still deleting; snapshotting anyway."; break; }
    sleep 5
done
LOAD_END_EPOCH=$(date +%s)
log "Load namespaces drained."

# Keep monitoring a bit past load completion to capture GC settle / steady
# idle state — useful signal, cheap to grab since the monitor is backgrounded.
SETTLE_SEC="${SETTLE_SEC:-30}"
log "Load done; monitoring ${SETTLE_SEC}s more for post-load settle, then stopping."
sleep "$SETTLE_SEC"

snapshot_all loadend
printf 'start_epoch=%s\nend_epoch=%s\n' "$LOAD_START_EPOCH" "$LOAD_END_EPOCH" > "${OUTPUT_DIR}/load_window.txt"

log "Done. Capture: $OUTPUT_DIR"
log "Compare against a baseline dir with:"
log "  ./profiling/compare_pprof_runs.sh <baseline_dir> ${OUTPUT_DIR} <baseline_label> <this_label>"
