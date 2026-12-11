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

# Tests expect the Luna management label webhook, which the chart leaves off by default.
export NOVA_LUNA_MANAGEMENT_ENABLED="${NOVA_LUNA_MANAGEMENT_ENABLED:-true}"

REPO_ROOT=$(git rev-parse --show-toplevel)
: ${IMAGE_TAG:="dev"}

# Nova image names come from the Makefile (NOVA_IMAGE_REGISTRY).
SCHEDULER_IMAGE_REPO="${SCHEDULER_IMAGE_REPO:-$(make -s --no-print-directory -C "${REPO_ROOT}" print-NOVA_SCHEDULER_REPO)}"
AGENT_IMAGE_REPO="${AGENT_IMAGE_REPO:-$(make -s --no-print-directory -C "${REPO_ROOT}" print-NOVA_AGENT_REPO)}"

readonly setup_kind_cluster_log=$(mktemp "${TMPDIR:-/tmp}/setup_kind_cluster_XXXX")
trap 'rm -f "$setup_kind_cluster_log"' EXIT

error_setup_kind_cluster() {
	local pid=$1
	if ! wait "$pid"; then
		echo "Kind cluster setup failed: $pid"
		cat "$setup_kind_cluster_log"
		exit 1
	else
		echo "Kind cluster setup succeeded"
		cat "$setup_kind_cluster_log"
	fi
}

"${REPO_ROOT}/systest/nova/raise_inotify_limits.sh"

# Setup kind clusters in the background
(
	source \
		"${REPO_ROOT}/try-nova-public-dir/scripts/setup_kind_cluster.sh.inc" \
		>"$setup_kind_cluster_log" 2>&1
) &
pid=$!

# Build images while the kind clusters are being set-up
env NOVA_VERSION="$IMAGE_TAG" BUILDKIT_PROGRESS=plain \
	make -j 2 \
	"image-nova-scheduler" "image-nova-agent" || {
	error_setup_kind_cluster "$pid"
	exit 1
}
# Wait for the kind clusters to be running
error_setup_kind_cluster "$pid"

# Copy images into the clusters in parallel
{
	"${REPO_ROOT}/try-nova-public-dir/scripts/kind_load_image.sh" cp "$SCHEDULER_IMAGE_REPO:$IMAGE_TAG" &
	"${REPO_ROOT}/try-nova-public-dir/scripts/kind_load_image.sh" workload-1 "$AGENT_IMAGE_REPO:$IMAGE_TAG" &
	"${REPO_ROOT}/try-nova-public-dir/scripts/kind_load_image.sh" workload-2 "$AGENT_IMAGE_REPO:$IMAGE_TAG" &
	wait
}

export NOVA_NAMESPACE=elotl
export NOVA_CONTROLPLANE_CONTEXT=nova
export K8S_HOSTING_CLUSTER_CONTEXT=kind-cp
export K8S_CLUSTER_CONTEXT_1=kind-workload-1
export K8S_CLUSTER_CONTEXT_2=kind-workload-2
export K8S_HOSTING_CLUSTER=cp
export NOVA_WORKLOAD_CLUSTER_1=workload-1
export NOVA_WORKLOAD_CLUSTER_2=workload-2
export AGENT_NAME_PREFIX=kind-
export IMAGE_PULL_POLICY=IfNotPresent

source ${REPO_ROOT}/try-nova-public-dir/scripts/setup_env_on_kind.sh

if [[ -n "${SKIP_PRELOAD_TEST_IMAGES:-}" ]]; then
	echo "skipping preload of testdata images"
else
	"${REPO_ROOT}/systest/nova/preload_images.sh"
fi
