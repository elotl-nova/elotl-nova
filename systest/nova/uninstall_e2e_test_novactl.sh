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

set -e
set -x

REPO_ROOT=$(git rev-parse --show-toplevel)

_nova_kubeconfig="$HOME/.nova/nova/nova-kubeconfig"

nova_uninstall() {
	local component="$1"
	local name="$2"
	local cluster="$3"

	KUBECONFIG="${REPO_ROOT}/kubeconfig-$name:${_nova_kubeconfig}" \
		kubectl nova uninstall \
		--context "kind-$name" \
		"$component" "$cluster"
}

verify_cluster_removed() {
	local cluster="$1"
	# Agent uninstall is asynchronous ("uninstall initiated"), so give the
	# Cluster object time to be removed from the control plane.
	local i
	for i in $(seq 1 60); do
		if ! KUBECONFIG="$_nova_kubeconfig" kubectl get cluster "$cluster" &>/dev/null; then
			return 0
		fi
		sleep 2
	done
	echo "ERROR: '$cluster' still exists in control plane 120s after uninstall"
	exit 1
}

nova_uninstall agent workload-1 kind-workload-1
nova_uninstall agent workload-2 kind-workload-2

verify_cluster_removed kind-workload-1
verify_cluster_removed kind-workload-2

nova_uninstall control-plane cp nova
