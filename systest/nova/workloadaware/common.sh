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

# Shared settings and helpers for the Workload-Aware Scheduling scripts (sourced, not executed).

REPO_ROOT=$(git rev-parse --show-toplevel)
WAS_DIR="${REPO_ROOT}/systest/nova/workloadaware"

# Kubernetes version of the kind nodes and of the Nova control plane's kube-apiserver/kube-controller-manager.
: "${WAS_K8S_VERSION:=v1.37.0}"
# Only beta features by default. The gates and runtime config of the Nova control plane are set here, and those of the
# kind clusters in WAS_KIND_CLUSTER_CONFIG; keep them the same.
: "${WAS_FEATURE_GATES:=GenericWorkload=true}"
: "${WAS_RUNTIME_CONFIG:=scheduling.k8s.io/v1beta1=true}"
: "${WAS_KIND_CLUSTER_CONFIG:=${WAS_DIR}/kind-cluster-config.yaml}"

: "${K8S_HOSTING_CLUSTER:=cp}"
: "${NOVA_WORKLOAD_CLUSTER_1:=workload-1}"
: "${NOVA_WORKLOAD_CLUSTER_2:=workload-2}"
: "${NOVA_NAMESPACE:=elotl}"
: "${NOVA_KUBECONFIG:=${HOME}/.nova/nova/nova-kubeconfig}"

SCRATCH_DIR=$(mktemp -d "${TMPDIR:-/tmp}/was-XXXX")
trap 'rm -rf "$SCRATCH_DIR"' EXIT

# Writes the host-reachable kubeconfig of a kind cluster to a scratch file and prints its path.
kind_kubeconfig() {
	local kind_name=$1
	local path="${SCRATCH_DIR}/kubeconfig-${kind_name}"
	[ -s "$path" ] || kind get kubeconfig --name "$kind_name" >"$path"
	echo "$path"
}

kcp() { kubectl --kubeconfig "$(kind_kubeconfig "$K8S_HOSTING_CLUSTER")" "$@"; }
kw1() { kubectl --kubeconfig "$(kind_kubeconfig "$NOVA_WORKLOAD_CLUSTER_1")" "$@"; }
kw2() { kubectl --kubeconfig "$(kind_kubeconfig "$NOVA_WORKLOAD_CLUSTER_2")" "$@"; }
knova() { kubectl --kubeconfig "$NOVA_KUBECONFIG" "$@"; }
