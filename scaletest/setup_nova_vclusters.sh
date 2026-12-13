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
VCLUSTER_COUNT=0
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
    v) VCLUSTER_COUNT=$OPTARG ;;
    t) VERSION=$OPTARG ;;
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

command -v git >/dev/null || {
  echo "ERROR: git CLI not found"
  exit 1
}

# Verify we're in a git repository
git rev-parse --git-dir >/dev/null || {
  echo "ERROR: not in a git repository"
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

NODE_COUNT=$(( (VCLUSTER_COUNT + VCLUSTERS_PER_NODE - 1) / VCLUSTERS_PER_NODE ))

CP_NAME="${CLUSTER_NAME_PREFIX}-nova-cp"
W_NAME="${CLUSTER_NAME_PREFIX}-nova-workload"

CP_KUBECONFIG="${REPO_ROOT}/kubeconfig-${CP_NAME}"
W_KUBECONFIG="${REPO_ROOT}/kubeconfig-${W_NAME}" 

echo "Will create:"
echo "  Control plane cluster: ${CP_NAME}"
echo "  Workload cluster:     ${W_NAME} (${NODE_COUNT} nodes)"
echo "  vClusters:            ${VCLUSTER_COUNT}"

############################
# Build & push images
############################

# make nova-images push-nova-images

############################
# Create GKE clusters
############################

KUBECONFIG="${CP_KUBECONFIG}" gcloud container clusters create "${CP_NAME}" \
  --project "${GKE_PROJECT_ID}" --zone "${GKE_CLUSTER_ZONE}" \
  --num-nodes=2

KUBECONFIG="${W_KUBECONFIG}" gcloud container clusters create "${W_NAME}" \
  --project "${GKE_PROJECT_ID}" --zone "${GKE_CLUSTER_ZONE}" \
  --num-nodes="${NODE_COUNT}" \
  --machine-type=e2-standard-16 \
  --enable-ip-alias \
  --max-pods-per-node=256
  
# --spot
# --machine-type=e2-standard-8
# --machine-type=e2-highmem-8

# Explicitly get credentials to ensure kubeconfig files exist
echo "Retrieving credentials for GKE clusters..."
KUBECONFIG="${CP_KUBECONFIG}" gcloud container clusters get-credentials "${CP_NAME}" --project "${GKE_PROJECT_ID}" --zone "${GKE_CLUSTER_ZONE}"
KUBECONFIG="${W_KUBECONFIG}" gcloud container clusters get-credentials "${W_NAME}" --project "${GKE_PROJECT_ID}" --zone "${GKE_CLUSTER_ZONE}"

############################
# Install Nova control plane
############################

KUBECONFIG="${CP_KUBECONFIG}" kubectl nova install cp \
  --image-repository "${SCHEDULER_IMAGE_REPO}" \
  --image-tag "${VERSION}" \
  --context "gke_${GKE_PROJECT_ID}_${GKE_CLUSTER_ZONE}_${CP_NAME}" \
  "gke_${GKE_PROJECT_ID}_${GKE_CLUSTER_ZONE}_${CP_NAME}"

NOVA_KUBECONFIG="${HOME}/.nova/gke_${GKE_PROJECT_ID}_${GKE_CLUSTER_ZONE}_${CP_NAME}/nova-kubeconfig"

############################
# Initialize measurement capture
############################

source "${REPO_ROOT}/scaletest/measure_common.sh"
measure_init_fresh

############################
# Wait for init secret
############################

until KUBECONFIG="${NOVA_KUBECONFIG}" kubectl get secret nova-cluster-init-kubeconfig -n elotl >/dev/null 2>&1; do
  echo "Waiting for nova-cluster-init-kubeconfig..."
  sleep 5
done

############################
# Capture baseline metrics (before creating vClusters)
############################

measure_capture "baseline-${VCLUSTER_COUNT}-vclusters"

############################
# Source common functions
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
