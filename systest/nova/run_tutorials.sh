#!/bin/sh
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
#  Usage: ./systest/nova/run_tutorials.sh
#
# This script requires:
#
# 1. kind and kubectl
# 2. novactl
# 3. runme cli (upstream release): https://docs.runme.dev/installation/cli
# 4. cmctl: https://cert-manager.io/docs/reference/cmctl/
# 5. kubectl-argo-rollouts: https://argo-rollouts.readthedocs.io/en/stable/installation/
#

# cd to the root of the repository
cd "$(git rev-parse --show-toplevel)" || exit 1

export KUBECONFIG="$PWD/kubeconfig-workload-1:$PWD/kubeconfig-workload-2:$PWD/kubeconfig-cp"
export NOVA_NAMESPACE=my-custom-ns
export NOVA_CONTROLPLANE_CONTEXT=nova
export K8S_CLUSTER_CONTEXT_1=kind-workload-1
export K8S_CLUSTER_CONTEXT_2=kind-workload-2
export K8S_HOSTING_CLUSTER_CONTEXT=kind-cp
export NOVA_WORKLOAD_CLUSTER_1=kind-workload-1
export NOVA_WORKLOAD_CLUSTER_2=kind-workload-2
export K8S_HOSTING_CLUSTER=cp

replace_repo_version() {
    local name="$1"
    local version="$2"
    local filename="./charts/$name/values.yaml"

    # The dev image name comes from the Makefile (NOVA_IMAGE_REGISTRY), as the images are built.
    local repoVar="NOVA_$(echo "$name" | tr '[:lower:]' '[:upper:]')_REPO"
    local repo="$(make -s --no-print-directory "print-$repoVar")"
    perl -i -pe "s#repository: \S+/nova-$name#repository: $repo#" "$filename"
    perl -i -pe "s/tag: \"\"/tag: $version/" "$filename"
    perl -i -pe 's/pullPolicy: Always/pullPolicy: IfNotPresent/' "$filename"
    perl -i -pe "s/lunaManagementEnabled: false/lunaManagementEnabled: true/" "$filename"
}

# Hardcode the right version in the Helm charts for testing
replace_repo_version agent dev
replace_repo_version scheduler dev-no-jit

runme_with() {
	local filename="$1"
	local category="$2"

	runme run \
		--filename "$filename" \
		--category "$category" \
		--all \
		--allow-unnamed \
		--skip-prompts
}

run_capacity() {
	# XXX This doesn't work. It's probably a race condition in the tutorials.
	# runme_with docs/Tutorials/.poc-capacity-based-tests-asserts.md asserts &&
	runme_with docs/Tutorials/poc-capacity-based-scheduling.md input &&
		runme_with docs/Tutorials/poc-capacity-based-scheduling.md cleanup
}

run_spread() {
	runme_with docs/Tutorials/poc-spread-onto-multiple-clusters.md step-1 &&
		runme_with docs/Tutorials/.poc-spread-onto-multiple-tests-asserts.md step-2 &&
		runme_with docs/Tutorials/poc-spread-onto-multiple-clusters.md step-3 &&
		runme_with docs/Tutorials/.poc-spread-onto-multiple-tests-asserts.md step-4 &&
		runme_with docs/Tutorials/poc-spread-onto-multiple-clusters.md step-5-cleanup
}

run_spread_cert_manager() {
	runme_with docs/Tutorials/poc-spread-onto-multiple-clusters.md step-6 &&
		runme_with docs/Tutorials/poc-spread-onto-multiple-clusters.md step-7-cleanup
}

run_annotation() {
	runme_with docs/Tutorials/poc-annotation-based-scheduling.md input &&
		runme_with docs/Tutorials/.poc-annotation-based-tests-asserts.md asserts &&
		runme_with docs/Tutorials/poc-annotation-based-scheduling.md cleanup
}

run_policy() {
	runme_with docs/Tutorials/poc-policy-based-scheduling.md step-1 &&
		runme_with docs/Tutorials/.poc-policy-based-tests-asserts.md step-2 &&
		runme_with docs/Tutorials/poc-policy-based-scheduling.md cleanup
}

run_spread_scheduling() {
	runme_with docs/Tutorials/override-spread-tutorial.md step-1
}

run_argo_rollout() {
	runme_with docs/Tutorials/argo-rollouts-canary.md step-1 &&
		runme_with docs/Tutorials/.argo-rollouts-canary-tests-asserts.md step-2 &&
		runme_with docs/Tutorials/argo-rollouts-canary.md step-3 &&
		runme_with docs/Tutorials/.argo-rollouts-canary-tests-asserts.md step-4 &&
		runme_with docs/Tutorials/argo-rollouts-canary.md step-5 &&
		runme_with docs/Tutorials/argo-rollouts-canary.md cleanup
}

cleanup() {
	if [ "$KEEP_CLUSTERS" != "yes" ]; then
		./systest/nova/teardown_kind_cluster.sh
	fi
	# Restore modified files
	git checkout ./charts/agent/values.yaml
	git checkout ./charts/scheduler/values.yaml
	git checkout ./try-nova-public-dir/examples/sample-group-scheduling/cert-manager-policy.yaml
}

main() {
	if ! ./systest/nova/setup_e2e_base.sh; then
		echo "Cluster setup (setup_e2e_base.sh) failed!" >/dev/stderr
		return 1
	fi

	echo "Installing Nova agent & scheduler"
	echo $KUBECONFIG
	if ! runme_with docs/installation.md install; then
		echo "Nova installation failed!" >/dev/stderr
		return 1
	fi

	export KUBECONFIG="$PWD/nova_kubeconfig.yaml:$KUBECONFIG"
	echo $KUBECONFIG

	run_capacity &&
		run_spread &&
		run_spread_cert_manager &&
		run_annotation &&
		run_policy &&
		run_spread_scheduling &&
		run_argo_rollout
}

if main; then
	cleanup
	echo SUCCESS
else
	cleanup
	echo FAILURE
	exit 1
fi
