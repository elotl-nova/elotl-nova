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
VCLUSTERS_PER_NODE=15

############################
# Parse arguments
############################

while getopts c:z:n: opt; do
  case $opt in
    c) CLUSTER_NAME_PREFIX=$OPTARG ;;
    z) GKE_CLUSTER_ZONE=$OPTARG ;;
    n) DESIRED_NODE_COUNT=$OPTARG ;;
    *) exit 1 ;;
  esac
done

if [[ -z "${DESIRED_NODE_COUNT:-}" ]]; then
  echo "ERROR: desired node count must be provided with -n"
  exit 1
fi

############################
# Preconditions
############################

command -v gcloud >/dev/null || {
  echo "ERROR: gcloud CLI not found"
  exit 1
}

############################
# Derived values
############################

REPO_ROOT=$(git rev-parse --show-toplevel)
W_NAME="${CLUSTER_NAME_PREFIX}-nova-workload"
W_KUBECONFIG="${REPO_ROOT}/kubeconfig-${W_NAME}"

############################
# Get current node count
############################

CURRENT_NODE_COUNT=$(
  KUBECONFIG="${W_KUBECONFIG}" kubectl get nodes --no-headers | wc -l
)

echo "Current nodes:  ${CURRENT_NODE_COUNT}"
echo "Desired nodes:  ${DESIRED_NODE_COUNT}"

if [[ "$CURRENT_NODE_COUNT" -eq "$DESIRED_NODE_COUNT" ]]; then
  echo "Node count already at desired level"
  exit 0
fi

############################
# Resize workload cluster
############################

echo "Resizing workload cluster from ${CURRENT_NODE_COUNT} to ${DESIRED_NODE_COUNT} nodes..."

KUBECONFIG="${W_KUBECONFIG}" gcloud container clusters resize "${W_NAME}" \
  --project "${GKE_PROJECT_ID}" --zone "${GKE_CLUSTER_ZONE}" \
  --num-nodes="${DESIRED_NODE_COUNT}" \
  --quiet

echo "Waiting for nodes to reach desired state..."
KUBECONFIG="${W_KUBECONFIG}" kubectl wait --for=condition=Ready nodes --all --timeout=600s

FINAL_NODE_COUNT=$(
  KUBECONFIG="${W_KUBECONFIG}" kubectl get nodes --no-headers | wc -l
)

echo "Resize complete. Final node count: ${FINAL_NODE_COUNT}"
