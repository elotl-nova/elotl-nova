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

# Shared helpers for the MNNVL simulation scripts (sourced, not executed).

REPO_ROOT=$(git rev-parse --show-toplevel)
MNNVL_DIR="${REPO_ROOT}/systest/nova/mnnvl"

: "${NOVA_WORKLOAD_CLUSTER_1:=workload-1}"
: "${NOVA_WORKLOAD_CLUSTER_2:=workload-2}"
: "${AGENT_NAME_PREFIX:=kind-}"
: "${NOVA_KUBECONFIG:=${HOME}/.nova/nova/nova-kubeconfig}"

# Names of the Cluster objects as registered in Nova (see `kubectl --kubeconfig $NOVA_KUBECONFIG get clusters`).
NOVA_CLUSTER_1="${AGENT_NAME_PREFIX}${NOVA_WORKLOAD_CLUSTER_1}"
NOVA_CLUSTER_2="${AGENT_NAME_PREFIX}${NOVA_WORKLOAD_CLUSTER_2}"

MNNVL_NAMESPACE="mnnvl-demo"

SCRATCH_DIR=$(mktemp -d "${TMPDIR:-/tmp}/mnnvl-sim-XXXX")
trap 'rm -rf "$SCRATCH_DIR"' EXIT

# Writes the host-reachable kubeconfig of a kind cluster to a scratch file and prints its path.
kind_kubeconfig() {
	local kind_name=$1
	local path="${SCRATCH_DIR}/kubeconfig-${kind_name}"
	[ -s "$path" ] || kind get kubeconfig --name "$kind_name" >"$path"
	echo "$path"
}

kw1() { kubectl --kubeconfig "$(kind_kubeconfig "$NOVA_WORKLOAD_CLUSTER_1")" "$@"; }
kw2() { kubectl --kubeconfig "$(kind_kubeconfig "$NOVA_WORKLOAD_CLUSTER_2")" "$@"; }
knova() { kubectl --kubeconfig "$NOVA_KUBECONFIG" "$@"; }
