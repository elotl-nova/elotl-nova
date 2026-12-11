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
# Stop the simulated vCenter and the adapter processes started by setup_vmware_drs_sim.sh, and remove the
# VM requests and policy from Nova. Leaves the kind clusters running (use ../teardown_kind_cluster.sh for those).

set -uo pipefail
source "$(dirname "${BASH_SOURCE[0]}")/common.sh"

echo "--- stopping adapter processes"
for name in placer sync-1 sync-2 vcsim; do stop_bg "$name"; done

if [ -s "$NOVA_KUBECONFIG" ]; then
	echo "--- removing VM requests and policy from Nova"
	knova delete namespace "$VM_REQUEST_NAMESPACE" --ignore-not-found --wait=false >/dev/null 2>&1
	knova delete schedulepolicy vmware-drs-policy --ignore-not-found >/dev/null 2>&1
fi

for kc in kw1 kw2; do
	$kc get nodes >/dev/null 2>&1 || continue
	echo "--- removing shadow nodes and placeholder pods from $kc"
	$kc delete namespace "$PLACEHOLDER_NAMESPACE" --ignore-not-found --wait=false >/dev/null 2>&1
	$kc delete nodes -l vmware.elotl.co/managed-by=vmware-drs-sync >/dev/null 2>&1
done

echo "--- logs kept in ${VMWARE_DRS_STATE_DIR}"
