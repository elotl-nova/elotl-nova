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
# Check that a gang placed through Nova works, on an environment set up by setup_workloadaware.sh. A Workload, a
# PodGroup and a Job whose pods join the group are created on the Nova control plane, with a policy that groups them:
#
#   1. they are all placed on one workload cluster, with the Workload and PodGroup there no later than the Job;
#   2. the gang gets scheduled, and the placement does not move;
#   3. deleting them on the control plane removes them from the workload cluster, with no PodGroup left stuck.
#
# It then creates, directly on a workload cluster, a complete gang that cannot fit, and prints the conditions it reports.
# This is information for designing Nova's reschedule trigger, so it does not affect the result.
#
# Options (environment variables):
#   WAS_GANG_SIZE     gang minCount and Job parallelism               (default: 4)
#   WAS_WAIT_SECONDS  how long to wait for each step                  (default: 120)
#   WAS_KEEP=1        leave the test objects in place

set -euo pipefail
source "$(dirname "${BASH_SOURCE[0]}")/common.sh"

WAS_GANG_SIZE="${WAS_GANG_SIZE:-4}"
WAS_WAIT_SECONDS="${WAS_WAIT_SECONDS:-120}"
ns=was-nova
group=gang-through-nova
policy=was-nova-policy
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

# Prints the workload cluster that holds all of the gang's objects, if one does.
find_target_cluster() {
	local kc name
	for kc in "$NOVA_WORKLOAD_CLUSTER_1" "$NOVA_WORKLOAD_CLUSTER_2"; do
		if kubectl --kubeconfig "$(kind_kubeconfig "$kc")" -n "$ns" get "job/${group}" >/dev/null 2>&1; then
			echo "$kc"
			return 0
		fi
	done
	return 1
}

kt() { kubectl --kubeconfig "$(kind_kubeconfig "$target")" "$@"; }

target_has_job() { target=$(find_target_cluster); }
gang_scheduled() {
	[ "$(kt -n "$ns" get pods -l "job-name=${group}" -o jsonpath='{range .items[*]}{.spec.nodeName}{"\n"}{end}' | grep -c . || true)" -eq "$WAS_GANG_SIZE" ]
}
target_is_empty() {
	[ -z "$(kt -n "$ns" get "workloads.scheduling.k8s.io,podgroups.scheduling.k8s.io,jobs" -o name 2>/dev/null)" ]
}
cp_is_empty() {
	[ -z "$(knova -n "$ns" get "workloads.scheduling.k8s.io,podgroups.scheduling.k8s.io,jobs" -o name 2>/dev/null)" ]
}

print_conditions() {
	local kc=$1 namespace=$2
	echo "    PodGroup conditions:"
	$kc -n "$namespace" get podgroups.scheduling.k8s.io -o json |
		jq -r '.items[] | .metadata.name as $n | (.status.conditions // [])[] | "      \($n): \(.type)=\(.status) reason=\(.reason) \(.message)"'
	echo "    Pod conditions:"
	$kc -n "$namespace" get pods -o json |
		jq -r '.items[] | .metadata.name as $n | if (.status.conditions // []) == [] then "      \($n): none (phase \(.status.phase))" else (.status.conditions[] | select(.type == "PodScheduled") | "      \($n): \(.type)=\(.status) reason=\(.reason) \(.message)") end'
}

cleanup_nova() {
	knova delete "schedulepolicy/${policy}" --ignore-not-found --wait=false >/dev/null 2>&1 || true
	knova delete namespace "$ns" --ignore-not-found --wait=false >/dev/null 2>&1 || true
}

gang_manifest() {
	cat <<EOF
apiVersion: scheduling.k8s.io/v1beta1
kind: Workload
metadata:
  name: ${group}
  namespace: ${ns}
  labels: {was-nova: "yes", was-group: ${group}}
spec:
  podGroupTemplates:
  - name: workers
    schedulingPolicy:
      gang:
        minCount: ${WAS_GANG_SIZE}
---
apiVersion: scheduling.k8s.io/v1beta1
kind: PodGroup
metadata:
  name: ${group}
  namespace: ${ns}
  labels: {was-nova: "yes", was-group: ${group}}
spec:
  workloadRef:
    workloadName: ${group}
    templateName: workers
  schedulingPolicy:
    gang:
      minCount: ${WAS_GANG_SIZE}
---
apiVersion: batch/v1
kind: Job
metadata:
  name: ${group}
  namespace: ${ns}
  labels: {was-nova: "yes", was-group: ${group}}
spec:
  parallelism: ${WAS_GANG_SIZE}
  completions: ${WAS_GANG_SIZE}
  template:
    spec:
      restartPolicy: Never
      schedulingGroup:
        podGroupName: ${group}
      containers:
      - name: c
        image: registry.k8s.io/pause:3.10
        resources:
          requests:
            cpu: 10m
EOF
}

policy_manifest() {
	cat <<EOF
apiVersion: policy.elotl.co/v1alpha1
kind: SchedulePolicy
metadata:
  name: ${policy}
spec:
  namespaceSelector:
    matchLabels:
      kubernetes.io/metadata.name: ${ns}
  groupBy:
    labelKey: was-group
  orderedClusterSelector:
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

echo "=== Placing a Workload, PodGroup and Job through Nova"
cleanup_nova
wait_for "namespace ${ns} to be gone from the control plane" bash -c "! kubectl --kubeconfig '$NOVA_KUBECONFIG' get namespace '$ns' >/dev/null 2>&1"
# Nova does not create a workload's namespace on the target cluster unless the namespace is placed too.
knova create namespace "$ns" >/dev/null
knova label namespace "$ns" was-nova=yes "was-group=${group}" >/dev/null
policy_manifest | knova apply -f - >/dev/null
gang_manifest | knova apply -f - >/dev/null

# The API server drops fields whose feature gate is off, which would quietly turn the gang into ordinary pods.
if [ "$(knova -n "$ns" get "job/${group}" -o jsonpath='{.spec.template.spec.schedulingGroup.podGroupName}')" = "$group" ]; then
	pass "control plane kept the Job's schedulingGroup"
else
	fail "control plane dropped the Job's schedulingGroup"
fi

target=""
if ! wait_for "Nova to place the Job" target_has_job; then
	fail "Nova did not place the group"
	knova -n "$ns" get "workloads.scheduling.k8s.io,podgroups.scheduling.k8s.io,jobs" --show-labels || true
	[ "${WAS_KEEP:-0}" = 1 ] || cleanup_nova
	echo "${failures} check(s) failed"
	exit 1
fi
pass "Nova placed the Job on ${target}"

for kind in workloads.scheduling.k8s.io podgroups.scheduling.k8s.io; do
	if kt -n "$ns" get "${kind}/${group}" >/dev/null 2>&1; then
		pass "${kind} is on ${target} with the Job"
	else
		fail "${kind} is not on ${target}"
	fi
done

# Timestamps have one-second resolution, so this catches the wrong order only when the objects land a second apart.
job_created=$(kt -n "$ns" get "job/${group}" -o jsonpath='{.metadata.creationTimestamp}')
pg_created=$(kt -n "$ns" get "podgroups.scheduling.k8s.io/${group}" -o jsonpath='{.metadata.creationTimestamp}')
if [[ -n "$pg_created" && ! "$pg_created" > "$job_created" ]]; then
	pass "PodGroup (${pg_created}) was created no later than the Job (${job_created})"
else
	fail "PodGroup (${pg_created:-missing}) was created after the Job (${job_created})"
fi

echo "=== Waiting for the gang to be scheduled on ${target}"
if wait_for "${WAS_GANG_SIZE} scheduled pods" gang_scheduled; then
	pass "gang scheduled"
else
	fail "gang not scheduled"
fi
print_conditions kt "$ns"

sleep 30
if [ "$(find_target_cluster || true)" = "$target" ]; then
	pass "placement stayed on ${target}"
else
	fail "placement moved from ${target}"
fi

echo "    Objects on the control plane:"
knova -n "$ns" get "workloads.scheduling.k8s.io,podgroups.scheduling.k8s.io,jobs" -o custom-columns='KIND:.kind,NAME:.metadata.name,TARGET:.metadata.labels.nova\.elotl\.co/target-cluster,FINALIZERS:.metadata.finalizers' || true

if [ "${WAS_KEEP:-0}" != 1 ]; then
	echo "=== Deleting through Nova"
	knova -n "$ns" delete "job/${group}" --cascade=background --wait=false >/dev/null
	knova -n "$ns" delete "podgroups.scheduling.k8s.io/${group}" --wait=false >/dev/null
	knova -n "$ns" delete "workloads.scheduling.k8s.io/${group}" --wait=false >/dev/null
	if wait_for "objects to leave the control plane" cp_is_empty; then
		pass "objects deleted from the control plane"
	else
		fail "objects stuck on the control plane"
		knova -n "$ns" get podgroups.scheduling.k8s.io -o yaml || true
	fi
	if wait_for "objects to leave ${target}" target_is_empty; then
		pass "objects removed from ${target}"
	else
		fail "objects left on ${target}"
		kt -n "$ns" get "workloads.scheduling.k8s.io,podgroups.scheduling.k8s.io,jobs" || true
	fi
fi

echo "=== For information: a complete gang that cannot fit, created directly on ${NOVA_WORKLOAD_CLUSTER_1}"
info_ns=was-nofit
target="$NOVA_WORKLOAD_CLUSTER_1"
kt delete namespace "$info_ns" --ignore-not-found --wait >/dev/null
kt create namespace "$info_ns" >/dev/null
kt apply -f - >/dev/null <<EOF
apiVersion: scheduling.k8s.io/v1beta1
kind: PodGroup
metadata:
  name: nofit
  namespace: ${info_ns}
spec:
  schedulingPolicy:
    gang:
      minCount: 2
EOF
for i in 1 2; do
	kt apply -f - >/dev/null <<EOF
apiVersion: v1
kind: Pod
metadata:
  name: nofit-${i}
  namespace: ${info_ns}
spec:
  schedulingGroup:
    podGroupName: nofit
  containers:
  - name: c
    image: registry.k8s.io/pause:3.10
    resources:
      requests:
        cpu: "100000"
EOF
done
sleep 20
print_conditions kt "$info_ns"
[ "${WAS_KEEP:-0}" = 1 ] || kt delete namespace "$info_ns" --wait=false >/dev/null

[ "${WAS_KEEP:-0}" = 1 ] || cleanup_nova

if [ "$failures" -gt 0 ]; then
	echo "${failures} check(s) failed"
	exit 1
fi
echo "gang placed through Nova works"
