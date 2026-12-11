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
# Create a pool of generic Kind clusters for Nova systests.
#
# Each cluster is identical: a single control-plane node with MetalLB
# installed and a non-overlapping LoadBalancer address range.  Clusters
# are not designated as Nova control-plane or agent at creation time;
# that role is assigned when a test lease is acquired via the -e2e-kind
# flag (see pkg/e2etest/nova/kind_fixture_test.go).
#
# Configuration (environment variables):
#   NOVA_POOL_SIZE           Number of clusters to create         (default: 15)
#   NOVA_POOL_NAME_PREFIX     Kind cluster name prefix            (default: nova-pool-)
#   NOVA_POOL_K8S_VERSION     kindest/node tag                   (default: K8S_VERSION from k8s-versions.env)
#   NOVA_POOL_METALLB_START   First MetalLB last-octet           (default: 100)
#   NOVA_POOL_METALLB_SLICE   IPs per cluster                    (default: 10)
#   NOVA_POOL_CREATE_BATCH    Clusters created concurrently      (default: 4)
#   NOVA_POOL_BATCH_PAUSE     Pause between batches, seconds     (default: 5)
#
# Outputs:
#   <repo>/kubeconfigs/<cluster-name>           per-cluster kubeconfig
#   <repo>/kubeconfigs/<cluster-name>.leased     marker file when leased
#
# Reservation: each cluster's kubeconfig lives at kubeconfigs/<name>.
# A sibling <name>.leased file marks the cluster as leased.
# Tests discover clusters by listing kubeconfigs/ (excluding *.leased).

set -euo pipefail

REPO_ROOT=$(git rev-parse --show-toplevel)
NOVA_PUBLIC_SCRIPTS="${REPO_ROOT}/try-nova-public-dir/scripts"

NOVA_POOL_SIZE="${NOVA_POOL_SIZE:-15}"
NOVA_POOL_NAME_PREFIX="${NOVA_POOL_NAME_PREFIX:-nova-pool-}"
# shellcheck source=k8s-versions.env
source "${REPO_ROOT}/k8s-versions.env"
NOVA_POOL_K8S_VERSION="${NOVA_POOL_K8S_VERSION:-${K8S_VERSION}}"
NOVA_POOL_METALLB_START="${NOVA_POOL_METALLB_START:-100}"
NOVA_POOL_METALLB_SLICE="${NOVA_POOL_METALLB_SLICE:-10}"
NOVA_POOL_CREATE_BATCH="${NOVA_POOL_CREATE_BATCH:-4}"
NOVA_POOL_BATCH_PAUSE="${NOVA_POOL_BATCH_PAUSE:-5}"

readonly node_image="kindest/node:${NOVA_POOL_K8S_VERSION}"
readonly metallb_controller_image="quay.io/metallb/controller:v0.16.1"
readonly metallb_speaker_image="quay.io/metallb/speaker:v0.16.1"

KUBECONFIG_DIR="${REPO_ROOT}/kubeconfigs"

# Kind node containers run as the host's root user, so every cluster's
# containerd-shims, kubelets, control planes and workload pods share the
# host-wide per-user inotify instance limit (fs.inotify.max_user_instances,
# kernel default 512).  Each pool cluster consumes roughly 40 instances
# (shims watch the node container exit; kubelet, apiserver and etcd use
# fsnotify), and workload pods created later by tests consume more, so
# beyond ~10 clusters new inotify consumers fail: kube-proxy, which starts
# an fsnotify watcher during startup, dies instantly with
# "failed complete: too many open files" (EMFILE from inotify_init), which
# takes down ClusterIP routing and leaves MetalLB stuck waiting for its
# webhook.  Raise the limit when it is too small for the requested pool
# size.  The sysctl is global and needs root; write it through a privileged
# container (using the node image the pool is built from) so this works
# without sudo for docker-group users.
required_inotify_instances=$((512 + NOVA_POOL_SIZE * 64))
current_inotify_instances=$(cat /proc/sys/fs/inotify/max_user_instances)
if [ "$current_inotify_instances" -lt "$required_inotify_instances" ]; then
	echo "--- raising fs.inotify.max_user_instances from ${current_inotify_instances} to ${required_inotify_instances}"
	docker run --rm --privileged --entrypoint sh "$node_image" \
		-c "echo ${required_inotify_instances} > /proc/sys/fs/inotify/max_user_instances" \
		|| { echo "Error: cannot raise fs.inotify.max_user_instances (docker privileged run failed)." >&2; exit 1; }
fi

# Compute the MetalLB range [start, end] (last-octet) for cluster index $1.
# Ranges are non-overlapping and never reach .255 (the subnet broadcast address).
metallb_range_for() {
	local idx=$1
	local start=$((NOVA_POOL_METALLB_START + idx * NOVA_POOL_METALLB_SLICE))
	local end=$((start + NOVA_POOL_METALLB_SLICE - 1))
	if [ "$end" -ge 250 ]; then
		echo "Error: MetalLB range for cluster $idx ends at .$end, too close to broadcast (.255)." >&2
		echo "       Reduce NOVA_POOL_SIZE or NOVA_POOL_METALLB_SLICE, or raise NOVA_POOL_METALLB_START." >&2
		exit 1
	fi
	echo "$start $end"
}

echo "--- creating $NOVA_POOL_SIZE kind clusters (prefix: $NOVA_POOL_NAME_PREFIX)"

# Precompute cluster metadata so subsequent loops don't repeat the derivation.
declare -a CLUSTER_NAMES KUBECONFIG_PATHS METALLB_STARTS METALLB_ENDS
for ((idx = 0; idx < NOVA_POOL_SIZE; idx++)); do
	CLUSTER_NAMES[$idx]="${NOVA_POOL_NAME_PREFIX}${idx}"
	KUBECONFIG_PATHS[$idx]="${KUBECONFIG_DIR}/${CLUSTER_NAMES[$idx]}"
	read -r METALLB_STARTS[$idx] METALLB_ENDS[$idx] < <(metallb_range_for "$idx")
done

# Fail fast when clusters from a previous run still exist: creation
# would fail mid-way, leaving empty kubeconfigs and a half-installed
# pool behind.
existing_clusters=()
for name in "${CLUSTER_NAMES[@]}"; do
	if kind get clusters 2>/dev/null | grep -qx "$name"; then
		existing_clusters+=("$name")
	fi
done
if [ ${#existing_clusters[@]} -gt 0 ]; then
	echo "Error: kind cluster(s) already exist: ${existing_clusters[*]}" >&2
	echo "       Run ./systest/nova/kind/teardown.sh first," \
		"or choose another NOVA_POOL_NAME_PREFIX." >&2
	exit 1
fi

rm -rf "$KUBECONFIG_DIR"
mkdir -p "$KUBECONFIG_DIR"

# Pull MetalLB images while clusters are being created.
docker pull "$metallb_controller_image" &
PID_METALLB_CONTROLLER=$!
docker pull "$metallb_speaker_image" &
PID_METALLB_SPEAKER=$!

# Create clusters in parallel batches with a short pause between
# batches, each writing its kind output to a log file (stderr is not
# silenced: a failed create must be diagnosable).  A rare kernel veth
# race can leave a cluster's bridge veth without carrier when too many
# containers start simultaneously (see the reachability probe below);
# batching keeps concurrent veth creation low without giving up
# parallelism entirely.
declare -a CLUSTER_PIDS
for ((idx = 0; idx < NOVA_POOL_SIZE; idx++)); do
	if [ "$((idx % NOVA_POOL_CREATE_BATCH))" -eq 0 ] && [ "$idx" -gt 0 ]; then
		echo "  - pausing ${NOVA_POOL_BATCH_PAUSE}s before next batch..."
		sleep "$NOVA_POOL_BATCH_PAUSE"
	fi
	echo "  - ${CLUSTER_NAMES[$idx]} -> ${KUBECONFIG_PATHS[$idx]}"
	touch "${KUBECONFIG_PATHS[$idx]}"
	KUBECONFIG="${KUBECONFIG_PATHS[$idx]}" kind create cluster \
		--name "${CLUSTER_NAMES[$idx]}" --config=- \
		>"${KUBECONFIG_PATHS[$idx]}.log" 2>&1 <<EOF &
kind: Cluster
apiVersion: kind.x-k8s.io/v1alpha4
nodes:
- role: control-plane
  image: ${node_image}
  kubeadmConfigPatches:
  - |
    kind: JoinConfiguration
    nodeRegistration:
      kubeletExtraArgs:
        max-pods: "250"
EOF
	CLUSTER_PIDS[$idx]=$!
done
# wait with multiple arguments returns only the last process's exit
# status, so each PID is waited on individually to catch failures.
for ((idx = 0; idx < NOVA_POOL_SIZE; idx++)); do
	if ! wait "${CLUSTER_PIDS[$idx]}"; then
		echo "Error: kind cluster creation failed for ${CLUSTER_NAMES[$idx]}; see ${KUBECONFIG_PATHS[$idx]}.log" >&2
		exit 1
	fi
done
wait "$PID_METALLB_CONTROLLER" "$PID_METALLB_SPEAKER"

echo "--- clusters created."

# api_reachable returns success once the cluster's API server answers
# /healthz, retrying every 2s for up to $2 seconds.
api_reachable() {
	local kubeconfig=$1 timeout_secs=$2
	local deadline=$((SECONDS + timeout_secs))
	until KUBECONFIG="$kubeconfig" kubectl get --raw /healthz >/dev/null 2>&1; do
		if [ "$SECONDS" -ge "$deadline" ]; then
			return 1
		fi
		sleep 2
	done
}

# A rare kernel veth race can leave a cluster's bridge veth without
# carrier: kind reports success and the cluster looks healthy from the
# inside, but the API server is unreachable from the host (kubectl
# fails with "connection reset by peer" on every call).  Probe each
# cluster and restart its node container once -- that recreates the
# veth and restores connectivity -- before installing anything else.
echo "--- verifying api server reachability..."
for ((idx = 0; idx < NOVA_POOL_SIZE; idx++)); do
	if ! api_reachable "${KUBECONFIG_PATHS[$idx]}" 30; then
		echo "  - ${CLUSTER_NAMES[$idx]}: api server unreachable, restarting node container" >&2
		docker restart "${CLUSTER_NAMES[$idx]}-control-plane" >/dev/null
		if ! api_reachable "${KUBECONFIG_PATHS[$idx]}" 60; then
			echo "Error: api server for ${CLUSTER_NAMES[$idx]} still unreachable after container restart." >&2
			exit 1
		fi
		echo "  - ${CLUSTER_NAMES[$idx]}: recovered after container restart" >&2
	fi
done

# Load MetalLB images into all clusters.  Both images are saved to a
# single tarball once and imported into every Kind node in parallel
# (same approach as test.sh), avoiding N per-cluster docker saves.
#
# No --all-platforms on ctr import: with Docker's containerd image store
# (the default since Docker 29), docker save of a multi-arch image writes
# the full index but only the host platform's blobs, so --all-platforms
# fails with "content digest ... not found".  Only the host platform is
# needed here.
echo "--- loading metallb images into clusters..."
metallb_tarball=$(mktemp "${TMPDIR:-/tmp}/nova-metallb-XXXXXX.tar")
docker save "$metallb_controller_image" "$metallb_speaker_image" \
	>"$metallb_tarball"
declare -a LOAD_PIDS
for ((idx = 0; idx < NOVA_POOL_SIZE; idx++)); do
	docker exec -i "${CLUSTER_NAMES[$idx]}-control-plane" \
		ctr -n k8s.io images import - \
		<"$metallb_tarball" >"${KUBECONFIG_PATHS[$idx]}.load.log" 2>&1 &
	LOAD_PIDS[$idx]=$!
done
for ((idx = 0; idx < NOVA_POOL_SIZE; idx++)); do
	if ! wait "${LOAD_PIDS[$idx]}"; then
		echo "Error: loading metallb images into ${CLUSTER_NAMES[$idx]} failed:" >&2
		cat "${KUBECONFIG_PATHS[$idx]}.load.log" >&2
		exit 1
	fi
done
rm -f "$metallb_tarball"
rm -f "${KUBECONFIG_DIR}"/*.log

# Install MetalLB in all clusters in parallel.
echo "--- installing metallb in all clusters..."
declare -a METALLB_PIDS
for ((idx = 0; idx < NOVA_POOL_SIZE; idx++)); do
	echo "  - ${CLUSTER_NAMES[$idx]}: metallb range .${METALLB_STARTS[$idx]}-.${METALLB_ENDS[$idx]}"
	bash "${NOVA_PUBLIC_SCRIPTS}/setup_metal_lb.sh.inc" \
		"${KUBECONFIG_PATHS[$idx]}" "${METALLB_STARTS[$idx]}" "${METALLB_ENDS[$idx]}" &
	METALLB_PIDS[$idx]=$!
done
for pid in "${METALLB_PIDS[@]}"; do
	if ! wait "$pid"; then
		echo "Error: metallb installation failed for a cluster (see output above)." >&2
		exit 1
	fi
done

echo "--- metallb installed in all clusters."

echo "--- pool ready."
echo "    kubeconfigs:  $KUBECONFIG_DIR/<cluster-name>"
for ((idx = 0; idx < NOVA_POOL_SIZE; idx++)); do
	echo "    cluster ${CLUSTER_NAMES[$idx]}"
done
