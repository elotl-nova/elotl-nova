#!/usr/bin/env sh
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

CLUSTER_NAME_PREFIX="e2e-aks"
AKS_RESOURCE_GROUP="${AKS_RESOURCE_GROUP:-nova-e2e-rg}"

# Parse arguments
while getopts c:g: opt; do
  case $opt in
  c)
    CLUSTER_NAME_PREFIX=$OPTARG
    ;;
  g)
    AKS_RESOURCE_GROUP=$OPTARG
    ;;
  *)
    echo "Invalid flag $opt"
    exit 1
    ;;
  esac
done

CP_NAME="${CLUSTER_NAME_PREFIX}-nova-cp"
W1_NAME="${CLUSTER_NAME_PREFIX}-nova-w1"
W2_NAME="${CLUSTER_NAME_PREFIX}-nova-w2"

echo "--- deleting $CP_NAME, $W1_NAME, and $W2_NAME AKS clusters..."

# Clusters may not exist (e.g. setup failed early); --yes skips the prompt.
for name in "$CP_NAME" "$W1_NAME" "$W2_NAME"; do
  az aks delete --resource-group "${AKS_RESOURCE_GROUP}" --name "$name" --yes &
done

# Plain wait: a cluster that never got created must not fail the teardown.
wait

echo "--- All AKS clusters deleted."
