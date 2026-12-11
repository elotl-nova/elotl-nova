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
# Check that Nova only places gangs on clusters that support Workload-Aware Scheduling, on a fleet set up with
# WAS_UNSUPPORTED_CLUSTER=workload-2 ./setup_workloadaware.sh. Its policies prefer workload-2, so:
#
#   1. each agent reports whether its cluster supports it;
#   2. a gang goes to workload-1, because workload-2 cannot enforce it;
#   3. an ordinary Job with the same preference goes to workload-2, so only gangs are affected;
#   4. a gang whose policy allows only workload-2 is not placed, and its ScheduleGroup gets a warning event;
#   5. deleting everything through Nova leaves nothing behind.
#
# Options (environment variables):
#   WAS_WAIT_SECONDS  how long to wait for each step   (default: 120)
#   WAS_KEEP=1        leave the test objects in place

set -euo pipefail
source "$(dirname "${BASH_SOURCE[0]}")/common.sh"

WAS_WAIT_SECONDS="${WAS_WAIT_SECONDS:-120}"
supported_cluster="$NOVA_WORKLOAD_CLUSTER_1"
unsupported_cluster="$NOVA_WORKLOAD_CLUSTER_2"
# Nova names a kind cluster's Cluster object with this prefix.
supported_name="kind-${supported_cluster}"
unsupported_name="kind-${unsupported_cluster}"
ns_prefers=was-mixed-prefers
ns_only=was-mixed-only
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

cluster_reports() {
	[ "$(knova get "cluster/$1" -o jsonpath='{.status.workloadAwareSchedulingSupported}')" = "$2" ]
}
job_on() { kc "$1" -n "$2" get "job/$3" >/dev/null 2>&1; }
namespace_gone() { ! knova get namespace "$1" >/dev/null 2>&1; }

policy_manifest() {
	local name=$1 ns=$2 clusters=$3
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
  orderedClusterSelector:
    matchExpressions:
      - key: kubernetes.io/metadata.name
        operator: In
        values: [${clusters}]
  resourceSelectors:
    labelSelectors:
      - matchLabels:
          was-nova: "yes"
EOF
}

job_manifest() {
	local ns=$1 name=$2 scheduling_group=$3
	cat <<EOF
apiVersion: batch/v1
kind: Job
metadata:
  name: ${name}
  namespace: ${ns}
  labels: {was-nova: "yes", was-group: ${name}}
spec:
  parallelism: 2
  completions: 2
  template:
    spec:
      restartPolicy: Never
${scheduling_group}
      containers:
      - name: c
        image: registry.k8s.io/pause:3.10
        resources:
          requests:
            cpu: 10m
EOF
}

gang_manifest() {
	local ns=$1 name=$2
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
      minCount: 2
---
EOF
	job_manifest "$ns" "$name" "      schedulingGroup:
        podGroupName: ${name}"
}

cleanup() {
	knova delete schedulepolicy was-mixed-prefers was-mixed-only --ignore-not-found --wait=false >/dev/null 2>&1 || true
	knova delete namespace "$ns_prefers" "$ns_only" --ignore-not-found --wait=false >/dev/null 2>&1 || true
}

echo "=== What each agent reports"
if wait_for "${supported_name} to report support" cluster_reports "$supported_name" true; then
	pass "${supported_name} reports support"
else
	fail "${supported_name} does not report support"
fi
if cluster_reports "$unsupported_name" false; then
	pass "${unsupported_name} reports no support"
else
	fail "${unsupported_name} reports support; was the fleet set up with WAS_UNSUPPORTED_CLUSTER=${unsupported_cluster}?"
fi

cleanup
wait_for "earlier test namespaces to be gone" bash -c "! kubectl --kubeconfig '$NOVA_KUBECONFIG' get namespace '$ns_prefers' '$ns_only' -o name 2>/dev/null | grep -q ."

echo "=== A gang and an ordinary Job, with a policy that prefers ${unsupported_cluster}"
# Nova would place a labeled namespace on one cluster only, so the test creates it on both directly.
knova create namespace "$ns_prefers" >/dev/null
kc "$supported_cluster" create namespace "$ns_prefers" >/dev/null
kc "$unsupported_cluster" create namespace "$ns_prefers" >/dev/null
policy_manifest was-mixed-prefers "$ns_prefers" "${unsupported_name}, ${supported_name}" | knova apply -f - >/dev/null
gang_manifest "$ns_prefers" mixed-gang | knova apply -f - >/dev/null
job_manifest "$ns_prefers" mixed-plain "" | knova apply -f - >/dev/null

if wait_for "the gang to be placed" job_on "$supported_cluster" "$ns_prefers" mixed-gang; then
	pass "gang went to ${supported_cluster}"
else
	fail "gang did not reach ${supported_cluster}"
fi
if job_on "$unsupported_cluster" "$ns_prefers" mixed-gang; then
	fail "gang is on ${unsupported_cluster}"
else
	pass "gang is not on ${unsupported_cluster}"
fi
if wait_for "the ordinary Job to be placed" job_on "$unsupported_cluster" "$ns_prefers" mixed-plain; then
	pass "ordinary Job went to ${unsupported_cluster}"
else
	fail "ordinary Job did not reach ${unsupported_cluster}"
fi

echo "=== A gang whose policy allows only ${unsupported_cluster}"
knova create namespace "$ns_only" >/dev/null
kc "$unsupported_cluster" create namespace "$ns_only" >/dev/null
policy_manifest was-mixed-only "$ns_only" "${unsupported_name}" | knova apply -f - >/dev/null
gang_manifest "$ns_only" only-gang | knova apply -f - >/dev/null

group_warned() {
	knova get events -A --field-selector reason=SchedulingFailed -o json |
		jq -e '[.items[] | select(.note // .message // "" | contains("needs workload-aware scheduling"))] | length > 0' >/dev/null
}
if wait_for "a warning about the gang" group_warned; then
	pass "warning event raised"
	knova get events -A --field-selector reason=SchedulingFailed -o json |
		jq -r '.items[] | (.note // .message // "") | select(contains("needs workload-aware scheduling")) | "    " + .' | sort -u
else
	fail "no warning event raised"
fi
if job_on "$unsupported_cluster" "$ns_only" only-gang; then
	fail "gang was placed on ${unsupported_cluster}"
else
	pass "gang was not placed"
fi

if [ "${WAS_KEEP:-0}" != 1 ]; then
	echo "=== Deleting through Nova"
	cleanup
	if wait_for "namespaces to be deleted" bash -c "! kubectl --kubeconfig '$NOVA_KUBECONFIG' get namespace '$ns_prefers' '$ns_only' -o name 2>/dev/null | grep -q ."; then
		pass "namespaces deleted from the control plane"
	else
		fail "namespaces stuck on the control plane"
		knova get namespace "$ns_prefers" "$ns_only" -o yaml || true
	fi
	kc "$supported_cluster" delete namespace "$ns_prefers" --ignore-not-found --wait=false >/dev/null
	kc "$unsupported_cluster" delete namespace "$ns_prefers" "$ns_only" --ignore-not-found --wait=false >/dev/null
fi

if [ "$failures" -gt 0 ]; then
	echo "${failures} check(s) failed"
	exit 1
fi
echo "Nova keeps gangs off clusters without workload-aware scheduling"
