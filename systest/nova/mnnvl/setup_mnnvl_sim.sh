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
# Simulate a Multi-Node NVLink (MNNVL) GPU fleet on the kind workload clusters, with no GPU hardware
# and no NVIDIA driver, so Nova's clique-aware placement can be exercised locally.
#
# Nova's placement check only reads four things from a workload cluster (via the Nova agent):
#   1. node labels (nvidia.com/gpu.clique)            -> faked here by labeling nodes
#   2. node allocatable nvidia.com/gpu                 -> faked here by patching node status
#   3. gpu.nvidia.com ResourceSlices (DRA path)        -> faked here by creating ResourceSlices
#   4. the workload's pod affinity on that label       -> in the test manifests
# plus the ComputeDomain CRD, which must exist so Nova can create ComputeDomain objects.
#
# Prerequisite: kind workload clusters with several worker nodes each, e.g.
#   export NOVA_KIND_WORKLOAD_WORKERS=3
#   export IMAGE_TAG="$(make get-nova-image-tag)" SKIP_PRELOAD_TEST_IMAGES=true \
#          DOCKER_BUILD_EXTRA_ARGS=--platform=linux/arm64
#   ./systest/nova/setup_e2e_test_novactl.sh
#
# Configuration (environment variables):
#   MNNVL_CLIQUES_W1   clique id of each worker node in workload-1, in node-name order  (default: "a a a")
#   MNNVL_CLIQUES_W2   same for workload-2                                                (default: "b b c")
#   MNNVL_GPUS_PER_NODE  simulated GPUs per worker node                                   (default: 4)
#   MNNVL_DRA_SLICES     "1" to also create gpu.nvidia.com ResourceSlices                 (default: 1)
#
# With the defaults, workload-1 has one 3-node clique and workload-2 has a 2-node clique plus a 1-node clique.

set -euo pipefail
source "$(dirname "${BASH_SOURCE[0]}")/common.sh"

MNNVL_CLIQUES_W1="${MNNVL_CLIQUES_W1:-a a a}"
MNNVL_CLIQUES_W2="${MNNVL_CLIQUES_W2:-b b c}"
MNNVL_GPUS_PER_NODE="${MNNVL_GPUS_PER_NODE:-4}"
MNNVL_DRA_SLICES="${MNNVL_DRA_SLICES:-1}"

# simulate_cluster <kubectl-fn> <cluster-name> <clique ids...>
simulate_cluster() {
	local kc=$1 cluster=$2
	shift 2
	local cliques=("$@")

	local workers
	workers=$($kc get nodes -l '!node-role.kubernetes.io/control-plane' -o name | sed 's|^node/||' | sort)
	local worker_count
	worker_count=$(echo "$workers" | grep -c . || true)
	if [ "$worker_count" -ne "${#cliques[@]}" ]; then
		echo "Error: $cluster has $worker_count worker nodes but ${#cliques[@]} clique ids were given." >&2
		echo "       Create the clusters with NOVA_KIND_WORKLOAD_WORKERS=${#cliques[@]}, or adjust MNNVL_CLIQUES_*." >&2
		exit 1
	fi

	local i=0 node clique
	for node in $workers; do
		clique="sim-${cluster}.${cliques[$i]}"
		echo "--- $cluster: node $node -> nvidia.com/gpu.clique=$clique, ${MNNVL_GPUS_PER_NODE} GPUs"
		$kc label node "$node" --overwrite "nvidia.com/gpu.clique=${clique}" >/dev/null

		# Advertise a fake extended resource; no device plugin is needed for pods to request it.
		$kc patch node "$node" --subresource=status --type=json -p "[
			{\"op\":\"add\",\"path\":\"/status/capacity/nvidia.com~1gpu\",\"value\":\"${MNNVL_GPUS_PER_NODE}\"},
			{\"op\":\"add\",\"path\":\"/status/allocatable/nvidia.com~1gpu\",\"value\":\"${MNNVL_GPUS_PER_NODE}\"}
		]" >/dev/null

		if [ "$MNNVL_DRA_SLICES" = "1" ]; then
			resource_slice_yaml "$node" | $kc apply -f - >/dev/null
		fi
		i=$((i + 1))
	done

	if [ "$MNNVL_DRA_SLICES" = "1" ]; then
		device_class_yaml | $kc apply -f - >/dev/null
	fi
	$kc apply -f "${MNNVL_DIR}/computedomain-crd.yaml" >/dev/null
}

# A ResourceSlice shaped like the one NVIDIA's gpu-kubelet-plugin publishes for a node (see
# GetNvidiaDRAGPUResources in pkg/nova/resource.go); there is no driver behind it.
resource_slice_yaml() {
	local node=$1
	cat <<EOF
apiVersion: resource.k8s.io/v1
kind: ResourceSlice
metadata:
  name: ${node}-gpu.nvidia.com
spec:
  driver: gpu.nvidia.com
  nodeName: ${node}
  pool:
    name: ${node}
    generation: 1
    resourceSliceCount: 1
  devices:
EOF
	local g
	for ((g = 0; g < MNNVL_GPUS_PER_NODE; g++)); do
		cat <<EOF
  - name: gpu-${g}
    attributes:
      type:
        string: gpu
      productName:
        string: "NVIDIA GB200 (simulated)"
    capacity:
      memory:
        value: 192Gi
EOF
	done
}

device_class_yaml() {
	cat <<'EOF'
apiVersion: resource.k8s.io/v1
kind: DeviceClass
metadata:
  name: gpu.nvidia.com
spec:
  selectors:
  - cel:
      expression: device.driver == 'gpu.nvidia.com'
EOF
}

# shellcheck disable=SC2086
simulate_cluster kw1 "$NOVA_WORKLOAD_CLUSTER_1" $MNNVL_CLIQUES_W1
# shellcheck disable=SC2086
simulate_cluster kw2 "$NOVA_WORKLOAD_CLUSTER_2" $MNNVL_CLIQUES_W2

echo "--- installing the ComputeDomain CRD in the Nova control plane"
knova apply -f "${MNNVL_DIR}/computedomain-crd.yaml" >/dev/null

# The Nova agent copies node labels and available resources into Cluster.status periodically.
echo "--- waiting for Nova to see the clique labels on both clusters"
for cluster in "$NOVA_CLUSTER_1" "$NOVA_CLUSTER_2"; do
	for _ in $(seq 1 60); do
		if knova get cluster "$cluster" -o jsonpath='{.status.nodeLabels}' 2>/dev/null | grep -q 'nvidia.com/gpu.clique'; then
			echo "    $cluster: ok"
			continue 2
		fi
		sleep 5
	done
	echo "Warning: $cluster status does not show clique labels yet; check the nova-agent logs." >&2
done

echo "--- done. Run ${MNNVL_DIR}/run_mnnvl_sim_test.sh"
