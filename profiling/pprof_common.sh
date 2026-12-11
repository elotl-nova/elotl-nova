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

# Snapshot helpers shared by the pprof harnesses. Callers define NOVA_NS,
# OUTPUT_DIR and log().
#
# snapshot_role writes, per component and tag:
#   <role>_heap_<tag>.txt        MemStats after a forced GC (HeapAlloc = live heap)
#   <role>_heap_<tag>.prof       heap profile (diff alloc_space to see who allocates)
#   <role>_goroutine_<tag>.prof  goroutine profile
#   <role>_cpu_usage_<tag>.txt   cumulative container CPU in µs (cgroup)

container_cpu_usec() { # context deployment container
    kubectl --context="$1" -n "$NOVA_NS" exec "deployment/$2" -c "$3" -- \
        awk '/^usage_usec/ {print $2}' /sys/fs/cgroup/cpu.stat 2>/dev/null
}

snapshot_role() { # role context deployment container port tag
    local role="$1" context="$2" deployment="$3" container="$4" port="$5" tag="$6"
    local local_port=$((port + 20000)) pf_pid="" deadline usec
    local base="http://127.0.0.1:${local_port}/debug/pprof" out="${OUTPUT_DIR}/${role}"
    deadline=$(( $(date +%s) + 60 ))
    until curl -sf --max-time 10 "${base}/heap?debug=1&gc=1" -o "${out}_heap_${tag}.txt"; do
        if [ "$(date +%s)" -ge "$deadline" ]; then
            rm -f "${out}_heap_${tag}.txt"
            log "WARNING: ${role} ${tag} heap snapshot failed."
            break
        fi
        # (Re)start the port-forward; it exits if the pod was not ready yet.
        if [ -z "$pf_pid" ] || ! kill -0 "$pf_pid" 2>/dev/null; then
            kubectl --context="$context" -n "$NOVA_NS" port-forward "deployment/${deployment}" \
                "${local_port}:${port}" >/dev/null 2>&1 &
            pf_pid=$!
        fi
        sleep 1
    done
    curl -sf --max-time 30 "${base}/heap" -o "${out}_heap_${tag}.prof" || true
    curl -sf --max-time 30 "${base}/goroutine" -o "${out}_goroutine_${tag}.prof" || true
    [ -n "$pf_pid" ] && { kill "$pf_pid" 2>/dev/null; wait "$pf_pid" 2>/dev/null; } || true
    usec="$(container_cpu_usec "$context" "$deployment" "$container" || true)"
    if [[ "$usec" =~ ^[0-9]+$ ]]; then
        echo "$usec" > "${out}_cpu_usage_${tag}.txt"
    else
        log "WARNING: ${role} ${tag} container CPU read failed."
    fi
}
