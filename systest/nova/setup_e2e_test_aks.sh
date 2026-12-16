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

CLUSTER_NAME_PREFIX="e2e-aks"
AKS_RESOURCE_GROUP="${AKS_RESOURCE_GROUP:-nova-e2e-rg}"
AKS_LOCATION="${AKS_LOCATION:-eastus}"
AKS_NODE_VM_SIZE="${AKS_NODE_VM_SIZE:-Standard_D4s_v5}"

# Parse arguments
while getopts c:g:l: opt; do
  case $opt in
  c)
    CLUSTER_NAME_PREFIX=$OPTARG
    ;;
  g)
    AKS_RESOURCE_GROUP=$OPTARG
    ;;
  l)
    AKS_LOCATION=$OPTARG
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
CP_KUBECONFIG="${REPO_ROOT}/kubeconfig-e2e-test-aks-cp"
W1_KUBECONFIG="${REPO_ROOT}/kubeconfig-e2e-test-aks-w1"
W2_KUBECONFIG="${REPO_ROOT}/kubeconfig-e2e-test-aks-w2"

CP_NAME="${CLUSTER_NAME_PREFIX}-nova-cp"
W1_NAME="${CLUSTER_NAME_PREFIX}-nova-w1"
W2_NAME="${CLUSTER_NAME_PREFIX}-nova-w2"

make nova-images push-nova-images
# The clusters pull the images from the registry, so the local copies and the build cache
# can go before the e2e tests run. Opt-in: CI sets it; a developer's local Docker is left
# alone.
if [ "${E2E_PRUNE_DOCKER_AFTER_PUSH:-}" = "true" ]; then
  df -h / || true # with the df below, shows how much the prune frees
  docker builder prune --all --force
  docker image prune --all --force
fi
# Disk left for the e2e test run; a full disk kills the CI runner without a log.
df -h / || true

az group create --name "${AKS_RESOURCE_GROUP}" --location "${AKS_LOCATION}" --output none

# Fail fast when Azure never finishes a cluster create (one create has been seen to stay
# "in progress" for over an hour while the other two finished in minutes). The e2e
# workflow's teardown step deletes any cluster left behind. timeout(1) may be missing
# on macOS; there the create runs without a limit.
AKS_CREATE_TIMEOUT="${AKS_CREATE_TIMEOUT:-30m}"
if command -v timeout >/dev/null 2>&1; then
  create_limit=(timeout "${AKS_CREATE_TIMEOUT}")
else
  create_limit=()
fi

# Create all three clusters in parallel
create_cluster() {
  if ! "${create_limit[@]}" az aks create \
    --resource-group "${AKS_RESOURCE_GROUP}" \
    --name "$1" \
    --location "${AKS_LOCATION}" \
    --node-count 3 \
    --node-vm-size "${AKS_NODE_VM_SIZE}" \
    --no-ssh-key \
    --output none; then
    echo "--- creating AKS cluster $1 failed or did not finish within ${AKS_CREATE_TIMEOUT}" >&2
    return 1
  fi
}

create_cluster "${CP_NAME}" &
PID_CP=$!
create_cluster "${W1_NAME}" &
PID_W1=$!
create_cluster "${W2_NAME}" &
PID_W2=$!

wait $PID_CP
wait $PID_W1
wait $PID_W2

# Write one kubeconfig per cluster; the context is named after the cluster.
get_credentials() {
  az aks get-credentials \
    --resource-group "${AKS_RESOURCE_GROUP}" \
    --name "$1" \
    --file "$2" \
    --overwrite-existing
}

get_credentials "${CP_NAME}" "${CP_KUBECONFIG}"
get_credentials "${W1_NAME}" "${W1_KUBECONFIG}"
get_credentials "${W2_NAME}" "${W2_KUBECONFIG}"

CP_CONTEXT=$(KUBECONFIG=${CP_KUBECONFIG} kubectl config current-context)
W1_CONTEXT=$(KUBECONFIG=${W1_KUBECONFIG} kubectl config current-context)
W2_CONTEXT=$(KUBECONFIG=${W2_KUBECONFIG} kubectl config current-context)

KUBECONFIG="${CP_KUBECONFIG}" kubectl nova install cp \
    --image-repository "${SCHEDULER_IMAGE_REPO}" \
    --image-tag "${VERSION}" \
    --image-pull-policy=IfNotPresent \
    --context "${CP_CONTEXT}" \
    "${CP_CONTEXT}"

NOVA_KUBECONFIG="${HOME}/.nova/${CP_CONTEXT}/nova-kubeconfig"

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
