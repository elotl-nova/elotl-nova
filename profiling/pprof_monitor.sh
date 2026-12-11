#!/bin/bash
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

set -euo pipefail

# Usage: ./pprof_monitor.sh [output_dir] [agent_port] [scheduler_port] [max_checks]
OUTPUT_DIR="${1:-/tmp/pprof_monitoring}"
AGENT_PORT="${2:-6061}"
SCHEDULER_PORT="${3:-6060}"
MAX_CHECKS="${4:-20}"
# Seconds between checks. CI leans on the 180s default (checks spread across
# the e2e run); local iteration wants this much shorter. Env-overridable.
CHECK_INTERVAL_SEC="${CHECK_INTERVAL_SEC:-180}"

# Port-forward cluster access. Default: kind contexts (local flow). The e2e's
# default config has no kind contexts, so set AGENT_/SCHEDULER_KUBECONFIG to each
# cluster's single-context file and clear the context.
AGENT_CONTEXT="${AGENT_CONTEXT:-kind-workload-1}"
SCHEDULER_CONTEXT="${SCHEDULER_CONTEXT:-kind-cp}"
AGENT_KUBECONFIG="${AGENT_KUBECONFIG:-}"
SCHEDULER_KUBECONFIG="${SCHEDULER_KUBECONFIG:-}"
NOVA_NS="${NOVA_NS:-elotl}"

# How long to wait for a pod to come back up after a restart (seconds)
# Per-check reconnect budget (pod restart mid-run). Env-overridable.
RECONNECT_TIMEOUT="${RECONNECT_TIMEOUT:-120}"
RECONNECT_INTERVAL=5
# Budget for nova to first appear. CI backgrounds the monitor before setup,
# which takes far longer than RECONNECT_TIMEOUT. Env-overridable.
STARTUP_TIMEOUT="${STARTUP_TIMEOUT:-$RECONNECT_TIMEOUT}"

AGENT_PF_PID=""
SCHEDULER_PF_PID=""

cleanup() {
    [ -n "$AGENT_PF_PID" ] && kill "$AGENT_PF_PID" 2>/dev/null || true
    [ -n "$SCHEDULER_PF_PID" ] && kill "$SCHEDULER_PF_PID" 2>/dev/null || true
}
trap cleanup EXIT

start_agent_pf() {
    [ -n "$AGENT_PF_PID" ] && kill "$AGENT_PF_PID" 2>/dev/null || true
    KUBECONFIG="${AGENT_KUBECONFIG:-${KUBECONFIG:-}}" \
        kubectl port-forward -n "$NOVA_NS" ${AGENT_CONTEXT:+--context "$AGENT_CONTEXT"} \
        deployment/nova-agent "${AGENT_PORT}:${AGENT_PORT}" \
        > /tmp/pf-agent.log 2>&1 &
    AGENT_PF_PID=$!
}

start_scheduler_pf() {
    [ -n "$SCHEDULER_PF_PID" ] && kill "$SCHEDULER_PF_PID" 2>/dev/null || true
    KUBECONFIG="${SCHEDULER_KUBECONFIG:-${KUBECONFIG:-}}" \
        kubectl port-forward -n "$NOVA_NS" ${SCHEDULER_CONTEXT:+--context "$SCHEDULER_CONTEXT"} \
        deployment/nova-scheduler "${SCHEDULER_PORT}:${SCHEDULER_PORT}" \
        > /tmp/pf-scheduler.log 2>&1 &
    SCHEDULER_PF_PID=$!
}

wait_for_endpoint() {
    local port="$1"
    local label="$2"
    local timeout="${3:-$RECONNECT_TIMEOUT}"
    local restart_fn="${4:-}"   # re-establish the port-forward each retry
    local deadline=$(( $(date +%s) + timeout ))
    while [ "$(date +%s)" -lt "$deadline" ]; do
        if curl -sf --max-time 3 "http://localhost:${port}/debug/pprof/" > /dev/null 2>&1; then
            return 0
        fi
        # The port-forward dies if the target deployment does not exist yet
        # (nova still installing). Recreate it so we reconnect once nova is up.
        [ -n "$restart_fn" ] && "$restart_fn"
        sleep "$RECONNECT_INTERVAL"
    done
    echo "  ⚠️  $label did not become reachable within ${timeout}s — skipping this check"
    return 1
}

fetch() {
    local url="$1"
    local out="$2"
    if ! curl -sS --max-time 30 "$url" -o "$out" 2>/dev/null || [ ! -s "$out" ]; then
        rm -f "$out"
        return 1
    fi
}

mkdir -p "$OUTPUT_DIR"
echo "Output directory: $OUTPUT_DIR"

# Initial port-forward setup
echo "Starting port-forwards..."
start_agent_pf
start_scheduler_pf
sleep 3

echo "Waiting for pprof endpoints (startup budget ${STARTUP_TIMEOUT}s; best-effort, no abort)..."
# NEVER abort. In CI the monitor is launched before nova exists, and the agent
# and scheduler come up staggered during setup. Give nova time to first appear,
# then let the per-check loop capture each role independently whenever it is up.
wait_for_endpoint "$AGENT_PORT" "agent" "$STARTUP_TIMEOUT" start_agent_pf \
    && echo "  ✅ agent reachable" || echo "  ⚠️  agent not up yet; loop will keep retrying"
wait_for_endpoint "$SCHEDULER_PORT" "scheduler" "$STARTUP_TIMEOUT" start_scheduler_pf \
    && echo "  ✅ scheduler reachable" || echo "  ⚠️  scheduler not up yet; loop will keep retrying"
echo ""

# Short per-role reachability budget used each check (the loop retries forever).
CHECK_REACH_TIMEOUT="${CHECK_REACH_TIMEOUT:-30}"

# Capture every profile type for one role at one check. Returns non-zero if the
# role's heap text (the load-bearing sample) could not be fetched.
capture_role() {
    local role="$1" port="$2" n="$3"
    local base="http://localhost:${port}/debug/pprof"
    if ! fetch "${base}/heap?debug=1" "$OUTPUT_DIR/${role}_heap_${n}.txt"; then
        echo "  ⚠️  ${role} heap text failed — skipping ${role} this check"
        return 1
    fi
    fetch "${base}/heap"      "$OUTPUT_DIR/${role}_heap_${n}.prof"      || true
    fetch "${base}/goroutine" "$OUTPUT_DIR/${role}_goroutine_${n}.prof" || true
    fetch "${base}/mutex"     "$OUTPUT_DIR/${role}_mutex_${n}.prof"     || true
    fetch "${base}/block"     "$OUTPUT_DIR/${role}_block_${n}.prof"     || true
    echo "  ${role} CPU profile (10s)..."
    fetch "${base}/profile?seconds=10" "$OUTPUT_DIR/${role}_cpu_${n}.prof" \
        || echo "  ⚠️  ${role} CPU profile failed (pod may have restarted mid-sample)"
    return 0
}

check_number=1

while [ "$check_number" -le "$MAX_CHECKS" ]; do
    echo "=== Check #$check_number at $(date) ==="
    captured=false
    # role : port : port-forward restart fn — captured independently so a role
    # that is down (still installing, or restarting) never blocks the other.
    for spec in "agent:$AGENT_PORT:start_agent_pf" "scheduler:$SCHEDULER_PORT:start_scheduler_pf"; do
        role="${spec%%:*}"; rest="${spec#*:}"; port="${rest%%:*}"; pf="${rest##*:}"
        if wait_for_endpoint "$port" "$role" "$CHECK_REACH_TIMEOUT" "$pf"; then
            capture_role "$role" "$port" "$check_number" && captured=true
        else
            echo "  ${role} not reachable this check — skipping ${role}"
        fi
    done
    [ "$captured" = true ] || echo "  (no roles captured this check)"
    echo ""

    if [ "$check_number" -lt "$MAX_CHECKS" ]; then
        echo "Waiting ${CHECK_INTERVAL_SEC}s until next check..."
        sleep "$CHECK_INTERVAL_SEC"
    fi

    ((check_number++))
done

echo ""
echo "✅ Monitoring complete. Results in $OUTPUT_DIR"
echo ""
echo "File listing:"
ls -lh "$OUTPUT_DIR" || true
