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
# GKE Scale Test Teardown
############################

############################
# Defaults & constants
############################

CLUSTER_NAME_PREFIX="scale"
GKE_CLUSTER_ZONE="us-central1-a"
# GCP project that hosts the GKE clusters: GKE_PROJECT_ID, else the gcloud default project.
GKE_PROJECT_ID="${GKE_PROJECT_ID:-$(gcloud config get-value project 2>/dev/null || true)}"
: "${GKE_PROJECT_ID:?set GKE_PROJECT_ID or a default project (gcloud config set project <project>)}"
FORCE=false

############################
# Parse arguments
############################

while getopts c:z:f opt; do
  case $opt in
    c) CLUSTER_NAME_PREFIX=$OPTARG ;;
    z) GKE_CLUSTER_ZONE=$OPTARG ;;
    f) FORCE=true ;;
    *) exit 1 ;;
  esac
done

############################
# Preconditions
############################

command -v gcloud >/dev/null || {
  echo "ERROR: gcloud CLI not found"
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

############################
# Derived values
############################

REPO_ROOT=$(git rev-parse --show-toplevel)

CP_NAME="${CLUSTER_NAME_PREFIX}-nova-cp"
W_NAME="${CLUSTER_NAME_PREFIX}-nova-workload"

CP_KUBECONFIG="${REPO_ROOT}/kubeconfig-${CP_NAME}"
W_KUBECONFIG="${REPO_ROOT}/kubeconfig-${W_NAME}"

echo "Will destroy:"
echo "  Control plane cluster: ${CP_NAME}"
echo "  Workload cluster:     ${W_NAME}"
echo "  Zone:                 ${GKE_CLUSTER_ZONE}"

############################
# Confirmation
############################

if [[ "${FORCE}" != "true" ]]; then
  read -r -p "Are you sure you want to delete these clusters? [y/N] " response
  case "$response" in
    [yY][eE][sS]|[yY]) ;;
    *) echo "Aborted."; exit 0 ;;
  esac
fi

############################
# Disconnect vClusters first
############################

echo "Disconnecting vClusters..."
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
# Delete GKE clusters
############################

echo "Deleting workload cluster ${W_NAME}..."
gcloud container clusters delete "${W_NAME}" \
  --project "${GKE_PROJECT_ID}" --zone "${GKE_CLUSTER_ZONE}" \
  --quiet || true

echo "Deleting control plane cluster ${CP_NAME}..."
gcloud container clusters delete "${CP_NAME}" \
  --project "${GKE_PROJECT_ID}" --zone "${GKE_CLUSTER_ZONE}" \
  --quiet || true

############################
# Clean up local files
############################

echo "Cleaning up local kubeconfig files..."
rm -f "${CP_KUBECONFIG}" "${W_KUBECONFIG}"
rm -f "${REPO_ROOT}"/kubeconfig-vcluster-*

# Clean up Nova kubeconfig directory
NOVA_DIR="${HOME}/.nova/gke_${GKE_PROJECT_ID}_${GKE_CLUSTER_ZONE}_${CP_NAME}"
if [[ -d "${NOVA_DIR}" ]]; then
  echo "Removing Nova config directory: ${NOVA_DIR}"
  rm -rf "${NOVA_DIR}"
fi

echo "Teardown complete"
