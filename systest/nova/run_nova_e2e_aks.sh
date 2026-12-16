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
set -o pipefail # keep go test's exit status when its output is piped to tee
set -x

timeout="$1"; shift

REPO_ROOT=$(git rev-parse --show-toplevel)
CLUSTER_NAME_PREFIX="e2e-aks"
AKS_RESOURCE_GROUP="${AKS_RESOURCE_GROUP:-nova-e2e-rg}"
AKS_LOCATION="${AKS_LOCATION:-eastus}"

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
# Anything after -- is passed through to go test, e.g. -- -run TestFoo.
shift $((OPTIND - 1))

# The Makefile is the single source of the version (and so of the image tags); it falls
# back to v0.0.0-dev-<commit> when no nova-v* tag is reachable, e.g. before the first release.
VERSION=$(make -s --no-print-directory -C "$(git rev-parse --show-toplevel)" print-NOVA_VERSION)
CP_KUBECONFIG="${REPO_ROOT}/kubeconfig-e2e-test-aks-cp"
W1_KUBECONFIG="${REPO_ROOT}/kubeconfig-e2e-test-aks-w1"
W2_KUBECONFIG="${REPO_ROOT}/kubeconfig-e2e-test-aks-w2"
CP_NAME="${CLUSTER_NAME_PREFIX}-nova-cp"
W1_NAME="${CLUSTER_NAME_PREFIX}-nova-w1"
W2_NAME="${CLUSTER_NAME_PREFIX}-nova-w2"

# The tests name the Kind workload clusters; point them at the AKS clusters. Restore the
# files on exit, also when setup or the tests fail. The restore discards unstaged edits, so
# refuse to start when there are any.
if ! git -C "${REPO_ROOT}" diff --quiet -- pkg/e2etest/nova; then
  echo "ERROR: pkg/e2etest/nova has unstaged edits, which this script would discard; stage, commit or stash them first" >&2
  exit 1
fi
trap 'git -C "${REPO_ROOT}" checkout -- pkg/e2etest/nova' EXIT
if [[ "$OSTYPE" == "darwin"* ]]; then
  # macOS
  find "${REPO_ROOT}/pkg/e2etest/nova" -type f -exec env LC_ALL=C sed -i '' "s/kind-workload-1/${W1_NAME}/g" {} +
  find "${REPO_ROOT}/pkg/e2etest/nova" -type f -exec env LC_ALL=C sed -i '' "s/kind-workload-2/${W2_NAME}/g" {} +
else
  # Linux
  find "${REPO_ROOT}/pkg/e2etest/nova" -type f -exec sed -i "s/kind-workload-1/${W1_NAME}/g" {} +
  find "${REPO_ROOT}/pkg/e2etest/nova" -type f -exec sed -i "s/kind-workload-2/${W2_NAME}/g" {} +
fi

# Build the tests now, before the image builds and the clusters: compiling while the
# tests drive three clusters has run a standard runner out of resources. The go test
# below then only links the cached build.
go test -c -o /dev/null ./pkg/e2etest/nova

# SKIP_SETUP=true re-runs the tests on clusters left over from a previous run.
if [ "${SKIP_SETUP:-}" != "true" ]; then
  "${REPO_ROOT}/systest/nova/setup_e2e_test_aks.sh" -c "${CLUSTER_NAME_PREFIX}" -g "${AKS_RESOURCE_GROUP}" -l "${AKS_LOCATION}"
fi

TEST_LOG=$(mktemp)

env \
REPO_ROOT="${REPO_ROOT}" \
CP_KUBECONFIG="${CP_KUBECONFIG}" \
WORKLOAD_KUBECONFIG_1="${W1_KUBECONFIG}" \
WORKLOAD_KUBECONFIG_2="${W2_KUBECONFIG}" \
NOVA_KUBECONFIG="${HOME}/.nova/${CP_NAME}/nova-kubeconfig" \
NOVA_E2E_WORKLOAD1_NAME="${W1_NAME}" \
NOVA_E2E_WORKLOAD2_NAME="${W2_NAME}" \
CLOUDPROVIDER_E2E_TEST="true" \
  go test -vet=off $timeout ./pkg/e2etest/nova -e2etest -e2e-existing-clusters -v "$@" 2>&1 | tee "${TEST_LOG}"

# Fail if no test ran, e.g. because a flag change made them all skip.
if ! grep -q -- '--- PASS: Test' "${TEST_LOG}"; then
  echo "ERROR: no e2e test passed; all selected tests were skipped" >&2
  exit 1
fi
