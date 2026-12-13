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
# AKS Scale Test Setup
############################

############################
# Defaults & constants
############################

CLUSTER_NAME_PREFIX="scale"
AZURE_RESOURCE_GROUP="nova-scale-test"
AZURE_LOCATION="eastus"
VCLUSTER_COUNT=0
WORKLOAD_VM_SIZE="Standard_D8s_v3"
WORKLOAD_MAX_PODS=250

# Cluster autoscaler: nodes grow/shrink automatically as vCluster pods pend,
# so no manual nodepool scaling is needed. The primary pool (WORKLOAD_VM_SIZE)
# is seeded at WORKLOAD_AUTOSCALER_MIN nodes; extra pools below spread across VM
# families to work around per-family vCPU quota. Each pool autoscales
# independently and the
# autoscaler picks which to grow (see EXPANDER).
WORKLOAD_AUTOSCALER_MIN=1
# Primary pool max = DSv3 quota / 8. eastus DSv3 is being raised toward 300
# (=35 nodes); until the grant lands the autoscaler is gated by the real quota
# and simply spills onto the extra pools below.
WORKLOAD_AUTOSCALER_MAX=35
EXPANDER="least-waste"

# Extra autoscaler nodepools for family spread — sized to eastus quota. All are
# 8-vCPU nodes so density is uniform across pools. These proved out to ~200
# vClusters on a live run (D-families fill first, then the E-families the
# autoscaler spilled onto). min-count is 0, so idle pools cost nothing.
#   Format: name:vm_size:max_count  (max_count = family limit / 8 vCPU)
#   Re-check quota before a big run:
#     az vm list-usage --location eastus -o table | grep 'Family vCPUs'
# Notes:
#   - Dsv4 (D8s_v4) has 0 quota in eastus, so it is intentionally omitted.
#   - E-families (Ev5) carry big default quota (65 each) and are the main
#     headroom past ~150 vClusters once the D-families max out.
EXTRA_NODEPOOLS=(
  "npd8sv5:Standard_D8s_v5:8"      # DSv5    65
  "npdadsv5:Standard_D8ads_v5:10"  # DADSv5  80
  "npe8sv5:Standard_E8s_v5:8"      # ESv5    65  (8 vCPU / 64 GB)
  "npe8asv5:Standard_E8as_v5:8"    # EASv5   65
  "npe8bsv5:Standard_E8bs_v5:8"    # EBSv5   65
)

############################
# Parse arguments
############################

VERSION=""

while getopts c:r:l:v:t:s: opt; do
  case $opt in
    c) CLUSTER_NAME_PREFIX=$OPTARG ;;
    r) AZURE_RESOURCE_GROUP=$OPTARG ;;
    l) AZURE_LOCATION=$OPTARG ;;
    v) VCLUSTER_COUNT=$OPTARG ;;
    t) VERSION=$OPTARG ;;
    s) WORKLOAD_VM_SIZE=$OPTARG ;;
    *) exit 1 ;;
  esac
done

if [[ "$VCLUSTER_COUNT" -le 0 ]]; then
  echo "ERROR: number of vClusters must be provided with -v"
  exit 1
fi

############################
# Preconditions
############################

if [[ -z "${DOCKER_USERNAME:-}" || -z "${DOCKER_PASSWORD:-}" ]]; then
  echo "ERROR: DOCKER_USERNAME and/or DOCKER_PASSWORD missing"
  exit 1
fi

command -v vcluster >/dev/null || {
  echo "ERROR: vcluster CLI not found"
  exit 1
}

command -v az >/dev/null || {
  echo "ERROR: az CLI not found"
  exit 1
}

command -v git >/dev/null || {
  echo "ERROR: git CLI not found"
  exit 1
}

# Verify we're in a git repository
git rev-parse --git-dir >/dev/null || {
  echo "ERROR: not in a git repository"
  exit 1
}

# Verify Azure login
az account show >/dev/null 2>&1 || {
  echo "ERROR: not logged in to Azure. Run 'az login' first"
  exit 1
}

############################
# Derived values
############################

REPO_ROOT=$(git rev-parse --show-toplevel)
# Nova image names come from the Makefile (NOVA_IMAGE_REGISTRY).
SCHEDULER_IMAGE_REPO="${SCHEDULER_IMAGE_REPO:-$(make -s --no-print-directory -C "${REPO_ROOT}" print-NOVA_SCHEDULER_REPO)}"

if [[ -z "$VERSION" ]]; then
  # The Makefile is the single source of the version (and so of the image tags); it falls
  # back to v0.0.0-dev-<commit> when no nova-v* tag is reachable, e.g. before the first release.
  VERSION=$(make -s --no-print-directory -C "$(git rev-parse --show-toplevel)" print-NOVA_VERSION)
fi

CP_NAME="${CLUSTER_NAME_PREFIX}-nova-cp"
W_NAME="${CLUSTER_NAME_PREFIX}-nova-workload"

CP_KUBECONFIG="${REPO_ROOT}/kubeconfig-${CP_NAME}"
W_KUBECONFIG="${REPO_ROOT}/kubeconfig-${W_NAME}"

echo "Will create:"
echo "  Resource group:       ${AZURE_RESOURCE_GROUP}"
echo "  Control plane cluster: ${CP_NAME}"
echo "  Workload cluster:     ${W_NAME} (autoscaler ${WORKLOAD_AUTOSCALER_MIN}-${WORKLOAD_AUTOSCALER_MAX} x ${WORKLOAD_VM_SIZE} + extra family pools)"
echo "  vClusters:            ${VCLUSTER_COUNT}"

############################
# Source utilities
############################

source "${REPO_ROOT}/scaletest/aks_nodepool_utils.sh"

############################
# Create Azure resource group
############################

echo "Creating resource group ${AZURE_RESOURCE_GROUP}..."
az group create \
  --name "${AZURE_RESOURCE_GROUP}" \
  --location "${AZURE_LOCATION}" \
  --output none

############################
# Create AKS clusters
############################

# Control plane cluster (small, 2 nodes)
echo "Creating control plane cluster ${CP_NAME}..."
az aks create \
  --name "${CP_NAME}" \
  --resource-group "${AZURE_RESOURCE_GROUP}" \
  --location "${AZURE_LOCATION}" \
  --node-count 2 \
  --node-vm-size Standard_D4s_v3 \
  --max-pods 250 \
  --generate-ssh-keys \
  --output none

# Workload cluster (cluster autoscaler enabled on the primary pool)
echo "Creating workload cluster ${W_NAME}, seeded at ${WORKLOAD_AUTOSCALER_MIN} node(s), autoscaling ${WORKLOAD_AUTOSCALER_MIN}-${WORKLOAD_AUTOSCALER_MAX}..."
az aks create \
  --name "${W_NAME}" \
  --resource-group "${AZURE_RESOURCE_GROUP}" \
  --location "${AZURE_LOCATION}" \
  --node-count "${WORKLOAD_AUTOSCALER_MIN}" \
  --node-vm-size "${WORKLOAD_VM_SIZE}" \
  --max-pods "${WORKLOAD_MAX_PODS}" \
  --enable-cluster-autoscaler \
  --min-count "${WORKLOAD_AUTOSCALER_MIN}" \
  --max-count "${WORKLOAD_AUTOSCALER_MAX}" \
  --cluster-autoscaler-profile "expander=${EXPANDER}" \
  --generate-ssh-keys \
  --output none

############################
# Extra autoscaler nodepools (family spread to beat per-family quota)
############################

for np in "${EXTRA_NODEPOOLS[@]}"; do
  np_name="${np%%:*}"
  np_rest="${np#*:}"
  np_vm="${np_rest%%:*}"
  np_max="${np_rest##*:}"

  echo "Adding autoscaler nodepool ${np_name} (${np_vm}, 0-${np_max})..."
  # Tolerate quota/availability failures per family: a missing family should
  # not abort the whole setup, the remaining pools still provide capacity.
  az aks nodepool add \
    --resource-group "${AZURE_RESOURCE_GROUP}" \
    --cluster-name "${W_NAME}" \
    --name "${np_name}" \
    --node-vm-size "${np_vm}" \
    --mode User \
    --enable-cluster-autoscaler \
    --min-count 0 \
    --max-count "${np_max}" \
    --max-pods "${WORKLOAD_MAX_PODS}" \
    --output none \
    || echo "WARNING: could not add nodepool ${np_name} (${np_vm}); continuing"
done

############################
# Get credentials
############################

echo "Retrieving credentials for AKS clusters..."
az aks get-credentials \
  --name "${CP_NAME}" \
  --resource-group "${AZURE_RESOURCE_GROUP}" \
  --file "${CP_KUBECONFIG}" \
  --overwrite-existing

az aks get-credentials \
  --name "${W_NAME}" \
  --resource-group "${AZURE_RESOURCE_GROUP}" \
  --file "${W_KUBECONFIG}" \
  --overwrite-existing

############################
# Install Nova control plane
############################

# Determine the kubeconfig context name for AKS
# AKS context format: <resource-group>_<cluster-name> or just <cluster-name>
CP_CONTEXT=$(KUBECONFIG="${CP_KUBECONFIG}" kubectl config current-context)

KUBECONFIG="${CP_KUBECONFIG}" kubectl nova install cp \
  --image-repository "${SCHEDULER_IMAGE_REPO}" \
  --image-tag "${VERSION}" \
  --context "${CP_CONTEXT}" \
  "${CP_CONTEXT}"

NOVA_KUBECONFIG="${HOME}/.nova/${CP_CONTEXT}/nova-kubeconfig"

############################
# Initialize measurement capture
############################

source "${REPO_ROOT}/scaletest/measure_common.sh"
measure_init_fresh

############################
# Capture baseline metrics (before creating vClusters)
############################

measure_capture "baseline-${VCLUSTER_COUNT}-vclusters"

############################
# Wait for init secret
############################

until KUBECONFIG="${NOVA_KUBECONFIG}" kubectl get secret nova-cluster-init-kubeconfig -n elotl >/dev/null 2>&1; do
  echo "Waiting for nova-cluster-init-kubeconfig..."
  sleep 5
done

############################
# Source common vCluster functions
############################

source "${REPO_ROOT}/scaletest/vcluster_common.sh"

FAILED_VCLUSTERS=()

for i in $(seq 1 "${VCLUSTER_COUNT}"); do
  if ! create_vcluster "$i" "$REPO_ROOT" "$W_KUBECONFIG" "$NOVA_KUBECONFIG" "$VERSION"; then
    echo "WARNING: vcluster-${i} failed, will retry later"
    FAILED_VCLUSTERS+=("$i")
  fi

  sleep 1
done

############################
# Retry failed vClusters
############################

retry_failed_vclusters FAILED_VCLUSTERS "$REPO_ROOT" "$W_KUBECONFIG" "$NOVA_KUBECONFIG" "$VERSION"

############################
# Capture final metrics
############################

measure_capture "setup-complete-${VCLUSTER_COUNT}-vclusters"

echo "All ${VCLUSTER_COUNT} vClusters created and connected to Nova"
