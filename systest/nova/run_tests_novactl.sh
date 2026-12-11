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


set -e
set -x

run_go_test() {
	local shuffle_seed="${GO_TEST_SHUFFLE_SEED:=on}"
	local repo_root=$(git rev-parse --show-toplevel)

	env \
		REPO_ROOT="${repo_root}" \
		CP_KUBECONFIG="${repo_root}/kubeconfig-cp" \
		WORKLOAD_KUBECONFIG_1="${repo_root}/kubeconfig-workload-1" \
		WORKLOAD_KUBECONFIG_2="${repo_root}/kubeconfig-workload-2" \
		NOVA_KUBECONFIG="${HOME}/.nova/nova/nova-kubeconfig" \
		AGENT_IMAGE_REPO="${AGENT_IMAGE_REPO:-$(make -s --no-print-directory -C "${repo_root}" print-NOVA_AGENT_REPO)}" \
		go test ./pkg/e2etest/nova -e2etest -shuffle="$shuffle_seed" -v $@
}

if [ -z "${GO_TEST_JSON_OUTPUT:-}" ]; then
	run_go_test $@
else
	run_go_test -json $@ >"$GO_TEST_JSON_OUTPUT"
fi
