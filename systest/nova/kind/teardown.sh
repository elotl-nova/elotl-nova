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
# Delete all Kind clusters in the Nova systest pool.
#
# Reads cluster names from the kubeconfigs/ directory (each file whose
# name does not end in .leased is a cluster kubeconfig) and deletes the
# corresponding Kind cluster, then removes the kubeconfigs/ directory.
# Clusters still marked as leased are deleted with a warning.

set -euo pipefail

REPO_ROOT=$(git rev-parse --show-toplevel)
KUBECONFIG_DIR="${REPO_ROOT}/kubeconfigs"

if [ ! -d "$KUBECONFIG_DIR" ]; then
	echo "No kubeconfigs directory at $KUBECONFIG_DIR; nothing to tear down."
	exit 0
fi

shopt -s nullglob
kubeconfigs=("$KUBECONFIG_DIR"/*)
shopt -u nullglob

cluster_names=()
leased_names=()
for path in "${kubeconfigs[@]}"; do
	name=$(basename "$path")
	[[ "$name" == *.leased ]] && continue
	cluster_names+=("$name")
	[[ -f "${path}.leased" ]] && leased_names+=("$name")
done

if [ ${#cluster_names[@]} -eq 0 ]; then
	echo "No clusters found in $KUBECONFIG_DIR; removing directory."
	rm -rf "$KUBECONFIG_DIR"
	exit 0
fi

if [ ${#leased_names[@]} -gt 0 ]; then
	echo "WARNING: ${#leased_names[@]} cluster(s) are still leased (tests may not have cleaned up):"
	for name in "${leased_names[@]}"; do
		echo "  - $name"
	done
fi

echo "--- deleting ${#cluster_names[@]} kind clusters..."
for name in "${cluster_names[@]}"; do
	echo "  - $name"
	kind delete cluster --name "$name"
done

rm -rf "$KUBECONFIG_DIR"
echo "--- pool torn down."
