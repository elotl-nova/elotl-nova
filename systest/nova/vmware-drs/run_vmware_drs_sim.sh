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
# One-shot: create the kind Nova environment with schedule-only agents, set up the simulated VMware fleet,
# run the placement scenarios, and tear everything down.
#
#   SKIP_NOVA_SETUP=yes  reuse existing kind clusters (cp, workload-1, workload-2)
#   KEEP_CLUSTERS=yes    leave the kind clusters and simulator running afterwards
#   NOVA_CAPACITY_RESERVATION_TTL=<duration>  nova-scheduler capacity reservation TTL (default 90s; 0 disables)
#
# On Apple Silicon, export DOCKER_BUILD_EXTRA_ARGS=--platform=linux/arm64 first.

set -euo pipefail
source "$(dirname "${BASH_SOURCE[0]}")/common.sh"

if [ "${SKIP_NOVA_SETUP:-}" != yes ]; then
	export NOVA_ORCHESTRATION_ENABLED=false NOVA_RESCHEDULING_ENABLED=false
	export NOVA_CAPACITY_RESERVATION_TTL
	export IMAGE_TAG="${IMAGE_TAG:-$(make -s -C "$REPO_ROOT" get-nova-image-tag)}"
	export SKIP_PRELOAD_TEST_IMAGES=true
	"${REPO_ROOT}/systest/nova/setup_e2e_test_novactl.sh"
fi

"${VMWARE_DRS_DIR}/setup_vmware_drs_sim.sh"

set +e
"${VMWARE_DRS_DIR}/run_vmware_drs_sim_test.sh"
status=$?
set -e

if [ "${KEEP_CLUSTERS:-}" != yes ]; then
	"${VMWARE_DRS_DIR}/teardown_vmware_drs_sim.sh"
	"${REPO_ROOT}/systest/nova/teardown_kind_cluster.sh"
fi
exit $status
