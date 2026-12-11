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

#
# Turn the kind-based Nova test environment into a simulated VMware fleet placed by Nova in schedule-only mode:
#
#   vcsim (simulated vCenter)            DC0_C0 (3 hosts)            DC0_C1 (3 hosts)
#          |                                   |                            |
#   vmware-drs-adapter sync  ------->  workload-1 (KWOK nodes)    workload-2 (KWOK nodes)
#                                              |                            |
#                                      nova-agent (schedule-only)   nova-agent (schedule-only)
#                                              \____________________________/
#                                                   Nova control plane  <---- VM request Pods
#                                                            |
#   vmware-drs-adapter place  <----- target-cluster label + schedule "delegated"
#          |
#   creates the VM in the chosen DRS cluster; sync then reports it as a Pod on its host's Node
#
# Prerequisite: the kind Nova environment (cp, workload-1, workload-2), e.g.
#   export IMAGE_TAG="$(make get-nova-image-tag)" SKIP_PRELOAD_TEST_IMAGES=true
#   export DOCKER_BUILD_EXTRA_ARGS=--platform=linux/arm64     # Apple Silicon
#   ./systest/nova/setup_e2e_test_novactl.sh
# Agents installed without NOVA_ORCHESTRATION_ENABLED=false / NOVA_RESCHEDULING_ENABLED=false are switched to
# schedule-only mode here, and the nova-scheduler is given --capacity-reservation-ttl=$NOVA_CAPACITY_RESERVATION_TTL
# (default 90s) if it was installed without it.
#
# Needs: kind, kubectl, jq, go, curl. Settings: see common.sh (VCSIM_*, VCPUS_PER_CORE, KWOK_VERSION, ...).

set -euo pipefail
source "$(dirname "${BASH_SOURCE[0]}")/common.sh"

for tool in kind kubectl jq go curl; do
	command -v "$tool" >/dev/null || { echo "Error: $tool not found" >&2; exit 1; }
done
for c in cp "$NOVA_WORKLOAD_CLUSTER_1" "$NOVA_WORKLOAD_CLUSTER_2"; do
	kind get clusters 2>/dev/null | grep -qx "$c" || {
		echo "Error: kind cluster $c not found; run ./systest/nova/setup_e2e_test_novactl.sh first" >&2
		exit 1
	}
done

mkdir -p "$VMWARE_DRS_STATE_DIR"
rm -f "${VMWARE_DRS_STATE_DIR}"/kubeconfig-*

echo "--- switching nova-agents to schedule-only mode"
set_schedule_only() {
	local kc=$1 deploy
	deploy=$($kc -n "$NOVA_NAMESPACE" get deploy -o json |
		jq -r '.items[] | select(any(.spec.template.spec.containers[]; .name == "nova-agent")) | .metadata.name' | head -1)
	[ -n "$deploy" ] || { echo "Error: no nova-agent deployment in namespace $NOVA_NAMESPACE" >&2; exit 1; }
	# The chart passes flags in .command (older charts: .args); rewrite whichever carries them.
	local current patched
	current=$($kc -n "$NOVA_NAMESPACE" get deploy "$deploy" -o json)
	patched=$(echo "$current" | jq '
		def schedonly: (map(select(startswith("--orchestration-enabled=") or startswith("--rescheduling-enabled=") | not))
			+ ["--orchestration-enabled=false", "--rescheduling-enabled=false"]);
		.spec.template.spec.containers |= map(
			if .name != "nova-agent" then .
			elif ((.command // []) | any(startswith("--"))) then .command |= schedonly
			else .args = ((.args // []) | schedonly) end)')
	flags() { jq -c '[.spec.template.spec.containers[] | select(.name=="nova-agent") | ((.command // []) + (.args // []))[]
		| select(test("orchestration-enabled|rescheduling-enabled"))] | sort'; }
	if [ "$(echo "$current" | flags)" != "$(echo "$patched" | flags)" ]; then
		echo "$patched" | $kc apply -f - >/dev/null
		$kc -n "$NOVA_NAMESPACE" rollout status deploy "$deploy" --timeout=180s >/dev/null
	fi
	echo "    $deploy: $(echo "$patched" | flags)"
}
set_schedule_only kw1
set_schedule_only kw2

echo "--- setting nova-scheduler --capacity-reservation-ttl=${NOVA_CAPACITY_RESERVATION_TTL}"
# The chart runs the scheduler via "bash -c '... /nova-scheduler <flags>'"; replace any existing TTL flag in that
# script with ours.
current=$(kcp -n "$NOVA_NAMESPACE" get deploy nova-scheduler -o json)
patched=$(echo "$current" | jq --arg ttl "$NOVA_CAPACITY_RESERVATION_TTL" '
	.spec.template.spec.containers |= map(
		if .name != "scheduler" then .
		else .command |= map(if test("/nova-scheduler") then
			gsub(" *--capacity-reservation-ttl=[^ \\\\]*"; "")
				| sub("/nova-scheduler"; "/nova-scheduler --capacity-reservation-ttl=\($ttl)")
			else . end) end)')
if [ "$(echo "$current" | jq -c .spec.template)" != "$(echo "$patched" | jq -c .spec.template)" ]; then
	echo "$patched" | kcp apply -f - >/dev/null
	kcp -n "$NOVA_NAMESPACE" rollout status deploy nova-scheduler --timeout=180s >/dev/null
fi
echo "    nova-scheduler: --capacity-reservation-ttl=$(scheduler_capacity_reservation_ttl)"

echo "--- installing KWOK ${KWOK_VERSION} (fake kubelets for the ESXi-host nodes)"
install_kwok() {
	local kc=$1 base="https://github.com/kubernetes-sigs/kwok/releases/download/${KWOK_VERSION}"
	$kc apply -f "${base}/kwok.yaml" >/dev/null
	$kc apply -f "${base}/stage-fast.yaml" >/dev/null
	$kc -n kube-system rollout status deploy kwok-controller --timeout=180s >/dev/null
	# Keep DaemonSet pods (kindnet, kube-proxy, ...) off the fake nodes; they would consume simulated capacity.
	local ds
	for ds in $($kc get ds -A -o json | jq -r '.items[] | select(.spec.template.spec.affinity == null)
			| "\(.metadata.namespace)/\(.metadata.name)"'); do
		$kc -n "${ds%%/*}" patch ds "${ds##*/}" --type=merge -p '{"spec":{"template":{"spec":{"affinity":{"nodeAffinity":
			{"requiredDuringSchedulingIgnoredDuringExecution":{"nodeSelectorTerms":[{"matchExpressions":
			[{"key":"type","operator":"NotIn","values":["kwok"]}]}]}}}}}}}' >/dev/null
	done
}
install_kwok kw1
install_kwok kw2

echo "--- building vmware-drs-adapter"
(cd "${VMWARE_DRS_DIR}/adapter" && go build -o "$ADAPTER_BIN" .)

echo "--- starting simulated vCenter on ${VCSIM_LISTEN}"
for name in placer sync-2 sync-1 vcsim; do stop_bg "$name" >/dev/null; done
sim_args=(sim --listen "$VCSIM_LISTEN" --clusters 2
	--hosts-per-cluster "$VCSIM_HOSTS_PER_CLUSTER" --host-cores "$VCSIM_HOST_CORES" --host-memory-gib "$VCSIM_HOST_MEMORY_GIB"
	--vms-per-host "$VCSIM_VMS_PER_HOST" --vm-cpus "$VCSIM_VM_CPUS" --vm-memory-gib "$VCSIM_VM_MEMORY_GIB")
for l in $VCSIM_HOST_LABELS; do sim_args+=(--host-label "$l"); done
for g in $VCSIM_HOST_VGPUS; do sim_args+=(--host-vgpus "$g"); done
for h in $VCSIM_MAINTENANCE; do sim_args+=(--maintenance "$h"); done
start_bg vcsim "$ADAPTER_BIN" "${sim_args[@]}"
for _ in $(seq 1 60); do
	grep -q '^http' "${VMWARE_DRS_STATE_DIR}/vcsim.log" && break
	kill -0 "$(cat "${VMWARE_DRS_STATE_DIR}/vcsim.pid")" 2>/dev/null || { cat "${VMWARE_DRS_STATE_DIR}/vcsim.log"; exit 1; }
	sleep 0.5
done
grep 'sim:' "${VMWARE_DRS_STATE_DIR}/vcsim.log" | sed 's/^/    /'

echo "--- starting sync: ${DRS_CLUSTER_1} -> ${NOVA_WORKLOAD_CLUSTER_1}, ${DRS_CLUSTER_2} -> ${NOVA_WORKLOAD_CLUSTER_2}"
sync_args=(--vcenter-url "$VCENTER_URL" --namespace "$PLACEHOLDER_NAMESPACE"
	--vcpus-per-core "$VCPUS_PER_CORE" --host-memory-reserve-percent "$HOST_MEMORY_RESERVE_PERCENT")
start_bg sync-1 "$ADAPTER_BIN" sync --drs-cluster "$DRS_CLUSTER_1" \
	--kubeconfig "$(kind_kubeconfig "$NOVA_WORKLOAD_CLUSTER_1")" "${sync_args[@]}"
start_bg sync-2 "$ADAPTER_BIN" sync --drs-cluster "$DRS_CLUSTER_2" \
	--kubeconfig "$(kind_kubeconfig "$NOVA_WORKLOAD_CLUSTER_2")" "${sync_args[@]}"

echo "--- waiting for Nova to see the ESXi hosts (agent reports resources every ~30s)"
maintenance_in() { local n=0 h; for h in $VCSIM_MAINTENANCE; do [[ "$h" == "$1"_* ]] && n=$((n + 1)); done; echo $n; }
for pair in "${NOVA_CLUSTER_1}:DC0_C0" "${NOVA_CLUSTER_2}:DC0_C1"; do
	cluster=${pair%%:*}
	want=$((VCSIM_HOSTS_PER_CLUSTER - $(maintenance_in "${pair##*:}")))
	for _ in $(seq 1 60); do
		[ "$(esxi_node_count "$cluster")" -eq "$want" ] && break
		sleep 3
	done
	got=$(esxi_node_count "$cluster")
	if [ "$got" -ne "$want" ]; then
		echo "Error: Nova sees $got schedulable ESXi hosts in $cluster, want $want; see ${VMWARE_DRS_STATE_DIR}/sync-*.log" >&2
		exit 1
	fi
	echo "    $cluster: $got schedulable hosts, $(($(esxi_available_millicpu "$cluster") / 1000)) vCPU free"
done

echo "--- starting placer"
start_bg placer "$ADAPTER_BIN" place --vcenter-url "$VCENTER_URL" --nova-kubeconfig "$NOVA_KUBECONFIG" \
	--map "${NOVA_CLUSTER_1}=${DRS_CLUSTER_1}" --map "${NOVA_CLUSTER_2}=${DRS_CLUSTER_2}" --host-selection most-free \
	--vcpus-per-core "$VCPUS_PER_CORE" --host-memory-reserve-percent "$HOST_MEMORY_RESERVE_PERCENT" \
	--vgpu-profile "$VGPU_PROFILE"

echo "--- installing the VM placement policy on the Nova control plane"
knova create namespace "$VM_REQUEST_NAMESPACE" --dry-run=client -o yaml | knova apply -f - >/dev/null
NOVA_CLUSTER_1="$NOVA_CLUSTER_1" NOVA_CLUSTER_2="$NOVA_CLUSTER_2" VM_REQUEST_NAMESPACE="$VM_REQUEST_NAMESPACE" \
	envsubst <"${VMWARE_DRS_DIR}/policy.yaml" | knova apply -f - >/dev/null

echo "--- done. Logs: ${VMWARE_DRS_STATE_DIR}/{vcsim,sync-1,sync-2,placer}.log"
echo "    Run ${VMWARE_DRS_DIR}/run_vmware_drs_sim_test.sh"
