#!/bin/bash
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
set -x

# Tests expect the Luna management label webhook, which the chart leaves off by default.
export NOVA_LUNA_MANAGEMENT_ENABLED="${NOVA_LUNA_MANAGEMENT_ENABLED:-true}"

CLUSTER_NAME_PREFIX="e2e"
REGION="eu-central-1"

# Parse arguments
while getopts c:r: opt; do
  case $opt in
  c)
    CLUSTER_NAME_PREFIX=$OPTARG
    ;;
  r)
    REGION=$OPTARG
    ;;
  *)
    echo "Invalid flag $opt"
    exit 1
    ;;
  esac
done

if [ -z "$DOCKER_USERNAME" -o -z "$DOCKER_PASSWORD" ]
then
	echo 'Environment variables DOCKER_USERNAME and/or DOCKER_PASSWORD missing'
	exit 1
fi

REPO_ROOT=$(git rev-parse --show-toplevel)
# Nova image names come from the Makefile (NOVA_IMAGE_REGISTRY).
SCHEDULER_IMAGE_REPO="${SCHEDULER_IMAGE_REPO:-$(make -s --no-print-directory -C "${REPO_ROOT}" print-NOVA_SCHEDULER_REPO)}"
AGENT_IMAGE_REPO="${AGENT_IMAGE_REPO:-$(make -s --no-print-directory -C "${REPO_ROOT}" print-NOVA_AGENT_REPO)}"
# The Makefile is the single source of the version (and so of the image tags); it falls
# back to v0.0.0-dev-<commit> when no nova-v* tag is reachable, e.g. before the first release.
VERSION=$(make -s --no-print-directory -C "$(git rev-parse --show-toplevel)" print-NOVA_VERSION)
CP_KUBECONFIG="${REPO_ROOT}/kubeconfig-e2e-test-eks-cp"
W1_KUBECONFIG="${REPO_ROOT}/kubeconfig-e2e-test-eks-w1"
W2_KUBECONFIG="${REPO_ROOT}/kubeconfig-e2e-test-eks-w2"

CP_NAME="${CLUSTER_NAME_PREFIX}-nova-cp"
W1_NAME="${CLUSTER_NAME_PREFIX}-nova-w1"
W2_NAME="${CLUSTER_NAME_PREFIX}-nova-w2"

make nova-images push-nova-images

export CP_NAME
export W1_NAME
export W2_NAME
export REGION

SCRIPT_DIR=$(dirname "$0")

# Create clusters in parallel
create_cluster() {
  local name=$1
  local kubeconfig=$2
  local yaml=$3

  filled="${SCRIPT_DIR}/${yaml}-filled.yaml"
  envsubst < "${SCRIPT_DIR}/${yaml}.yaml" > "$filled"
  KUBECONFIG="$kubeconfig" eksctl create cluster -f "$filled"
  rm "$filled"
}

create_cluster "$CP_NAME" "$CP_KUBECONFIG" "e2e-ekscluster-cp" &
PID_CP=$!
create_cluster "$W1_NAME" "$W1_KUBECONFIG" "e2e-ekscluster-w1" &
PID_W1=$!
create_cluster "$W2_NAME" "$W2_KUBECONFIG" "e2e-ekscluster-w2" &
PID_W2=$!

wait $PID_CP
wait $PID_W1
wait $PID_W2

# Update kubeconfigs
KUBECONFIG=${CP_KUBECONFIG} aws eks update-kubeconfig --region ${REGION} --name ${CP_NAME}
CP_CONTEXT=$(KUBECONFIG=${CP_KUBECONFIG} kubectl config current-context)
KUBECONFIG=${W1_KUBECONFIG} aws eks update-kubeconfig --region ${REGION} --name ${W1_NAME}
W1_CONTEXT=$(KUBECONFIG=${W1_KUBECONFIG} kubectl config current-context)
KUBECONFIG=${W2_KUBECONFIG} aws eks update-kubeconfig --region ${REGION} --name ${W2_NAME}
W2_CONTEXT=$(KUBECONFIG=${W2_KUBECONFIG} kubectl config current-context)

# Set default storageclass
KUBECONFIG="${CP_KUBECONFIG}" kubectl patch storageclass gp2 -p '{"metadata": {"annotations":{"storageclass.kubernetes.io/is-default-class":"true"}}}' --context "${CP_CONTEXT}"
KUBECONFIG="${W1_KUBECONFIG}" kubectl patch storageclass gp2 -p '{"metadata": {"annotations":{"storageclass.kubernetes.io/is-default-class":"true"}}}' --context "${W1_CONTEXT}"
KUBECONFIG="${W2_KUBECONFIG}" kubectl patch storageclass gp2 -p '{"metadata": {"annotations":{"storageclass.kubernetes.io/is-default-class":"true"}}}' --context "${W2_CONTEXT}"

# Install nova control plane
KUBECONFIG="${CP_KUBECONFIG}" kubectl nova install cp \
    --image-repository "${SCHEDULER_IMAGE_REPO}" \
    --image-pull-policy=IfNotPresent \
    --image-tag "${VERSION}" \
    --context "${CP_CONTEXT}" \
    ${CP_NAME}

NOVA_KUBECONFIG="${HOME}/.nova/${CP_NAME}/nova-kubeconfig"

# Function to wait for and apply the nova-cluster-init-kubeconfig secret to workload clusters
wait_nova_cluster_init() {
    local timeout="${NOVA_CLUSTER_INIT_TIMEOUT_SECONDS:-300}"
    local waited=0
    while ! KUBECONFIG="${NOVA_KUBECONFIG}" kubectl get secret nova-cluster-init-kubeconfig --namespace=elotl &>/dev/null; do
        if (( waited >= timeout )); then
            echo "Timed out after ${timeout}s waiting for nova-cluster-init-kubeconfig secret creation" >&2
            exit 1
        fi
        echo "Waiting for nova-cluster-init-kubeconfig secret creation"
        sleep 5
        waited=$((waited + 5))
    done
}

wait_nova_cluster_init

install_nova_agent() {
    local kubeconfig="$1"
    local context="$2"
    local name="$3"

    KUBECONFIG="$kubeconfig" kubectl create namespace elotl
    KUBECONFIG="${NOVA_KUBECONFIG}" kubectl get secret nova-cluster-init-kubeconfig --namespace=elotl -o yaml | \
        KUBECONFIG="$kubeconfig" kubectl apply -f -
    KUBECONFIG="$kubeconfig" kubectl nova install agent \
        --image-repository "${AGENT_IMAGE_REPO}" \
        --image-tag "${VERSION}" \
        --image-pull-policy IfNotPresent \
        --reschedule-initial-delay "10s" \
        --context "$context" \
        "$name"
}

install_nova_agent "$W1_KUBECONFIG" "$W1_CONTEXT" "$W1_NAME"
install_nova_agent "$W2_KUBECONFIG" "$W2_CONTEXT" "$W2_NAME"
