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
# Defaults & constants
############################

CLUSTER_NAME_PREFIX="scale"
GKE_CLUSTER_ZONE="us-central1-a"
# GCP project that hosts the GKE clusters: GKE_PROJECT_ID, else the gcloud default project.
GKE_PROJECT_ID="${GKE_PROJECT_ID:-$(gcloud config get-value project 2>/dev/null || true)}"
: "${GKE_PROJECT_ID:?set GKE_PROJECT_ID or a default project (gcloud config set project <project>)}"
ADD_VCLUSTER_COUNT=0
# VCLUSTERS_PER_NODE=30
VCLUSTERS_PER_NODE=15

############################
# Parse arguments
############################

VERSION=""

while getopts c:z:v:t: opt; do
  case $opt in
    c) CLUSTER_NAME_PREFIX=$OPTARG ;;
    z) GKE_CLUSTER_ZONE=$OPTARG ;;
    v) ADD_VCLUSTER_COUNT=$OPTARG ;;
    t) VERSION=$OPTARG ;;
    *) exit 1 ;;
  esac
done

if [[ "$ADD_VCLUSTER_COUNT" -le 0 ]]; then
  echo "ERROR: number of vClusters to add must be provided with -v"
  exit 1
fi

############################
# Preconditions
############################

command -v vcluster >/dev/null || {
  echo "ERROR: vcluster CLI not found"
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

REPO_ROOT=$(git rev-parse --show-toplevel)

############################
# Cluster names & kubeconfigs
############################

CP_NAME="${CLUSTER_NAME_PREFIX}-nova-cp"
W_NAME="${CLUSTER_NAME_PREFIX}-nova-workload"

CP_KUBECONFIG="${REPO_ROOT}/kubeconfig-${CP_NAME}"
W_KUBECONFIG="${REPO_ROOT}/kubeconfig-${W_NAME}"

NOVA_KUBECONFIG="${HOME}/.nova/gke_${GKE_PROJECT_ID}_${GKE_CLUSTER_ZONE}_${CP_NAME}/nova-kubeconfig"

############################
# Resolve Nova version
############################

if [[ -z "$VERSION" ]]; then
  # The Makefile is the single source of the version (and so of the image tags); it falls
  # back to v0.0.0-dev-<commit> when no nova-v* tag is reachable, e.g. before the first release.
  VERSION=$(make -s --no-print-directory -C "$(git rev-parse --show-toplevel)" print-NOVA_VERSION)
fi

############################
# Initialize measurement capture
############################

source "${REPO_ROOT}/scaletest/measure_common.sh"
measure_init

############################
# Find next vCluster index
############################

VCLUSTER_JSON=$(KUBECONFIG="${W_KUBECONFIG}" vcluster list --output json 2>/dev/null)

EXISTING_COUNT=$(echo "$VCLUSTER_JSON" | jq 'length')

# Start after the highest existing vcluster index, not the count. Using the
# count would collide with existing vClusters whenever there is a gap (a
# failed/aborted create or a manual delete), silently upgrading them instead
# of filling the gap.
EXISTING_MAX=$(
  echo "$VCLUSTER_JSON" \
    | jq -r '.[] | (.name // .Name)' \
    | sed -n 's/^vcluster-//p' \
    | sort -n | tail -1
)
EXISTING_MAX=${EXISTING_MAX:-0}

START_INDEX=$((EXISTING_MAX + 1))
END_INDEX=$((EXISTING_MAX + ADD_VCLUSTER_COUNT))

echo "Existing vClusters: ${EXISTING_COUNT}"
echo "Adding vClusters:   ${START_INDEX}..${END_INDEX}"

TOTAL_VCLUSTERS_AFTER_ADD=$((EXISTING_COUNT + ADD_VCLUSTER_COUNT))

# Capture baseline now that the current total is known. Label with the total
# (not the delta) so plots read against absolute vCluster count.
measure_capture "baseline-at-${EXISTING_COUNT}-vclusters"

############################
# Check if we need to add nodes
############################

CURRENT_NODE_COUNT=$(
  KUBECONFIG="${W_KUBECONFIG}" kubectl get nodes --no-headers | wc -l
)
REQUIRED_NODE_COUNT=$(( (TOTAL_VCLUSTERS_AFTER_ADD + VCLUSTERS_PER_NODE - 1) / VCLUSTERS_PER_NODE ))
NODES_TO_ADD=$((REQUIRED_NODE_COUNT - CURRENT_NODE_COUNT))

echo "Current vClusters:  ${EXISTING_COUNT}"
echo "After adding:        ${TOTAL_VCLUSTERS_AFTER_ADD}"
echo "Current nodes:       ${CURRENT_NODE_COUNT}"
echo "Required nodes:      ${REQUIRED_NODE_COUNT}"

if [[ "$NODES_TO_ADD" -gt 0 ]]; then
  echo "Adding ${NODES_TO_ADD} nodes to workload cluster..."
  
  KUBECONFIG="${W_KUBECONFIG}" gcloud container clusters resize "${W_NAME}" \
    --project "${GKE_PROJECT_ID}" --zone "${GKE_CLUSTER_ZONE}" \
    --num-nodes="${REQUIRED_NODE_COUNT}" \
    --quiet
  
  echo "Waiting for new nodes to be ready..."
  KUBECONFIG="${W_KUBECONFIG}" kubectl wait --for=condition=Ready nodes --all --timeout=300s
else
  echo "No additional nodes needed"
fi

############################
# Ensure Nova init secret exists
############################

until KUBECONFIG="${NOVA_KUBECONFIG}" kubectl get secret nova-cluster-init-kubeconfig -n elotl >/dev/null 2>&1; do
  echo "Waiting for nova-cluster-init-kubeconfig..."
  sleep 5
done

############################
# Source common functions
############################

source "${REPO_ROOT}/scaletest/vcluster_common.sh"

FAILED_VCLUSTERS=()

for i in $(seq "${START_INDEX}" "${END_INDEX}"); do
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

measure_capture "after-add-total-${TOTAL_VCLUSTERS_AFTER_ADD}-vclusters"

echo "Successfully added ${ADD_VCLUSTER_COUNT} new vClusters"
