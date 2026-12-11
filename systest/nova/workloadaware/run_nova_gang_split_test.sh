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
# Check that Nova does not split a gang across clusters, on a fleet set up with ./setup_workloadaware.sh. Each cluster
# would get only part of the gang and an unchanged minCount, so no cluster could ever schedule its part.
#
#   1. under a spread policy with spreadMode Divide, a gang is not placed and its ScheduleGroup gets a warning event,
#      while an ordinary Job under the same policy is still divided;
#   2. changing the policy to Duplicate places a complete copy of the gang on each cluster, and each copy is scheduled;
#   3. with --multi-cluster-capacity, a gang too big for one cluster is not placed, while an ordinary Job of the same
#      size is still split across clusters. This step restarts nova-scheduler with the flag, then restores it.
#
# Options (environment variables):
#   WAS_WAIT_SECONDS  how long to wait for each step   (default: 120)
#   WAS_KEEP=1        leave the test objects in place

set -euo pipefail
source "$(dirname "${BASH_SOURCE[0]}")/common.sh"

WAS_WAIT_SECONDS="${WAS_WAIT_SECONDS:-120}"
ns_spread=was-split-spread
ns_capacity=was-split-capacity
failures=0

pass() { echo "PASS: $*"; }
fail() {
	echo "FAIL: $*"
	failures=$((failures + 1))
}

# wait_for <description> <command...>: retries the command until it succeeds or WAS_WAIT_SECONDS elapse.
wait_for() {
	local description=$1
	shift
	local deadline=$((SECONDS + WAS_WAIT_SECONDS))
	until "$@"; do
		if [ $SECONDS -ge $deadline ]; then
			echo "timed out after ${WAS_WAIT_SECONDS}s waiting for ${description}"
			return 1
		fi
		sleep 3
	done
}

kc() { kubectl --kubeconfig "$(kind_kubeconfig "$1")" "${@:2}"; }

job_on() { kc "$1" -n "$2" get "job/$3" >/dev/null 2>&1; }
job_on_any() { job_on "$NOVA_WORKLOAD_CLUSTER_1" "$1" "$2" || job_on "$NOVA_WORKLOAD_CLUSTER_2" "$1" "$2"; }
parallelism_on() { kc "$1" -n "$2" get "job/$3" -o jsonpath='{.spec.parallelism}' 2>/dev/null; }
# The Job's parallelism on each cluster, sorted, such as "2 2".
split_of() {
	{
		parallelism_on "$NOVA_WORKLOAD_CLUSTER_1" "$1" "$2" || true
		echo
		parallelism_on "$NOVA_WORKLOAD_CLUSTER_2" "$1" "$2" || true
		echo
	} | sed '/^$/d' | sort -n | xargs
}
has_split() { [ "$(split_of "$1" "$2")" = "$3" ]; }
scheduled_pods_on() {
	kc "$1" -n "$2" get pods -l "job-name=$3" -o json |
		jq '[.items[] | select(any(.status.conditions[]?; .type == "PodScheduled" and .status == "True"))] | length'
}
all_scheduled_on() { [ "$(scheduled_pods_on "$1" "$2" "$3")" = "$4" ]; }

# Prints where each cluster has the Job and how many of its pods are scheduled.
show_placement() {
	local ns=$1 name=$2 cluster
	for cluster in "$NOVA_WORKLOAD_CLUSTER_1" "$NOVA_WORKLOAD_CLUSTER_2"; do
		if job_on "$cluster" "$ns" "$name"; then
			echo "    ${cluster}: parallelism $(parallelism_on "$cluster" "$ns" "$name"), $(scheduled_pods_on "$cluster" "$ns" "$name") pod(s) scheduled"
		else
			echo "    ${cluster}: no Job"
		fi
	done
}

group_warned() {
	knova get events -A --field-selector reason=SchedulingFailed -o json |
		jq -e --arg text "$1" '[.items[] | select(.note // .message // "" | contains($text))] | length > 0' >/dev/null
}

policy_manifest() {
	local name=$1 ns=$2 spread_constraints=$3
	cat <<EOF
apiVersion: policy.elotl.co/v1alpha1
kind: SchedulePolicy
metadata:
  name: ${name}
spec:
  namespaceSelector:
    matchLabels:
      kubernetes.io/metadata.name: ${ns}
  groupBy:
    labelKey: was-group
${spread_constraints}
  clusterSelector:
    matchExpressions:
      - key: kubernetes.io/metadata.name
        operator: In
        values: [kind-${NOVA_WORKLOAD_CLUSTER_1}, kind-${NOVA_WORKLOAD_CLUSTER_2}]
  resourceSelectors:
    labelSelectors:
      - matchLabels:
          was-nova: "yes"
EOF
}

spread_mode() {
	cat <<EOF
  spreadConstraints:
    topologyKey: kubernetes.io/metadata.name
    spreadMode: $1
EOF
}

job_manifest() {
	local ns=$1 name=$2 count=$3 cpu=$4 scheduling_group=$5
	cat <<EOF
apiVersion: batch/v1
kind: Job
metadata:
  name: ${name}
  namespace: ${ns}
  labels: {was-nova: "yes", was-group: ${name}}
spec:
  parallelism: ${count}
  completions: ${count}
  template:
    spec:
      restartPolicy: Never
${scheduling_group}
      containers:
      - name: c
        image: registry.k8s.io/pause:3.10
        resources:
          requests:
            cpu: ${cpu}
EOF
}

gang_manifest() {
	local ns=$1 name=$2 count=$3 cpu=$4
	cat <<EOF
apiVersion: scheduling.k8s.io/v1beta1
kind: PodGroup
metadata:
  name: ${name}
  namespace: ${ns}
  labels: {was-nova: "yes", was-group: ${name}}
spec:
  schedulingPolicy:
    gang:
      minCount: ${count}
---
EOF
	job_manifest "$ns" "$name" "$count" "$cpu" "      schedulingGroup:
        podGroupName: ${name}"
}

create_namespace_everywhere() {
	# Nova would place a labeled namespace on one cluster only, so the test creates it on both directly.
	knova create namespace "$1" >/dev/null
	kc "$NOVA_WORKLOAD_CLUSTER_1" create namespace "$1" >/dev/null
	kc "$NOVA_WORKLOAD_CLUSTER_2" create namespace "$1" >/dev/null
}

saved_scheduler=""

# Restarts nova-scheduler with --multi-cluster-capacity=true. Its flags are in the shell command that starts it.
enable_multi_cluster_capacity() {
	saved_scheduler=$(kcp -n "$NOVA_NAMESPACE" get deployment nova-scheduler -o json)
	echo "$saved_scheduler" |
		jq '.spec.template.spec.containers |= map(
			if .name == "scheduler" then
				.command |= map(sub("/nova-scheduler "; "/nova-scheduler --multi-cluster-capacity=true "))
			else . end)' |
		kcp replace -f - >/dev/null
	kcp -n "$NOVA_NAMESPACE" rollout status deployment nova-scheduler --timeout=300s >/dev/null
}

restore_scheduler() {
	[ -n "$saved_scheduler" ] || return 0
	echo "$saved_scheduler" |
		jq 'del(.metadata.resourceVersion, .metadata.uid, .metadata.generation, .metadata.creationTimestamp, .status)' |
		kcp replace -f - >/dev/null
	kcp -n "$NOVA_NAMESPACE" rollout status deployment nova-scheduler --timeout=300s >/dev/null
	saved_scheduler=""
}

cleanup() {
	knova delete schedulepolicy was-split-spread was-split-capacity --ignore-not-found --wait=false >/dev/null 2>&1 || true
	knova delete namespace "$ns_spread" "$ns_capacity" --ignore-not-found --wait=false >/dev/null 2>&1 || true
	kc "$NOVA_WORKLOAD_CLUSTER_1" delete namespace "$ns_spread" "$ns_capacity" --ignore-not-found --wait=false >/dev/null 2>&1 || true
	kc "$NOVA_WORKLOAD_CLUSTER_2" delete namespace "$ns_spread" "$ns_capacity" --ignore-not-found --wait=false >/dev/null 2>&1 || true
}
namespaces_gone() {
	local cluster
	! knova get namespace "$ns_spread" "$ns_capacity" -o name 2>/dev/null | grep -q . || return 1
	for cluster in "$NOVA_WORKLOAD_CLUSTER_1" "$NOVA_WORKLOAD_CLUSTER_2"; do
		! kc "$cluster" get namespace "$ns_spread" "$ns_capacity" -o name 2>/dev/null | grep -q . || return 1
	done
}

cleanup
wait_for "earlier test namespaces to be gone" namespaces_gone

echo "=== A gang and an ordinary Job under a spread policy with spreadMode Divide"
create_namespace_everywhere "$ns_spread"
policy_manifest was-split-spread "$ns_spread" "$(spread_mode Divide)" | knova apply -f - >/dev/null
gang_manifest "$ns_spread" spread-gang 4 10m | knova apply -f - >/dev/null
job_manifest "$ns_spread" spread-plain 4 10m "" | knova apply -f - >/dev/null

if wait_for "the ordinary Job to be divided 2+2" has_split "$ns_spread" spread-plain "2 2"; then
	pass "ordinary Job divided 2+2"
else
	fail "ordinary Job not divided 2+2: $(split_of "$ns_spread" spread-plain)"
fi
if wait_for "a warning about the gang" group_warned "spreadMode Divide"; then
	pass "warning event raised"
else
	fail "no warning event raised"
fi
if job_on_any "$ns_spread" spread-gang; then
	fail "gang was split across clusters:"
	sleep 20 # let the scheduler act on each part, to show that none can run
	show_placement "$ns_spread" spread-gang
else
	pass "gang was not placed"
fi

echo "=== The same policy changed to spreadMode Duplicate"
started=$SECONDS
policy_manifest was-split-spread "$ns_spread" "$(spread_mode Duplicate)" | knova apply -f - >/dev/null
if wait_for "a complete copy of the gang on each cluster" has_split "$ns_spread" spread-gang "4 4"; then
	pass "a complete copy of the gang is on each cluster, $((SECONDS - started))s after the policy changed"
else
	fail "gang is not on each cluster: $(split_of "$ns_spread" spread-gang)"
fi
for cluster in "$NOVA_WORKLOAD_CLUSTER_1" "$NOVA_WORKLOAD_CLUSTER_2"; do
	if wait_for "all of the gang's pods on ${cluster}" all_scheduled_on "$cluster" "$ns_spread" spread-gang 4; then
		pass "all 4 of the gang's pods scheduled on ${cluster}"
	else
		fail "the gang's pods are not all scheduled on ${cluster}"
		show_placement "$ns_spread" spread-gang
	fi
done

echo "=== --multi-cluster-capacity, with pods that fit one to a node, more than one cluster can hold"
# 60% of a node's CPU, so that no node holds two of these pods.
node_cpu=$(kc "$NOVA_WORKLOAD_CLUSTER_1" get nodes -l '!node-role.kubernetes.io/control-plane' -o json |
	jq -r '[.items[].status.allocatable.cpu | if endswith("m") then (rtrimstr("m") | tonumber) else (tonumber * 1000) end] | min')
big_cpu="$((node_cpu * 6 / 10))m"
# 3 worker nodes per cluster hold 3 of them each, so this takes both clusters.
big_count=6
enable_multi_cluster_capacity
trap 'restore_scheduler || true; rm -rf "$SCRATCH_DIR"' EXIT
create_namespace_everywhere "$ns_capacity"
policy_manifest was-split-capacity "$ns_capacity" "" | knova apply -f - >/dev/null

gang_manifest "$ns_capacity" capacity-gang "$big_count" "$big_cpu" | knova apply -f - >/dev/null
if wait_for "a warning about the gang" group_warned "group policy was-split-capacity does not fit in any cluster"; then
	pass "warning event raised"
else
	fail "no warning event raised"
fi
if job_on_any "$ns_capacity" capacity-gang; then
	fail "gang was split across clusters:"
	sleep 20 # let the scheduler act on each part, to show that none can run
	show_placement "$ns_capacity" capacity-gang
else
	pass "gang was not placed"
fi
knova -n "$ns_capacity" delete job/capacity-gang podgroup/capacity-gang --ignore-not-found --wait=false >/dev/null

# The control: without this, the gang not being placed could only mean that the flag did nothing.
job_manifest "$ns_capacity" capacity-plain "$big_count" "$big_cpu" "" | knova apply -f - >/dev/null
is_split() {
	job_on "$NOVA_WORKLOAD_CLUSTER_1" "$ns_capacity" capacity-plain && job_on "$NOVA_WORKLOAD_CLUSTER_2" "$ns_capacity" capacity-plain
}
if wait_for "the ordinary Job to be split" is_split; then
	pass "ordinary Job split across clusters: $(split_of "$ns_capacity" capacity-plain)"
else
	fail "ordinary Job was not split"
fi

restore_scheduler
trap 'rm -rf "$SCRATCH_DIR"' EXIT

if [ "${WAS_KEEP:-0}" != 1 ]; then
	echo "=== Deleting through Nova"
	cleanup
	if wait_for "namespaces to be deleted" namespaces_gone; then
		pass "namespaces deleted"
	else
		fail "namespaces stuck"
	fi
fi

echo
if [ "$failures" -gt 0 ]; then
	echo "${failures} check(s) failed"
	exit 1
fi
echo "All checks passed."
