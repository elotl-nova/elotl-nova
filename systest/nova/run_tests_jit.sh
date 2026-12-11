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

#
# run_tests_jit.sh
#
# Prerequisites: kind clusters (cp, workload-1, workload-2) already set up
# via setup_e2e_test_novactl.sh and nova-scheduler/nova-agent already running.
#
# Usage:
#   export IMAGE_TAG=<tag>   # required: the nova image tag
#   ./systest/nova/run_tests_jit.sh
#

set -euo pipefail

REPO_ROOT=$(git rev-parse --show-toplevel)
SCRIPT_DIR="${REPO_ROOT}/systest/nova"
# The JIT tests restart the scheduler with this agent image (NOVA_IMAGE_REGISTRY in the Makefile).
export AGENT_IMAGE_REPO="${AGENT_IMAGE_REPO:-$(make -s --no-print-directory -C "${REPO_ROOT}" print-NOVA_AGENT_REPO)}"

if [[ -z "${IMAGE_TAG:-}" ]]; then
	echo "ERROR: IMAGE_TAG is not set. Export it before running this script."
	exit 1
fi

run_tests_jit() {
	env \
		NOVA_KUBECONFIG="${HOME}/.nova/nova/nova-kubeconfig" \
		"${SCRIPT_DIR}/run_tests_novactl.sh" \
		-e2etest-jit=true \
		-run "$@"
}

run_DisconnectingAndStandbyCluster() {
	echo "=== JIT test 1/3: DisconnectingAndStandbyCluster ==="
	run_tests_jit DisconnectingAndStandbyCluster
}

run_TestDeleteStandbyCluster() {
	echo "=== JIT test 2/3: TestDeleteStandbyCluster ==="
	run_tests_jit TestDeleteStandbyCluster

	# Refresh kubeconfigs after delete/recreate — workload clusters may have been recreated
	kind get kubeconfig --name=workload-1 >"${REPO_ROOT}/kubeconfig-workload-1"
	kind get kubeconfig --name=workload-2 >"${REPO_ROOT}/kubeconfig-workload-2"
}

run_TestCreateCluster() {
	echo "=== JIT test 3/3: TestCreateCluster ==="
	run_tests_jit TestCreateCluster
}

run_DisconnectingAndStandbyCluster
run_TestDeleteStandbyCluster
run_TestCreateCluster

echo "=== All JIT tests passed ==="
