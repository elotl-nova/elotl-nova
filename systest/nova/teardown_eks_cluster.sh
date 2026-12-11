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

CP_NAME="${CLUSTER_NAME_PREFIX}-nova-cp"
W1_NAME="${CLUSTER_NAME_PREFIX}-nova-w1"
W2_NAME="${CLUSTER_NAME_PREFIX}-nova-w2"

# Update kubeconfigs
KUBECONFIG=${CP_KUBECONFIG} aws eks update-kubeconfig --region ${REGION} --name ${CP_NAME}
CP_CONTEXT=$(KUBECONFIG=${CP_KUBECONFIG} kubectl config current-context)
KUBECONFIG=${W1_KUBECONFIG} aws eks update-kubeconfig --region ${REGION} --name ${W1_NAME}
W1_CONTEXT=$(KUBECONFIG=${W1_KUBECONFIG} kubectl config current-context)
KUBECONFIG=${W2_KUBECONFIG} aws eks update-kubeconfig --region ${REGION} --name ${W2_NAME}
W2_CONTEXT=$(KUBECONFIG=${W2_KUBECONFIG} kubectl config current-context)

# Delete PVCs and PVs for each cluster
for cluster in \
  "$CP_KUBECONFIG:$CP_CONTEXT" \
  "$W1_KUBECONFIG:$W1_CONTEXT" \
  "$W2_KUBECONFIG:$W2_CONTEXT"; do

  IFS=":" read -r kubeconfig context <<EOF
$cluster
EOF

  echo "Deleting PVCs in context $context..."
  KUBECONFIG="$kubeconfig" kubectl delete pvc --all -A || true

  echo "Deleting PVs in context $context..."
  KUBECONFIG="$kubeconfig" kubectl delete pv --all || true
done

# Delete clusters
echo "--- deleting $CP_NAME, $W1_NAME, and $W2_NAME eks clusters in parallel..."

eksctl delete cluster --region "${REGION}" --name "${CP_NAME}" &
PID_CP=$!

eksctl delete cluster --region "${REGION}" --name "${W1_NAME}" &
PID_W1=$!

eksctl delete cluster --region "${REGION}" --name "${W2_NAME}" &
PID_W2=$!

# Wait for all deletions to finish
wait $PID_CP
wait $PID_W1
wait $PID_W2

echo "--- All clusters deleted."

rm -rf "${TMPDIR}"