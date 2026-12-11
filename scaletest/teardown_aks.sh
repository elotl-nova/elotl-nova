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


set -euo pipefail
set -x

############################
# AKS Scale Test Teardown
############################

############################
# Defaults & constants
############################

CLUSTER_NAME_PREFIX="scale"
AZURE_RESOURCE_GROUP="nova-scale-test"
FORCE=false

############################
# Parse arguments
############################

while getopts c:r:f opt; do
  case $opt in
    c) CLUSTER_NAME_PREFIX=$OPTARG ;;
    r) AZURE_RESOURCE_GROUP=$OPTARG ;;
    f) FORCE=true ;;
    *) exit 1 ;;
  esac
done

############################
# Preconditions
############################

command -v az >/dev/null || {
  echo "ERROR: az CLI not found"
  exit 1
}

command -v git >/dev/null || {
  echo "ERROR: git CLI not found"
  exit 1
}

git rev-parse --git-dir >/dev/null || {
  echo "ERROR: not in a git repository"
  exit 1
}

az account show >/dev/null 2>&1 || {
  echo "ERROR: not logged in to Azure. Run 'az login' first"
  exit 1
}

############################
# Derived values
############################

REPO_ROOT=$(git rev-parse --show-toplevel)

CP_NAME="${CLUSTER_NAME_PREFIX}-nova-cp"
W_NAME="${CLUSTER_NAME_PREFIX}-nova-workload"

echo "Will destroy:"
echo "  Resource group:       ${AZURE_RESOURCE_GROUP} (and ALL resources within it)"
echo "  Control plane cluster: ${CP_NAME}"
echo "  Workload cluster:     ${W_NAME}"

############################
# Confirmation
############################

if [[ "${FORCE}" != "true" ]]; then
  read -r -p "Are you sure you want to delete resource group '${AZURE_RESOURCE_GROUP}' and all its resources? [y/N] " response
  case "$response" in
    [yY][eE][sS]|[yY]) ;;
    *) echo "Aborted."; exit 0 ;;
  esac
fi

############################
# Disconnect vClusters first
############################

echo "Disconnecting vClusters..."
W_KUBECONFIG="${REPO_ROOT}/kubeconfig-${W_NAME}"
if [[ -f "${W_KUBECONFIG}" ]]; then
  for kc in "${REPO_ROOT}"/kubeconfig-vcluster-*; do
    if [[ -f "${kc}" ]]; then
      vcluster_name=$(basename "${kc}" | sed 's/^kubeconfig-//')
      echo "  Disconnecting ${vcluster_name}..."
      KUBECONFIG="${W_KUBECONFIG}" vcluster disconnect "${vcluster_name}" 2>/dev/null || true
      rm -f "${kc}"
    fi
  done
fi

############################
# Capture final teardown metrics
############################

source "${REPO_ROOT}/scaletest/measure_common.sh"
measure_init_existing
if [[ -n "${MEASURE_OUTPUT:-}" ]]; then
  echo "Capturing teardown measurements..."
  measure_capture "teardown" || true
fi

############################
# Delete resource group (deletes everything)
############################

echo "Deleting resource group ${AZURE_RESOURCE_GROUP}..."
az group delete \
  --name "${AZURE_RESOURCE_GROUP}" \
  --yes \
  --no-wait

echo "Resource group deletion initiated (runs in background)"

############################
# Clean up local files
############################

echo "Cleaning up local kubeconfig files..."
rm -f "${REPO_ROOT}/kubeconfig-${CP_NAME}"
rm -f "${REPO_ROOT}/kubeconfig-${W_NAME}"
rm -f "${REPO_ROOT}"/kubeconfig-vcluster-*

# Clean up Nova kubeconfig directory
# Find and remove any nova config dirs matching this cluster
for nova_dir in "${HOME}/.nova/"*"${CP_NAME}"*; do
  if [[ -d "${nova_dir}" ]]; then
    echo "Removing Nova config directory: ${nova_dir}"
    rm -rf "${nova_dir}"
  fi
done

echo "Teardown complete"
echo "Note: Resource group deletion continues in the background."
echo "Check status with: az group show --name ${AZURE_RESOURCE_GROUP} --query provisioningState"
