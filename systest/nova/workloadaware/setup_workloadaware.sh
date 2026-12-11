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
# Bring up a local Nova kind environment for exploring Kubernetes Workload-Aware Scheduling (Workload / PodGroup,
# gang and topology-aware scheduling): the usual cp + workload-1 + workload-2 kind clusters, but on a newer
# Kubernetes version with the Workload-Aware Scheduling feature gates and scheduling.k8s.io API versions enabled,
# and with 3 worker nodes per workload cluster.
#
# Nothing here changes the default Nova kind setup: the kind-cluster knobs used below (NOVA_E2E_K8S_VERSION,
# NOVA_KIND_WORKLOAD_WORKERS, NOVA_KIND_EXTRA_CLUSTER_CONFIG) are all opt-in environment variables.
#
# Steps:
#   1. create the kind clusters and install Nova (systest/nova/setup_e2e_test_novactl.sh), with kind-cluster-config.yaml
#      spliced into every cluster definition, and with the Nova chart's scheduler.workloadAwareScheduling values
#      enabled (through novactl's NOVA_WORKLOAD_AWARE_SCHEDULING* variables), so the Nova control plane's own
#      kube-apiserver and kube-controller-manager run the same Kubernetes version with the same feature gates and
#      runtime config;
#   2. check that scheduling.k8s.io Workload/PodGroup are served everywhere.
#
# Configuration (environment variables):
#   WAS_K8S_VERSION             Kubernetes version for kind nodes and the Nova apiserver   (default: v1.37.0)
#   WAS_KIND_CLUSTER_CONFIG     feature gates and runtime config of the kind clusters      (default: kind-cluster-config.yaml)
#   WAS_FEATURE_GATES, WAS_RUNTIME_CONFIG  the same for the Nova control plane            (default: beta features only)
#   NOVA_KIND_WORKLOAD_WORKERS  worker nodes per workload cluster                            (default: 3)
#   WAS_UNSUPPORTED_CLUSTER     workload cluster to create without the gates and runtime config, for testing a mixed
#                               fleet with run_nova_mixed_fleet_test.sh                      (default: none)
#   plus the usual setup_e2e_test_novactl.sh variables; defaults set here:
#     IMAGE_TAG=$(make get-nova-image-tag), SKIP_PRELOAD_TEST_IMAGES=true,
#     DOCKER_BUILD_EXTRA_ARGS=--platform=linux/arm64 on Apple Silicon.
#
# Tear down with ./systest/nova/teardown_kind_cluster.sh.

set -euo pipefail
source "$(dirname "${BASH_SOURCE[0]}")/common.sh"

setup_clusters() {
	local existing
	existing=$(kind get clusters 2>/dev/null | grep -xE "${K8S_HOSTING_CLUSTER}|${NOVA_WORKLOAD_CLUSTER_1}|${NOVA_WORKLOAD_CLUSTER_2}" || true)
	if [ -n "$existing" ]; then
		# setup_env_on_kind.sh silently reuses existing clusters, which would not have the feature gates.
		echo "Error: kind cluster(s) already exist: $(echo "$existing" | xargs)" >&2
		echo "       Run ./systest/nova/teardown_kind_cluster.sh first." >&2
		exit 1
	fi

	export NOVA_E2E_K8S_VERSION="$WAS_K8S_VERSION"
	export NOVA_KIND_WORKLOAD_WORKERS="${NOVA_KIND_WORKLOAD_WORKERS:-3}"
	export NOVA_KIND_EXTRA_CLUSTER_CONFIG="$WAS_KIND_CLUSTER_CONFIG"
	export NOVA_KIND_EXTRA_CONFIG_SKIP_CLUSTERS="${WAS_UNSUPPORTED_CLUSTER:-}"
	export SKIP_PRELOAD_TEST_IMAGES="${SKIP_PRELOAD_TEST_IMAGES:-true}"
	export NOVA_WORKLOAD_AWARE_SCHEDULING=true
	export NOVA_WORKLOAD_AWARE_SCHEDULING_MIN_K8S_VERSION="$WAS_K8S_VERSION"
	export NOVA_WORKLOAD_AWARE_SCHEDULING_FEATURE_GATES="$WAS_FEATURE_GATES"
	export NOVA_WORKLOAD_AWARE_SCHEDULING_RUNTIME_CONFIG="$WAS_RUNTIME_CONFIG"
	if [ -z "${IMAGE_TAG:-}" ]; then
		IMAGE_TAG=$(make -s -C "$REPO_ROOT" get-nova-image-tag)
		export IMAGE_TAG
	fi
	if [ -z "${DOCKER_BUILD_EXTRA_ARGS:-}" ] && [ "$(uname -m)" = arm64 ]; then
		export DOCKER_BUILD_EXTRA_ARGS=--platform=linux/arm64
	fi

	echo "--- creating kind clusters (Kubernetes ${WAS_K8S_VERSION}, ${NOVA_KIND_WORKLOAD_WORKERS} workers per workload cluster) and installing Nova ${IMAGE_TAG}"
	# setup_e2e_test_novactl.sh writes kubeconfig-* files into the current directory; keep them at the repo root
	# like a normal run does.
	(cd "$REPO_ROOT" && ./systest/nova/setup_e2e_test_novactl.sh)
}

# check_scheduling_api <label> <kubectl-fn>
check_scheduling_api() {
	local label=$1 kc=$2 resources
	resources=$($kc api-resources --api-group=scheduling.k8s.io -o name 2>/dev/null | sort | xargs || true)
	if [ "$label" = "${WAS_UNSUPPORTED_CLUSTER:-}" ]; then
		if echo "$resources" | grep -q podgroups; then
			echo "Warning: ${label} should not serve podgroups, but does" >&2
			failures=$((failures + 1))
		else
			echo "    ${label}: not served, as requested by WAS_UNSUPPORTED_CLUSTER"
		fi
		return 0
	fi
	if echo "$resources" | grep -q workloads && echo "$resources" | grep -q podgroups; then
		echo "    ${label}: ok (${resources}; $($kc get --raw /apis/scheduling.k8s.io | jq -r '[.versions[].version] | join(",")'))"
	else
		echo "Warning: ${label} does not serve scheduling.k8s.io workloads/podgroups (got: ${resources:-nothing})" >&2
		failures=$((failures + 1))
	fi
}

setup_clusters

echo "--- checking that Workload-Aware Scheduling APIs are served"
failures=0
check_scheduling_api "Nova control plane" knova
check_scheduling_api "$NOVA_WORKLOAD_CLUSTER_1" kw1
check_scheduling_api "$NOVA_WORKLOAD_CLUSTER_2" kw2

echo "--- workload cluster nodes"
kw1 get nodes -o wide --no-headers | awk '{print "    '"$NOVA_WORKLOAD_CLUSTER_1"': " $1, $2, $5}'
kw2 get nodes -o wide --no-headers | awk '{print "    '"$NOVA_WORKLOAD_CLUSTER_2"': " $1, $2, $5}'

echo "--- Nova clusters"
knova get clusters

if [ "$failures" -gt 0 ]; then
	echo "${failures} check(s) failed"
	exit 1
fi
echo "--- done. Workload-Aware Scheduling is enabled on the Nova control plane and the workload clusters${WAS_UNSUPPORTED_CLUSTER:+, except ${WAS_UNSUPPORTED_CLUSTER}}."
