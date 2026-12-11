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


set -euo pipefail
set -x

############################
# Scale Test Measurement Capture
#
# Automatically captures kubectl top pod metrics and namespace counts
# during scale test runs, matching the format of existing results.
#
# Usage:
#   ./measure_scale_test.sh capture <phase-label>   # One-shot capture
#   ./measure_scale_test.sh monitor [interval_sec]  # Periodic capture
#   ./measure_scale_test.sh init                     # Initialize results directory
#   ./measure_scale_test.sh summary [file]           # Parse results into CSV/table
############################

############################
# Defaults
############################

CLUSTER_NAME_PREFIX="scale"
OUTPUT_DIR=""

############################
# Parse global flags (before sub-command)
############################

while [[ $# -gt 0 ]]; do
  case $1 in
    -c) CLUSTER_NAME_PREFIX="$2"; shift 2 ;;
    -o) OUTPUT_DIR="$2"; shift 2 ;;
    *) break ;;
  esac
done

############################
# Derived values
############################

REPO_ROOT=$(git rev-parse --show-toplevel)
CP_NAME="${CLUSTER_NAME_PREFIX}-nova-cp"
W_NAME="${CLUSTER_NAME_PREFIX}-nova-workload"
CP_KUBECONFIG="${REPO_ROOT}/kubeconfig-${CP_NAME}"
W_KUBECONFIG="${REPO_ROOT}/kubeconfig-${W_NAME}"
TIMESTAMP=$(date +%Y%m%d-%H%M%S)

if [[ -z "$OUTPUT_DIR" ]]; then
  # No -o given. For capture/monitor/summary, reuse the most recent results dir
  # so manual snapshots append to the current run instead of spawning a new
  # directory each time. `init` always mints a fresh dir (setup relies on that).
  _existing=$(ls -td "${REPO_ROOT}/scaletest/results-incremental-"* 2>/dev/null | head -1 || true)
  if [[ -n "$_existing" && "${1:-}" != "init" ]]; then
    OUTPUT_DIR="$_existing"
  else
    OUTPUT_DIR="${REPO_ROOT}/scaletest/results-incremental-${TIMESTAMP}"
  fi
elif [[ "$OUTPUT_DIR" != /* ]]; then
  # Resolve relative paths against the repo root
  OUTPUT_DIR="${REPO_ROOT}/${OUTPUT_DIR}"
fi

# Derive output file paths from OUTPUT_DIR
RUN_ID=$(basename "$OUTPUT_DIR" | sed 's/results-incremental-//')
RESULTS_FILE="${OUTPUT_DIR}/control-plane-pods-${RUN_ID}.txt"
WORKLOAD_FILE="${OUTPUT_DIR}/workload-pods-${RUN_ID}.txt"

############################
# Functions
############################

log() {
  echo "[$(date '+%Y-%m-%d %H:%M:%S')] $*" >&2
}

# Find the nova kubeconfig for THIS cluster.
find_nova_kubeconfig() {
  # Preferred: derive the exact ~/.nova dir from the CP kubeconfig's current
  # context. A loose prefix scan (below) can match a stale/dead cluster from a
  # previous run (e.g. gke_..._scale-mu-nova-cp), whose unreachable endpoint
  # makes `kubectl get clusters` hang and report 0.
  if [[ -f "$CP_KUBECONFIG" ]]; then
    local ctx
    ctx=$(KUBECONFIG="$CP_KUBECONFIG" kubectl config current-context 2>/dev/null || true)
    if [[ -n "$ctx" && -f "${HOME}/.nova/${ctx}/nova-kubeconfig" ]]; then
      echo "${HOME}/.nova/${ctx}/nova-kubeconfig"
      return 0
    fi
  fi

  # Fallback: scan for a dir matching the cluster prefix, but prefer an exact
  # "<prefix>-nova-cp" name over a loose substring match.
  if [[ ! -d "${HOME}/.nova" ]]; then
    return 1
  fi

  local exact="${HOME}/.nova/${CP_NAME}/nova-kubeconfig"
  if [[ -f "$exact" ]]; then
    echo "$exact"
    return 0
  fi

  for dir in "${HOME}/.nova"/*/; do
    local dir_name
    dir_name=$(basename "$dir")
    if [[ "$dir_name" == *"${CLUSTER_NAME_PREFIX}"* ]] && [[ -f "${dir}nova-kubeconfig" ]]; then
      echo "${dir}nova-kubeconfig"
      return 0
    fi
  done

  return 1
}

# Count retail-store namespaces via Nova control plane
count_retail_namespaces() {
  local nova_kc
  if ! nova_kc=$(find_nova_kubeconfig); then
    echo "failed to detect nova context"
    return
  fi

  # Separate the kubectl call from the count so `pipefail` can't turn a real
  # failure into a stray extra "0" line in the output.
  local out count
  out=$(KUBECONFIG="$nova_kc" kubectl get namespaces \
    --selector=retail-store-sample \
    --no-headers --request-timeout=15s 2>/dev/null || true)
  count=$(printf '%s\n' "$out" | grep -c . || true)

  if [[ "$count" == "0" ]]; then
    # Fallback: count via the control plane directly
    out=$(KUBECONFIG="$CP_KUBECONFIG" kubectl get namespaces \
      --all-namespaces \
      --no-headers --request-timeout=15s 2>/dev/null || true)
    count=$(printf '%s\n' "$out" | grep -c "retail" || true)
  fi

  echo "$count"
}

# Count connected vClusters/agents via Nova
count_vclusters() {
  local nova_kc
  if ! nova_kc=$(find_nova_kubeconfig); then
    echo "0"
    return
  fi

  local out
  if out=$(KUBECONFIG="$nova_kc" kubectl get clusters --no-headers --request-timeout=15s 2>/dev/null); then
    printf '%s\n' "$out" | grep -c . || true
  else
    echo "0"
  fi
}

# Count workload cluster nodes
count_nodes() {
  if [[ ! -f "$W_KUBECONFIG" ]]; then
    echo "N/A"
    return
  fi

  local out
  if out=$(KUBECONFIG="$W_KUBECONFIG" kubectl get nodes --no-headers 2>/dev/null); then
    printf '%s\n' "$out" | grep -c . || true
  else
    echo "N/A"
  fi
}

# Capture control plane metrics (elotl + kube-system namespaces)
# Usage: capture_control_plane <phase> <output_file>
capture_control_plane() {
  local phase="$1"
  local outfile="$2"
  local ts
  ts=$(date '+%Y-%m-%d %H:%M:%S')

  log "Capturing control plane metrics for phase: ${phase}"

  {
    echo ""
    echo "=== Control Plane Pods Metrics: ${phase} ==="
    echo "Timestamp: ${ts}"
    echo ""
  } >> "$outfile"

  # kubectl top - elotl namespace (Nova control plane)
  log "  Running: kubectl top pod -n elotl"
  KUBECONFIG="${CP_KUBECONFIG}" kubectl top pod -n elotl 2>/dev/null >> "$outfile" || {
    echo "  (kubectl top not available or metrics-server not ready)" >> "$outfile"
  }

  echo "" >> "$outfile"

  # kubectl top - kube-system namespace (cloud infrastructure)
  log "  Running: kubectl top pod -n kube-system"
  echo "kube-system pods:" >> "$outfile"
  KUBECONFIG="${CP_KUBECONFIG}" kubectl top pod -n kube-system 2>/dev/null >> "$outfile" || {
    echo "  (kubectl top not available)" >> "$outfile"
  }

  echo "" >> "$outfile"

  # Summary totals for elotl namespace
  log "  Running: kubectl top pod -n elotl --sum=true"
  echo "elotl totals:" >> "$outfile"
  KUBECONFIG="${CP_KUBECONFIG}" kubectl top pod -n elotl --sum=true 2>/dev/null >> "$outfile" || {
    echo "  (sum not available)" >> "$outfile"
  }

  echo "" >> "$outfile"

  # Counts
  local retail_count vc_count node_count
  retail_count=$(count_retail_namespaces)
  vc_count=$(count_vclusters)
  node_count=$(count_nodes)

  echo "Retail-store namespaces: ${retail_count}" >> "$outfile"
  echo "Connected vClusters: ${vc_count}" >> "$outfile"
  echo "Workload cluster nodes: ${node_count}" >> "$outfile"

  echo "" >> "$outfile"
  echo "========================================" >> "$outfile"

  log "  Control plane metrics written to ${outfile}"
}

# Capture workload cluster metrics (nova-agent pods across vCluster namespaces)
# Usage: capture_workload <phase> <output_file>
capture_workload() {
  local phase="$1"
  local outfile="$2"
  local ts
  ts=$(date '+%Y-%m-%d %H:%M:%S')

  if [[ ! -f "$W_KUBECONFIG" ]]; then
    log "  Workload kubeconfig not found, skipping workload metrics"
    return
  fi

  log "Capturing workload cluster metrics for phase: ${phase}"

  {
    echo ""
    echo "=== Workload Cluster Pods Metrics: ${phase} ==="
    echo "Timestamp: ${ts}"
    echo ""
  } >> "$outfile"

  # Find all vCluster namespaces (vc-*) on the workload cluster
  local vc_namespaces
  vc_namespaces=$(KUBECONFIG="${W_KUBECONFIG}" kubectl get namespaces \
    --no-headers 2>/dev/null | awk '/^vc-/{print $1}' || true)

  if [[ -z "$vc_namespaces" ]]; then
    echo "  No vCluster namespaces found on workload cluster" >> "$outfile"
    echo "" >> "$outfile"
    echo "========================================" >> "$outfile"
    return
  fi

  local vc_count
  vc_count=$(echo "$vc_namespaces" | wc -l | tr -d ' ')
  echo "vCluster namespaces found: ${vc_count}" >> "$outfile"
  echo "" >> "$outfile"

  # Nova-agent metrics across all vClusters. The agent runs in each vCluster's
  # `elotl` namespace and is synced onto the workload host (as
  # nova-agent-...-x-elotl-x-vcluster-N in the vc-N namespaces), so this is the
  # workload-side equivalent of the control plane's elotl components — the same
  # treatment nova-scheduler gets on the CP side. Match nova-agent only (exclude
  # the vcluster syncer pods). One `kubectl top --all-namespaces` scales to 500
  # vClusters where a per-namespace loop would not.
  #
  # Every agent's raw CPU/mem is retained (--- Nova Agent Pods ---) so mean,
  # median, min/max, etc. can be computed per scale point; the totals line lets
  # summary derive the mean without reparsing the raw block.
  local agent_lines
  agent_lines=$(KUBECONFIG="${W_KUBECONFIG}" kubectl top pods --all-namespaces 2>/dev/null \
    | grep "nova-agent" || true)

  echo "--- Nova Agent Pods (all) ---" >> "$outfile"
  if [[ -n "$agent_lines" ]]; then
    # NAMESPACE NAME CPU MEM -> "<pod> <cpu> <mem>"
    echo "$agent_lines" | awk '{print $2, $3, $4}' >> "$outfile"
  else
    echo "  (no nova-agent metrics available)" >> "$outfile"
  fi
  echo "" >> "$outfile"

  echo "--- Nova Agent Totals (all vCluster namespaces) ---" >> "$outfile"
  local agent_summary
  agent_summary=$(echo "$agent_lines" \
    | awk '{
        cpu=$3; mem=$4;
        gsub(/m/, "", cpu);
        gsub(/Mi/, "", mem);
        total_cpu += cpu;
        total_mem += mem;
        count++
      }
      END {
        printf "Pods: %d, Total CPU: %dm, Total Memory: %dMi\n", count, total_cpu, total_mem
      }')
  echo "${agent_summary:-  (summary not available)}" >> "$outfile"
  echo "" >> "$outfile"
  echo "========================================" >> "$outfile"

  log "  Workload cluster metrics written to ${outfile}"
}

# Capture a single measurement snapshot (both control plane and workload)
# Usage: capture_snapshot <phase_label> <cp_output_file> <workload_output_file>
capture_snapshot() {
  local phase="$1"
  local cp_file="$2"
  local wl_file="$3"

  capture_control_plane "$phase" "$cp_file"
  capture_workload "$phase" "$wl_file"
}

# Initialize the results directory and header
init_results() {
  mkdir -p "$OUTPUT_DIR"

  {
    echo "Scale Test Measurement Run"
    echo "=========================="
    echo "Started: $(date '+%Y-%m-%d %H:%M:%S')"
    echo "Control plane cluster: ${CP_NAME}"
    echo "Workload cluster: ${W_NAME}"
    echo "Kubeconfig (CP): ${CP_KUBECONFIG}"
    echo "Kubeconfig (WL): ${W_KUBECONFIG}"
    echo ""
  } > "$RESULTS_FILE"

  {
    echo "Workload Cluster Measurement Run"
    echo "================================="
    echo "Started: $(date '+%Y-%m-%d %H:%M:%S')"
    echo "Workload cluster: ${W_NAME}"
    echo "Kubeconfig: ${W_KUBECONFIG}"
    echo ""
  } > "$WORKLOAD_FILE"

  log "Results directory: ${OUTPUT_DIR}"
  log "  Control plane file: ${RESULTS_FILE}"
  log "  Workload file: ${WORKLOAD_FILE}"
}

# Parse results file and output CSV/table summary
# Usage: parse_summary <results_file> [--csv] [--table] [--phase <filter>]
parse_summary() {
  local file="${1:-$RESULTS_FILE}"
  local format="${2:-table}"  # csv or table
  local phase_filter="${3:-}"

  if [[ ! -f "$file" ]]; then
    echo "ERROR: Results file not found: ${file}" >&2
    exit 1
  fi

  # Pods we care about from the `kubectl top pod -n elotl` output.
  # Rows may or may not have a leading NAMESPACE column:
  #   elotl  apiserver-...  38m  276Mi   (with namespace)
  #   apiserver-...  38m  276Mi         (without namespace)
  local target_pods=("apiserver" "etcd" "kube-controller-manager" "nova-scheduler")

  # Emit one parsed row in the requested format.
  emit_row() {
    # args: phase timestamp vclusters pod cpu mem
    if [[ "$format" == "csv" ]]; then
      printf '%s,%s,%s,%s,%s,%s\n' "$1" "$2" "$3" "$4" "$5" "$6"
    else
      printf "%-35s %9s %-24s %10s %12s\n" "$1" "$3" "$4" "${5}m" "${6}Mi"
    fi
  }

  # Header
  if [[ "$format" == "csv" ]]; then
    echo "Phase,Timestamp,vClusters,Pod,CPU(m),Memory(Mi)"
  else
    printf "%-35s %9s %-24s %10s %12s\n" "Phase" "vClusters" "Pod" "CPU(m)" "Memory(Mi)"
    printf "%-35s %9s %-24s %10s %12s\n" "------" "---------" "---" "------" "--------"
  fi

  local in_phase=false
  local section=""        # elotl_pods | kube_system | totals
  local current_phase=""
  local current_ts=""
  local current_vc="N/A"  # connected vCluster count for this phase
  local skip=false        # true when phase_filter excludes the current phase

  # The connected-vCluster count is written near the END of each phase block,
  # after the pod rows, so we buffer a phase's rows and flush them at the block
  # end once the count is known. Parallel arrays keep pod/cpu/mem together.
  local -a buf_pod=() buf_cpu=() buf_mem=()

  flush_phase() {
    [[ "$skip" == "true" ]] && return 0
    local i
    for i in "${!buf_pod[@]}"; do
      emit_row "$current_phase" "$current_ts" "$current_vc" \
        "${buf_pod[$i]}" "${buf_cpu[$i]}" "${buf_mem[$i]}"
    done
    # Blank separator between phases in table mode only.
    if [[ "$format" != "csv" && ${#buf_pod[@]} -gt 0 ]]; then
      printf "%-35s %9s %-24s %10s %12s\n" "" "" "" "" ""
    fi
    return 0
  }

  while IFS= read -r line; do
    # Phase header resets section back to the elotl pod listing.
    if [[ "$line" =~ ^===\ Control\ Plane\ Pods\ Metrics:\ (.*)\ === ]]; then
      in_phase=true
      section="elotl_pods"
      current_phase="${BASH_REMATCH[1]}"
      current_ts=""
      current_vc="N/A"
      buf_pod=(); buf_cpu=(); buf_mem=()
      if [[ -n "$phase_filter" && "$current_phase" != *"$phase_filter"* ]]; then
        skip=true
      else
        skip=false
      fi
      continue
    fi

    # Workload-file phase header (nova-agent totals, the workload-side elotl
    # equivalent). Same buffering; vCluster count comes from a different line.
    if [[ "$line" =~ ^===\ Workload\ Cluster\ Pods\ Metrics:\ (.*)\ === ]]; then
      in_phase=true
      section="workload"
      current_phase="${BASH_REMATCH[1]}"
      current_ts=""
      current_vc="N/A"
      buf_pod=(); buf_cpu=(); buf_mem=()
      if [[ -n "$phase_filter" && "$current_phase" != *"$phase_filter"* ]]; then
        skip=true
      else
        skip=false
      fi
      continue
    fi

    [[ "$in_phase" == "true" ]] || continue

    # End of phase block: flush buffered rows now that the count is known.
    if [[ "$line" == "========================================" ]]; then
      flush_phase
      in_phase=false
      section=""
      buf_pod=(); buf_cpu=(); buf_mem=()
      continue
    fi

    # Timestamp
    if [[ "$line" =~ ^Timestamp:\ (.*) ]]; then
      current_ts="${BASH_REMATCH[1]}"
      continue
    fi

    # Connected vCluster count (control-plane file, after the pod rows)
    if [[ "$line" =~ ^Connected\ vClusters:[[:space:]]*([0-9]+) ]]; then
      current_vc="${BASH_REMATCH[1]}"
      continue
    fi

    # vCluster namespace count (workload file)
    if [[ "$line" =~ ^vCluster\ namespaces\ found:[[:space:]]*([0-9]+) ]]; then
      current_vc="${BASH_REMATCH[1]}"
      continue
    fi

    # Per-agent raw rows (workload file, under "--- Nova Agent Pods (all) ---"):
    #   nova-agent-<hash>-x-elotl-x-vcluster-N  <cpu>m  <mem>Mi
    # Emit one row per agent, labelled by its vcluster-N so every agent's
    # measurement is visible for mean/median/spread.
    if [[ "$section" == "workload" && "$line" =~ ^(nova-agent[^[:space:]]*)[[:space:]]+([0-9]+)m[[:space:]]+([0-9]+)Mi ]]; then
      local a_name="${BASH_REMATCH[1]}" a_cpu="${BASH_REMATCH[2]}" a_mem="${BASH_REMATCH[3]}"
      local a_label="$a_name"
      [[ "$a_name" =~ (vcluster-[0-9]+) ]] && a_label="agent-${BASH_REMATCH[1]}"
      buf_pod+=("$a_label"); buf_cpu+=("$a_cpu"); buf_mem+=("$a_mem")
      continue
    fi

    # Nova-agent totals line (workload file): "Pods: N, Total CPU: Xm, Total Memory: YMi".
    # Emit both the aggregate and the per-agent mean (divided by the agent pod
    # count N, which may differ from the vCluster count when an agent's metrics
    # lag). Mean keeps one decimal since per-agent values are small.
    if [[ "$section" == "workload" && "$line" =~ ^Pods:[[:space:]]*([0-9]+),[[:space:]]*Total\ CPU:[[:space:]]*([0-9]+)m,[[:space:]]*Total\ Memory:[[:space:]]*([0-9]+)Mi ]]; then
      local ag_pods="${BASH_REMATCH[1]}" ag_cpu="${BASH_REMATCH[2]}" ag_mem="${BASH_REMATCH[3]}"
      buf_pod+=("nova-agent-TOTAL"); buf_cpu+=("$ag_cpu"); buf_mem+=("$ag_mem")
      local mean_cpu mean_mem
      mean_cpu=$(awk -v t="$ag_cpu" -v n="$ag_pods" 'BEGIN{printf (n>0?"%.1f":"0"), (n>0?t/n:0)}')
      mean_mem=$(awk -v t="$ag_mem" -v n="$ag_pods" 'BEGIN{printf (n>0?"%.1f":"0"), (n>0?t/n:0)}')
      buf_pod+=("nova-agent-MEAN(n=${ag_pods})"); buf_cpu+=("$mean_cpu"); buf_mem+=("$mean_mem")
      continue
    fi

    # Section markers written by capture_control_plane
    if [[ "$line" == "kube-system pods:" ]]; then
      section="kube_system"
      continue
    fi
    if [[ "$line" == "elotl totals:" ]]; then
      section="totals"
      continue
    fi

    [[ "$skip" == "true" ]] && continue

    # elotl pod rows: optionally has a NAMESPACE column before the pod name.
    # Formats:
    #   elotl  apiserver-...  38m  276Mi   (with namespace)
    #   apiserver-...  38m  276Mi         (without namespace)
    if [[ "$section" == "elotl_pods" && "$line" =~ ^([^[:space:]]+[[:space:]]+)?([a-zA-Z0-9._-]+)[[:space:]]+([0-9]+)m[[:space:]]+([0-9]+)Mi ]]; then
      local pod_name="${BASH_REMATCH[2]}"
      local cpu="${BASH_REMATCH[3]}"
      local mem="${BASH_REMATCH[4]}"
      for target in "${target_pods[@]}"; do
        if [[ "$pod_name" == *"$target"* ]]; then
          buf_pod+=("$target"); buf_cpu+=("$cpu"); buf_mem+=("$mem")
          break
        fi
      done
      continue
    fi

    # elotl totals row from `--sum=true`: leading spaces then "<cpu>m <mem>Mi".
    # Per-pod rows in this section start with a letter, so they don't match.
    if [[ "$section" == "totals" && "$line" =~ ^[[:space:]]*([0-9]+)m[[:space:]]+([0-9]+)Mi ]]; then
      buf_pod+=("TOTAL"); buf_cpu+=("${BASH_REMATCH[1]}"); buf_mem+=("${BASH_REMATCH[2]}")
      continue
    fi
  done < "$file"

  # Flush a trailing phase that has no closing marker (defensive).
  if [[ "$in_phase" == "true" ]]; then
    flush_phase
  fi
  return 0
}

############################
# Sub-commands
############################

cmd_init() {
  init_results
  echo "$OUTPUT_DIR"
}

cmd_capture() {
  local phase="${1:-unknown-$(date +%H%M%S)}"

  if [[ ! -d "$OUTPUT_DIR" ]]; then
    init_results
  fi

  capture_snapshot "$phase" "$RESULTS_FILE" "$WORKLOAD_FILE"
}

cmd_monitor() {
  local interval="${1:-120}"
  local max_checks="${2:-30}"

  if ! [[ "$interval" =~ ^[0-9]+$ ]] || [[ "$interval" -lt 1 ]]; then
    echo "ERROR: interval must be a positive integer, got: '${interval}'" >&2
    exit 1
  fi
  if ! [[ "$max_checks" =~ ^[0-9]+$ ]] || [[ "$max_checks" -lt 1 ]]; then
    echo "ERROR: max checks must be a positive integer, got: '${max_checks}'" >&2
    exit 1
  fi

  log "Starting periodic monitoring (interval=${interval}s, max=${max_checks} checks)"

  if [[ ! -d "$OUTPUT_DIR" ]]; then
    init_results
  fi

  local check=1
  while [[ "$check" -le "$max_checks" ]]; do
    local phase
    phase="monitor-$(printf '%02d' "$check")-$(date +%H%M%S)"

    capture_snapshot "$phase" "$RESULTS_FILE" "$WORKLOAD_FILE"

    if [[ "$check" -lt "$max_checks" ]]; then
      log "Waiting ${interval}s until next capture..."
      sleep "$interval"
    fi

    check=$((check + 1))
  done

  log "Monitoring complete. Results in ${OUTPUT_DIR}"
}

cmd_summary() {
  local file="${1:-$RESULTS_FILE}"
  local format="${2:-table}"
  local phase_filter="${3:-}"

  parse_summary "$file" "$format" "$phase_filter"
}

cmd_help() {
  cat <<'EOF'
Scale Test Measurement Capture

USAGE:
  ./measure_scale_test.sh [options] <command> [args]

COMMANDS:
  init                        Initialize results directory
  capture <phase-label>       Capture one measurement snapshot
  monitor [interval] [max]    Periodic capture (default: 120s interval, 30 checks)
  summary [file] [format]     Parse results into CSV or table (default: table)
  help                        Show this help

OPTIONS:
  -c <prefix>     Cluster name prefix (default: scale)
  -o <dir>        Output directory (default: results-incremental-<timestamp>)

WHAT IS CAPTURED:

  Control Plane (per phase):
    - kubectl top pod -n elotl (Nova control plane pods)
    - kubectl top pod -n kube-system (cloud infrastructure pods)
    - kubectl top pod -n elotl --sum=true (totals)
    - Retail-store namespace count
    - Connected vCluster count
    - Workload cluster node count

  Workload Cluster (per phase):
    - kubectl top pod across vCluster namespaces (sampled)
    - Nova-agent resource totals
    - vCluster namespace count

OUTPUT FILES:
  control-plane-pods-<run_id>.txt   Control plane metrics
  workload-pods-<run_id>.txt        Workload cluster metrics

SUMMARY FORMATS:
  table   Human-readable formatted table (default)
  csv     Comma-separated values for spreadsheet import

  Filter by phase:
    ./measure_scale_test.sh summary results.txt table "step1"
    ./measure_scale_test.sh summary results.txt csv "baseline"

EXAMPLES:
  # One-shot capture after deploying workloads
  ./measure_scale_test.sh capture "step1-deploy-immediate"

  # Capture after all pods are ready
  ./measure_scale_test.sh capture "step1-all-ready"

  # Periodic monitoring every 60s for 10 checks
  ./measure_scale_test.sh monitor 60 10

  # Show summary table
  ./measure_scale_test.sh summary

  # Export to CSV (uses the default results file)
  ./measure_scale_test.sh summary "" csv > summary.csv

  # Export a specific file to CSV
  ./measure_scale_test.sh summary path/to/control-plane-pods.txt csv > summary.csv

  # Filter by phase
  ./measure_scale_test.sh summary "" table "step1"

INTEGRATION WITH SCALE TESTS:
  Call this script at key phases during your scale test:

  # 1. Baseline
  ./measure_scale_test.sh capture "baseline"

  # 2. Deploy workloads, then:
  ./measure_scale_test.sh capture "step1-deploy-immediate"

  # 3. Wait for all pods ready, then:
  ./measure_scale_test.sh capture "step1-all-ready"

  # 4. Let it settle, then capture again
  ./measure_scale_test.sh capture "step1-settled"

  # 5. Repeat for each scale-up step

  # 6. View results at any time
  ./measure_scale_test.sh summary
EOF
}

############################
# Main
############################

COMMAND="${1:-help}"
shift || true

case "$COMMAND" in
  init)    cmd_init ;;
  capture) cmd_capture "${1:-}" ;;
  monitor) cmd_monitor "${1:-120}" "${2:-30}" ;;
  summary) cmd_summary "${1:-}" "${2:-table}" "${3:-}" ;;
  help|-h|--help) cmd_help ;;
  *)
    echo "Unknown command: ${COMMAND}"
    echo "Run '$0 help' for usage."
    exit 1
    ;;
esac
