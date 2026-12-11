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

# Shared settings and helpers for the VMware DRS simulation scripts (sourced, not executed).

REPO_ROOT=$(git rev-parse --show-toplevel)
VMWARE_DRS_DIR="${REPO_ROOT}/systest/nova/vmware-drs"

: "${NOVA_WORKLOAD_CLUSTER_1:=workload-1}"
: "${NOVA_WORKLOAD_CLUSTER_2:=workload-2}"
: "${AGENT_NAME_PREFIX:=kind-}"
: "${NOVA_NAMESPACE:=elotl}"
: "${NOVA_KUBECONFIG:=${HOME}/.nova/nova/nova-kubeconfig}"

# Names of the Cluster objects as registered in Nova.
NOVA_CLUSTER_1="${AGENT_NAME_PREFIX}${NOVA_WORKLOAD_CLUSTER_1}"
NOVA_CLUSTER_2="${AGENT_NAME_PREFIX}${NOVA_WORKLOAD_CLUSTER_2}"

# DRS clusters in the simulated vCenter, shadowed by workload-1 and workload-2 respectively.
DRS_CLUSTER_1="/DC0/host/DC0_C0"
DRS_CLUSTER_2="/DC0/host/DC0_C1"

# Simulated fleet (see README.md for the resulting free capacity per host).
: "${VCSIM_LISTEN:=127.0.0.1:8989}"
: "${VCSIM_HOSTS_PER_CLUSTER:=3}"
: "${VCSIM_HOST_CORES:=16}"
: "${VCSIM_HOST_MEMORY_GIB:=64}"
: "${VCSIM_VMS_PER_HOST:=2,1}"
: "${VCSIM_VM_CPUS:=4}"
: "${VCSIM_VM_MEMORY_GIB:=16}"
: "${VCSIM_HOST_LABELS:=DC0_C1_H0:gpu=a100}"
# vGPUs per host (custom attribute nova.vgpus -> Node nvidia.com/gpu), and the profile the placer gives new vGPUs.
: "${VCSIM_HOST_VGPUS:=DC0_C0_H0=1 DC0_C1_H0=2}"
: "${VGPU_PROFILE:=grid_a100-40c}"
: "${VCSIM_MAINTENANCE:=DC0_C0_H2}"

# Capacity model used by the sync adapter.
: "${VCPUS_PER_CORE:=1}"
: "${HOST_MEMORY_RESERVE_PERCENT:=0}"

: "${KWOK_VERSION:=v0.8.0}"

# nova-scheduler --capacity-reservation-ttl: how long Nova counts capacity for groups it just placed against the
# target cluster, until the placed VMs show up in Cluster.status. Avoids over-committing a cluster when requests
# arrive in a burst (rescheduling is off, so an over-committed request would otherwise stay unplaced). 0 disables.
: "${NOVA_CAPACITY_RESERVATION_TTL:=90s}"

# Where the adapter binary, kubeconfigs, pid files and logs live between setup, test and teardown.
_tmp="${TMPDIR:-/tmp}"
: "${VMWARE_DRS_STATE_DIR:=${_tmp%/}/nova-vmware-drs-sim}"
VMWARE_DRS_STATE_DIR="${VMWARE_DRS_STATE_DIR%/}"
ADAPTER_BIN="${VMWARE_DRS_STATE_DIR}/vmware-drs-adapter"
VCENTER_URL="http://user:pass@${VCSIM_LISTEN}/sdk"

VM_REQUEST_NAMESPACE="vm-requests"
PLACEHOLDER_NAMESPACE="vmware-vms"

kind_kubeconfig() {
	local kind_name=$1
	local path="${VMWARE_DRS_STATE_DIR}/kubeconfig-${kind_name}"
	[ -s "$path" ] || kind get kubeconfig --name "$kind_name" >"$path"
	echo "$path"
}

kw1() { kubectl --kubeconfig "$(kind_kubeconfig "$NOVA_WORKLOAD_CLUSTER_1")" "$@"; }
kw2() { kubectl --kubeconfig "$(kind_kubeconfig "$NOVA_WORKLOAD_CLUSTER_2")" "$@"; }
knova() { kubectl --kubeconfig "$NOVA_KUBECONFIG" "$@"; }
kcp() { kubectl --kubeconfig "$(kind_kubeconfig cp)" "$@"; }

# The --capacity-reservation-ttl the running nova-scheduler was started with ("" if none: reservations disabled).
scheduler_capacity_reservation_ttl() {
	kcp -n "$NOVA_NAMESPACE" get deploy nova-scheduler -o json | jq -r '
		[.spec.template.spec.containers[] | select(.name == "scheduler") | ((.command // []) + (.args // []))[]
			| scan("--capacity-reservation-ttl=([^ \\\\]+)")[0]] | last // ""'
}

# True if a --capacity-reservation-ttl value enables reservations (non-empty and positive).
capacity_reservations_enabled() {
	[ -n "$1" ] && [[ ! "$1" =~ ^- ]] && [[ ! "$1" =~ ^\+?[0.]+[a-zµ]*$ ]]
}

# kubectl function for the shadow cluster behind a Nova cluster name.
kubectl_for_cluster() {
	case "$1" in
	"$NOVA_CLUSTER_1") echo kw1 ;;
	"$NOVA_CLUSTER_2") echo kw2 ;;
	*) return 1 ;;
	esac
}

# start_bg <name> <command...>: run a command in the background, recording its pid and log.
start_bg() {
	local name=$1
	shift
	"$@" >"${VMWARE_DRS_STATE_DIR}/${name}.log" 2>&1 &
	echo $! >"${VMWARE_DRS_STATE_DIR}/${name}.pid"
}

stop_bg() {
	local name=$1 pidfile="${VMWARE_DRS_STATE_DIR}/${1}.pid"
	[ -f "$pidfile" ] || return 0
	local pid
	pid=$(cat "$pidfile")
	if kill -0 "$pid" 2>/dev/null; then
		kill "$pid" 2>/dev/null || true
		for _ in $(seq 1 20); do kill -0 "$pid" 2>/dev/null || break; sleep 0.25; done
		kill -9 "$pid" 2>/dev/null || true
	fi
	rm -f "$pidfile"
	echo "    stopped ${name}"
}

# Sum of a Nova cluster's available cpu on ESXi-host nodes, in millicores (ignores the kind node itself).
esxi_available_millicpu() {
	knova get cluster "$1" -o json | jq -r '
		.status as $s
		| [ ($s.nodeLabels // {}) | to_entries[]
			| select(.value["vmware.elotl.co/esxi-host"] == "true") | .key ]
		| map($s.availableResources[.].cpu // "0")
		| map(if endswith("m") then (.[:-1] | tonumber) else (tonumber * 1000) end)
		| add // 0'
}

# Number of ESXi-host nodes Nova currently sees for a cluster (cordoned hosts are not reported).
esxi_node_count() {
	knova get cluster "$1" -o json | jq -r '
		[ (.status.nodeLabels // {}) | to_entries[] | select(.value["vmware.elotl.co/esxi-host"] == "true") ] | length'
}

# Prints "<node> <resource> <requested>/<allocatable>" for every ESXi-host node whose placeholder VMs request more
# cpu or vGPUs than it has.
overcommitted_hosts() {
	local kc=$1
	jq -rn --argjson nodes "$($kc get nodes -l vmware.elotl.co/esxi-host=true -o json)" \
		--argjson pods "$($kc -n "$PLACEHOLDER_NAMESPACE" get pods -o json)" '
		def cpu: if endswith("m") then (.[:-1] | tonumber / 1000) else tonumber end;
		def used(f): $pods.items | group_by(.spec.nodeName)
			| map({key: .[0].spec.nodeName, value: (map(.spec.containers[].resources.requests | f) | add)})
			| from_entries;
		used(.cpu | cpu) as $cpu
		| used(.["nvidia.com/gpu"] // "0" | tonumber) as $gpu
		| $nodes.items[]
		| select(.spec.unschedulable != true)
		| .metadata.name as $n
		| ((.status.allocatable.cpu | cpu) as $a | select(($cpu[$n] // 0) > $a) | "\($n) cpu \($cpu[$n])/\($a)"),
		  ((.status.allocatable["nvidia.com/gpu"] // "0" | tonumber) as $a
			| select(($gpu[$n] // 0) > $a) | "\($n) vGPU \($gpu[$n])/\($a)")'
}
