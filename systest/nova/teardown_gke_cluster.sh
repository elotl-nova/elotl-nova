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
GKE_CLUSTER_ZONE="us-central1-a"
# GCP project that hosts the GKE clusters: GKE_PROJECT_ID, else the gcloud default project.
GKE_PROJECT_ID="${GKE_PROJECT_ID:-$(gcloud config get-value project 2>/dev/null || true)}"
: "${GKE_PROJECT_ID:?set GKE_PROJECT_ID or a default project (gcloud config set project <project>)}"

# Parse arguments
while getopts c:z: opt; do
  case $opt in
  c)
    CLUSTER_NAME_PREFIX=$OPTARG
    ;;
  z)
    GKE_CLUSTER_ZONE=$OPTARG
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

echo "--- deleting $CP_NAME, $W1_NAME, and $W2_NAME GKE clusters..."

gcloud container clusters delete --quiet "$CP_NAME" --project "${GKE_PROJECT_ID}" --zone "${GKE_CLUSTER_ZONE}" &
PID_CP=$!

gcloud container clusters delete --quiet "$W1_NAME" --project "${GKE_PROJECT_ID}" --zone "${GKE_CLUSTER_ZONE}" &
PID_W1=$!

gcloud container clusters delete --quiet "$W2_NAME" --project "${GKE_PROJECT_ID}" --zone "${GKE_CLUSTER_ZONE}" &
PID_W2=$!

# Wait for all deletions to finish
wait $PID_CP
wait $PID_W1
wait $PID_W2

echo "--- All GKE clusters deleted."
