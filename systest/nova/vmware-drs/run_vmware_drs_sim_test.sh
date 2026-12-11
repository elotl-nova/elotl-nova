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
# Submit VM placement requests to Nova (schedule-only mode) against the fleet from setup_vmware_drs_sim.sh
# and check both Nova's decision (target-cluster label) and the outcome (the VM running in that DRS cluster,
# seen as a placeholder Pod in the matching shadow cluster).
#
# Default fleet: hosts of 16 cores / 64 GiB, pre-loaded with 4 vCPU / 16 GiB VMs.
#   DC0_C0 -> workload-1 (preferred): 2 VMs per host -> 8 vCPU / 32 GiB free per host; H2 in maintenance;
#                                     H0 has 1 vGPU
#   DC0_C1 -> workload-2:             1 VM per host  -> 12 vCPU / 48 GiB free per host; H0 has gpu=a100 and 2 vGPUs
#
#   scenario  request                                  expected     why
#   small     1 VM, 2 vCPU                             workload-1   fits the preferred cluster
#   wide      1 VM, 10 vCPU                            workload-2   workload-1 has 16 vCPU free in total, but no
#                                                                   single host with 10 (per-host bin-packing)
#   gpu       1 VM, 2 vCPU, nodeSelector gpu=a100      workload-2   only DC0_C1_H0 carries the label; the VM
#                                                                   lands on that host
#   affinity  1 VM, 2 vCPU, node affinity              workload-2   required node affinity (set-based), on
#             gpu In (a100, h100)                                   DC0_C1_H0
#   avoid     1 VM, 2 vCPU, node affinity              workload-2   a VM-host "must not" rule by Node name: H2 is
#             metadata.name NotIn (DC0_C0_H0, _H1)                  in maintenance, so workload-1 has no host left
#   huge      1 VM, 14 vCPU                            none         no host anywhere has 14 vCPU free
#   spread3   3 VMs x 2 vCPU in one vm-group, with     workload-2   workload-1 has the vCPU but only 2 schedulable
#             required pod anti-affinity on                         hosts; each VM lands on its own host
#             kubernetes.io/hostname (separate hosts)
#   pack3     the same without anti-affinity           workload-1   the contrast: capacity alone fits workload-1
#   together3 3 VMs x 4 vCPU in one vm-group, with     workload-2   no workload-1 host has 12 vCPU free; all VMs
#             required pod affinity on                              land on one host
#             kubernetes.io/hostname (keep together)
#   loose3    the same without affinity                workload-1   the contrast: 2 hosts with 8 vCPU free each fit
#                                                                   3 x 4 vCPU
#   app3      3 VMs x 6 vCPU in one vm-group           workload-2   workload-1 has only 2 schedulable hosts (H2
#                                                                   in maintenance); the group is not split
#   vgpu1     1 VM, 2 vCPU, 1 vGPU                     workload-1   DC0_C0_H0 has a free vGPU
#   vgpu2     1 VM, 2 vCPU, 2 vGPUs                    workload-2   no workload-1 host has 2 vGPUs (per-host fit)
#   vgpuapp   2 VMs x 1 vGPU in one vm-group           workload-2   workload-1 has only 1 vGPU in total
#   burst     4 separate VMs x 6 vCPU submitted at     <=2 to       workload-1 can hold 2. With the nova-scheduler
#             once                                     workload-1   --capacity-reservation-ttl set (setup default
#                                                                   90s), Nova counts just-placed VMs until they
#                                                                   show in Cluster status; with it 0, >2 may be
#                                                                   sent there (reported, not failed).
#
# Options: VMWARE_DRS_WAIT_SECONDS (decision wait, default 60), VMWARE_DRS_KEEP=1 (leave requests/VMs in place),
# VMWARE_DRS_SKIP_BURST=1.

set -euo pipefail
source "$(dirname "${BASH_SOURCE[0]}")/common.sh"

WAIT_SECONDS="${VMWARE_DRS_WAIT_SECONDS:-60}"
KEEP="${VMWARE_DRS_KEEP:-0}"

for name in vcsim sync-1 sync-2 placer; do
	pid=$(cat "${VMWARE_DRS_STATE_DIR}/${name}.pid" 2>/dev/null || true)
	if [ -z "$pid" ] || ! kill -0 "$pid" 2>/dev/null; then
		echo "Error: ${name} is not running; run setup_vmware_drs_sim.sh first" >&2
		exit 1
	fi
done

# vm_request <name> <group> <vcpus> <memory> [vgpu=<n>] [in:<host label key>=<v1>,<v2>...]
#            [not-hosts=<node>,<node>...] [apart] [together] [<host label key>=<value> (nodeSelector)]...
# in: and not-hosts= become required node affinity (matchExpressions In / matchFields metadata.name NotIn).
# apart becomes required pod anti-affinity on kubernetes.io/hostname against the VMs of the same vm-group;
# together, required pod affinity on kubernetes.io/hostname with them.
vm_request() {
	local name=$1 group=$2 cpus=$3 mem=$4
	shift 4
	local extra="" limits="" affinity="" anti="" together="" arg
	for arg in "$@"; do
		case "$arg" in
		vgpu=*)
			limits="
      limits:
        nvidia.com/gpu: \"${arg#vgpu=}\""
			;;
		in:*)
			arg=${arg#in:}
			affinity="matchExpressions: [{key: vmware.elotl.co/${arg%%=*}, operator: In, values: [${arg#*=}]}]"
			;;
		not-hosts=*)
			# The API server allows one value per matchFields requirement; requirements in a term are ANDed.
			local host fields=""
			arg=${arg#not-hosts=}
			for host in ${arg//,/ }; do fields+="${fields:+, }{key: metadata.name, operator: NotIn, values: [${host}]}"; done
			affinity="matchFields: [${fields}]"
			;;
		apart)
			anti="
    podAntiAffinity:
      requiredDuringSchedulingIgnoredDuringExecution:
      - topologyKey: kubernetes.io/hostname
        labelSelector:
          matchLabels: {vm-group: ${group}}"
			;;
		together)
			together="
    podAffinity:
      requiredDuringSchedulingIgnoredDuringExecution:
      - topologyKey: kubernetes.io/hostname
        labelSelector:
          matchLabels: {vm-group: ${group}}"
			;;
		*)
			extra+="
    vmware.elotl.co/${arg%%=*}: \"${arg#*=}\""
			;;
		esac
	done
	[ -z "$affinity" ] || affinity="
    nodeAffinity:
      requiredDuringSchedulingIgnoredDuringExecution:
        nodeSelectorTerms:
        - ${affinity}"
	[ -z "$affinity$anti$together" ] || affinity="
  affinity:${affinity}${anti}${together}"
	cat <<EOF
apiVersion: v1
kind: Pod
metadata:
  name: ${name}
  namespace: ${VM_REQUEST_NAMESPACE}
  labels:
    vmware.elotl.co/vm-request: "true"
    vm-group: ${group}
spec:
  nodeSelector:
    vmware.elotl.co/esxi-host: "true"${extra}${affinity}
  tolerations:
  - key: kwok.x-k8s.io/node
    operator: Exists
    effect: NoSchedule
  containers:
  - name: vm
    image: registry.k8s.io/pause:3.9
    resources:
      requests:
        cpu: "${cpus}"
        memory: ${mem}${limits}
---
EOF
}

target_of() {
	knova -n "$VM_REQUEST_NAMESPACE" get pod "$1" -o jsonpath='{.metadata.labels.nova\.elotl\.co/target-cluster}' 2>/dev/null || true
}

# The shadow cluster the VM for request $1 is running in (placeholder pod present), or "none".
vm_location() {
	local vm_label="${VM_REQUEST_NAMESPACE}-$1" cluster kc
	for cluster in "$NOVA_CLUSTER_1" "$NOVA_CLUSTER_2"; do
		kc=$(kubectl_for_cluster "$cluster")
		if [ -n "$($kc -n "$PLACEHOLDER_NAMESPACE" get pod -l "vmware.elotl.co/vm-name=${vm_label}" -o name 2>/dev/null)" ]; then
			echo "$cluster"
			return
		fi
	done
	echo none
}

vm_host() {
	local kc
	kc=$(kubectl_for_cluster "$1") || return 0
	$kc -n "$PLACEHOLDER_NAMESPACE" get pod -l "vmware.elotl.co/vm-name=${VM_REQUEST_NAMESPACE}-$2" \
		-o jsonpath='{.items[0].spec.nodeName}' 2>/dev/null || true
}

# Free ESXi-host cpu (millicores) per cluster at the start; plain variables, as macOS ships bash 3.2.
BASELINE_1="" BASELINE_2=""
record_baseline() {
	BASELINE_1=$(esxi_available_millicpu "$NOVA_CLUSTER_1")
	BASELINE_2=$(esxi_available_millicpu "$NOVA_CLUSTER_2")
}

# Wait until Nova's view of free capacity is back to the baseline, so each scenario starts from the same fleet.
wait_for_baseline() {
	local c want deadline=$((SECONDS + 120))
	for c in "$NOVA_CLUSTER_1" "$NOVA_CLUSTER_2"; do
		want=$BASELINE_1
		[ "$c" = "$NOVA_CLUSTER_2" ] && want=$BASELINE_2
		while [ "$(esxi_available_millicpu "$c")" != "$want" ]; do
			if [ $SECONDS -ge $deadline ]; then
				echo "Warning: $c free cpu is $(esxi_available_millicpu "$c")m, baseline ${want}m" >&2
				return
			fi
			sleep 3
		done
	done
}

cleanup() {
	local manifest=$1
	[ "$KEEP" = 1 ] && return
	echo "$manifest" | knova delete --ignore-not-found --wait=false -f - >/dev/null || true
	wait_for_baseline
}

failures=0

# SECONDS when the last scenario's requests were decided; capacity reservations run from about then.
LAST_DECISION=0
RESERVATION_TTL=$(scheduler_capacity_reservation_ttl)

# Seconds in a Go duration such as 90s, 2m or 1m30s (0 if it is empty or has other units).
duration_seconds() {
	local d=$1 total=0
	while [[ $d =~ ^([0-9]+)([hms])(.*)$ ]]; do
		case ${BASH_REMATCH[2]} in
		h) total=$((total + BASH_REMATCH[1] * 3600)) ;;
		m) total=$((total + BASH_REMATCH[1] * 60)) ;;
		s) total=$((total + BASH_REMATCH[1])) ;;
		esac
		d=${BASH_REMATCH[3]}
	done
	[ -z "$d" ] && echo "$total" || echo 0
}

# Wait until capacity reserved for the previous scenario has expired. A reservation outlives its deleted VM
# (see "Capacity lag" in README.md), and Nova fits reserved VMs onto GPU hosts first, so their vCPUs can hide
# a host's free vGPUs. Likewise, reservations can fill the one host a host-constrained request may use.
wait_for_reservations() {
	capacity_reservations_enabled "$RESERVATION_TTL" || return 0
	local left=$((LAST_DECISION + $(duration_seconds "$RESERVATION_TTL") + 5 - SECONDS))
	if [ "$left" -gt 0 ]; then
		echo "--- waiting ${left}s for capacity reservations (TTL ${RESERVATION_TTL}) to expire"
		sleep "$left"
	fi
}

# run_scenario <name> <expected cluster[:host|:distinct|:same]|none> <request specs...>; each spec is
# vm_request's arguments. With :host, each VM must also run on that ESXi host (shadow Node name); with :distinct,
# the VMs must run on different hosts; with :same, all on one host.
run_scenario() {
	local scenario=$1 expected=${2%%:*} want_host=""
	[[ $2 == *:* ]] && want_host=${2#*:}
	local distinct=0 same=0 seen_hosts=" " first_host=""
	[ "$want_host" = distinct ] && distinct=1 && want_host=""
	[ "$want_host" = same ] && same=1 && want_host=""
	shift 2
	local manifest="" names=() spec
	for spec in "$@"; do
		# shellcheck disable=SC2086
		manifest+=$(vm_request $spec)$'\n'
		names+=("${spec%% *}")
	done
	echo "=== ${scenario}: ${#names[@]} VM request(s) [$(printf '%s; ' "$@")] expecting: ${expected}"
	echo "$manifest" | knova apply -f - >/dev/null

	local deadline=$((SECONDS + WAIT_SECONDS)) n got ok
	while [ $SECONDS -lt $deadline ]; do
		ok=1
		for n in "${names[@]}"; do
			got=$(target_of "$n")
			if [ "$expected" = none ]; then
				[ -z "$got" ] || ok=0
			elif [ "$got" != "$expected" ] || [ "$(vm_location "$n")" != "$expected" ]; then
				ok=0
			fi
		done
		# For "none", wait out the whole window; otherwise stop once every VM is running where expected.
		if [ "$expected" != none ] && [ $ok = 1 ]; then break; fi
		sleep 3
	done
	LAST_DECISION=$SECONDS

	for n in "${names[@]}"; do
		got=$(target_of "$n")
		local loc host shared=0 apart=0
		loc=$(vm_location "$n")
		host=$(vm_host "$loc" "$n")
		if [ $distinct = 1 ] && [ -n "$host" ]; then
			[[ $seen_hosts == *" $host "* ]] && shared=1
			seen_hosts+="$host "
		fi
		if [ $same = 1 ] && [ -n "$host" ]; then
			[ -z "$first_host" ] && first_host=$host
			[ "$host" != "$first_host" ] && apart=1
		fi
		if [ $shared = 1 ]; then
			echo "FAIL: ${n}: VM running in ${loc} on ${host}, which already runs another VM of this scenario"
			failures=$((failures + 1))
		elif [ $apart = 1 ]; then
			echo "FAIL: ${n}: VM running in ${loc} on ${host}, not on ${first_host} with the other VMs of this scenario"
			failures=$((failures + 1))
		elif { [ "$expected" = none ] && [ -z "$got" ] && [ "$loc" = none ]; } ||
			{ [ "$got" = "$expected" ] && [ "$loc" = "$expected" ] && { [ -z "$want_host" ] || [ "$host" = "$want_host" ]; }; }; then
			echo "PASS: ${n}: Nova chose ${got:-nothing}; VM running in ${loc}${host:+ on }${host}"
		else
			echo "FAIL: ${n}: expected ${expected}${want_host:+ on }${want_host}; Nova chose ${got:-nothing}," \
				"VM running in ${loc}${host:+ on }${host}"
			failures=$((failures + 1))
		fi
	done
	local kc over
	for kc in kw1 kw2; do
		over=$(overcommitted_hosts "$kc")
		if [ -n "$over" ]; then
			echo "FAIL: over-committed ESXi host(s) (requested/allocatable): ${over//$'\n'/, }"
			failures=$((failures + 1))
		fi
	done
	cleanup "$manifest"
}

# Submit independent requests at once and report where they went. Over-commit fails only when the nova-scheduler
# reserves capacity for its recent decisions (--capacity-reservation-ttl); otherwise it is reported.
run_burst() {
	local count=4 cpus=6 manifest="" names=() i ttl
	ttl=$(scheduler_capacity_reservation_ttl)
	for i in $(seq 1 $count); do
		manifest+=$(vm_request "burst-$i" "burst-$i" "$cpus" 16Gi)$'\n'
		names+=("burst-$i")
	done
	local fit1=$(($(esxi_available_millicpu "$NOVA_CLUSTER_1") / 1000 / cpus))
	echo "=== burst: ${count} independent ${cpus}-vCPU VM requests at once (workload-1 has room for about ${fit1};" \
		"capacity reservation TTL: ${ttl:-none})"
	echo "$manifest" | knova apply -f - >/dev/null

	local deadline=$((SECONDS + WAIT_SECONDS)) n decided
	while [ $SECONDS -lt $deadline ]; do
		decided=0
		for n in "${names[@]}"; do [ -n "$(target_of "$n")" ] && decided=$((decided + 1)); done
		[ $decided -eq $count ] && break
		sleep 3
	done
	sleep 10 # let the placer act on the decisions

	local on1=0
	for n in "${names[@]}"; do
		local got loc
		got=$(target_of "$n")
		loc=$(vm_location "$n")
		[ "$got" = "$NOVA_CLUSTER_1" ] && on1=$((on1 + 1))
		echo "      ${n}: Nova chose ${got:-nothing}; VM running in ${loc}"
	done
	if [ $on1 -gt "$fit1" ] && capacity_reservations_enabled "$ttl"; then
		echo "FAIL: ${on1} requests sent to ${NOVA_CLUSTER_1}, which only had room for ${fit1}, despite capacity reservations"
		failures=$((failures + 1))
	elif [ $on1 -gt "$fit1" ]; then
		echo "OBSERVED: ${on1} requests sent to ${NOVA_CLUSTER_1}, which only had room for ${fit1}: Nova decided them before"
		echo "          the earlier ones reached Cluster.status. The placer refuses the extra VM(s) (see placer.log)."
	else
		echo "OBSERVED: no over-commit (${on1} sent to ${NOVA_CLUSTER_1}, room for ${fit1})."
	fi
	local over
	over=$(overcommitted_hosts kw1)$(overcommitted_hosts kw2)
	if [ -n "$over" ]; then
		echo "FAIL: placer over-committed ESXi host(s): ${over}"
		failures=$((failures + 1))
	fi
	cleanup "$manifest"
}

record_baseline
echo "--- baseline free vCPU on ESXi hosts: ${NOVA_CLUSTER_1}=$((BASELINE_1 / 1000)) ${NOVA_CLUSTER_2}=$((BASELINE_2 / 1000))"

run_scenario small "$NOVA_CLUSTER_1" "small small 2 8Gi"
run_scenario wide "$NOVA_CLUSTER_2" "wide wide 10 16Gi"
wait_for_reservations
run_scenario gpu "$NOVA_CLUSTER_2:dc0-c1-h0" "gpu gpu 2 8Gi gpu=a100"
wait_for_reservations
run_scenario affinity "$NOVA_CLUSTER_2:dc0-c1-h0" "affinity affinity 2 8Gi in:gpu=a100,h100"
run_scenario avoid "$NOVA_CLUSTER_2" "avoid avoid 2 8Gi not-hosts=dc0-c0-h0,dc0-c0-h1"
run_scenario huge none "huge huge 14 16Gi"
run_scenario spread3 "$NOVA_CLUSTER_2:distinct" "spread3-a spread3 2 8Gi apart" "spread3-b spread3 2 8Gi apart" \
	"spread3-c spread3 2 8Gi apart"
run_scenario pack3 "$NOVA_CLUSTER_1" "pack3-a pack3 2 8Gi" "pack3-b pack3 2 8Gi" "pack3-c pack3 2 8Gi"
run_scenario app3 "$NOVA_CLUSTER_2" "app3-a app3 6 16Gi" "app3-b app3 6 16Gi" "app3-c app3 6 16Gi"
# together3 needs a whole workload-2 host's free vCPU, which earlier reservations may cover.
wait_for_reservations
run_scenario together3 "$NOVA_CLUSTER_2:same" "together3-a together3 4 8Gi together" \
	"together3-b together3 4 8Gi together" "together3-c together3 4 8Gi together"
run_scenario loose3 "$NOVA_CLUSTER_1" "loose3-a loose3 4 8Gi" "loose3-b loose3 4 8Gi" "loose3-c loose3 4 8Gi"
wait_for_reservations
run_scenario vgpu1 "$NOVA_CLUSTER_1" "vgpu1 vgpu1 2 8Gi vgpu=1"
wait_for_reservations
run_scenario vgpu2 "$NOVA_CLUSTER_2" "vgpu2 vgpu2 2 8Gi vgpu=2"
wait_for_reservations
run_scenario vgpuapp "$NOVA_CLUSTER_2" "vgpuapp-a vgpuapp 2 8Gi vgpu=1" "vgpuapp-b vgpuapp 2 8Gi vgpu=1"
[ "${VMWARE_DRS_SKIP_BURST:-0}" = 1 ] || run_burst

if [ "$failures" -gt 0 ]; then
	echo "${failures} check(s) failed. Logs: ${VMWARE_DRS_STATE_DIR}/*.log; Nova: knova get schedulegroups; nova-scheduler logs"
	exit 1
fi
echo "all scenarios passed"
