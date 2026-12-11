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
# Run e2e tests against a pre-created Kind cluster pool.
#
# Usage:
#   ./systest/nova/kind/test.sh -run TestPluginGetClusters
#
# Prerequisites:
#   ./systest/nova/kind/setup.sh          # create the pool first
#   make nova-images image-nova-scheduler-no-jit   # build images (no-jit scheduler is much smaller)
#
# The script loads Nova images into all pool clusters, then passes all
# remaining arguments through to go test.
#
# Images are saved to a single tarball and imported into all Kind nodes
# in parallel, avoiding N separate docker saves.

set -euo pipefail

REPO_ROOT=$(git rev-parse --show-toplevel)
KUBECONFIG_DIR="${REPO_ROOT}/kubeconfigs"

if [ ! -d "$KUBECONFIG_DIR" ]; then
	echo "Error: kubeconfigs directory not found at $KUBECONFIG_DIR" >&2
	echo "Run ./systest/nova/kind/setup.sh first." >&2
	exit 1
fi

: ${IMAGE_TAG:="dev"}
# Use the much smaller no-jit scheduler image (181MB vs 1.89GB) for
# Kind tests; the JIT cloud tooling (gcloud, az, eksctl) is not needed.
SCHEDULER_IMAGE_TAG="${SCHEDULER_IMAGE_TAG:-${IMAGE_TAG}-no-jit}"
SCHEDULER_IMAGE_REPO="${SCHEDULER_IMAGE_REPO:-$(make -s --no-print-directory -C "${REPO_ROOT}" print-NOVA_SCHEDULER_REPO)}"
AGENT_IMAGE_REPO="${AGENT_IMAGE_REPO:-$(make -s --no-print-directory -C "${REPO_ROOT}" print-NOVA_AGENT_REPO)}"

shopt -s nullglob
kubeconfigs=("$KUBECONFIG_DIR"/*)
shopt -u nullglob

clusters=()
for path in "${kubeconfigs[@]}"; do
	name=$(basename "$path")
	[[ "$name" == *.leased ]] && continue
	clusters+=("$name")
done

if [ ${#clusters[@]} -eq 0 ]; then
	echo "Error: no clusters found in $KUBECONFIG_DIR" >&2
	exit 1
fi

# Save one image to a temp tarball and import it into all
# pool clusters' Kind nodes in parallel.
load_image_to_all_clusters() {
	local image="$1"
	echo "  - $image -> ${#clusters[@]} clusters" >&2

	local tarball
	tarball=$(mktemp "${TMPDIR:-/tmp}/nova-image-XXXXXX.tar")
	docker save "$image" >"$tarball"

	# No --all-platforms: with Docker's containerd image store, docker
	# save may write index entries (other platforms, attestations) whose
	# blobs are absent, which makes --all-platforms fail.
	local pids=() i
	for name in "${clusters[@]}"; do
		docker exec -i "${name}-control-plane" \
			ctr -n k8s.io images import - \
			<"$tarball" >"${tarball}.${name}.log" 2>&1 &
		pids+=($!)
	done
	for i in "${!pids[@]}"; do
		if ! wait "${pids[$i]}"; then
			echo "Error: loading $image into ${clusters[$i]} failed:" >&2
			cat "${tarball}.${clusters[$i]}.log" >&2
			exit 1
		fi
	done
	rm -f "$tarball" "$tarball".*.log
}

echo "--- loading nova images into ${#clusters[@]} clusters..." >&2
load_image_to_all_clusters "$SCHEDULER_IMAGE_REPO:$SCHEDULER_IMAGE_TAG"
load_image_to_all_clusters "$AGENT_IMAGE_REPO:$IMAGE_TAG"
echo "--- images loaded." >&2

export SCHEDULER_IMAGE_TAG IMAGE_TAG SCHEDULER_IMAGE_REPO AGENT_IMAGE_REPO

exec go test ./pkg/e2etest/nova \
	-e2e-kind="$KUBECONFIG_DIR" \
	-parallel 6 \
	-timeout 60m \
	-v "$@"
