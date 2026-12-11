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


set -ex

# (Pawel)
# Unfortunately there are some hacks needed to setup two kind cluster where one can reach Nova API Server over NodePort
# and at the same time user can reach Nova API Server over MetalLB IP.
# This requires generating kube-apiserver-csr with both MetalLB IP and kind-cp node IP.
# Additionally, we want to have two different kubeconfigs for Nova Control Plane:
# 1. For Nova Agent, which will talk to Nova API Server over kind-cp-node-ip:NodePort
# 2. For human user, which will talk to Nova API Server over MetalLB IP.
export KUBECONFIG=./kubeconfig-e2e-test
REPO_ROOT=$(git rev-parse --show-toplevel)

"${REPO_ROOT}/systest/nova/raise_inotify_limits.sh"

## Bootstrap two kind clusters
source ${REPO_ROOT}/try-nova-public-dir/scripts/setup_kind_cluster.sh.inc

: ${IMAGE_TAG:="dev"}

export SCHEDULER_IMAGE_TAG=${IMAGE_TAG}
# Nova image names come from the Makefile (NOVA_IMAGE_REGISTRY).
export SCHEDULER_IMAGE_REPO="${SCHEDULER_IMAGE_REPO:-$(make -s --no-print-directory -C "${REPO_ROOT}" print-NOVA_SCHEDULER_REPO)}"
export AGENT_IMAGE_TAG=${IMAGE_TAG}
export AGENT_IMAGE_REPO="${AGENT_IMAGE_REPO:-$(make -s --no-print-directory -C "${REPO_ROOT}" print-NOVA_AGENT_REPO)}"

# XXX we use dev-no-jit scheduler because it's much faster to build.
if [ -z "${SKIP_NOVA_SCHEDULER_BUILD:-}" ]; then
	# build scheduler and agent images, load them into clusters
	env NOVA_VERSION=${SCHEDULER_IMAGE_TAG} make "image-nova-scheduler-no-jit"
fi
"${REPO_ROOT}/try-nova-public-dir/scripts/kind_load_image.sh" cp "${SCHEDULER_IMAGE_REPO}:dev-no-jit" &&
	echo "${SCHEDULER_IMAGE_REPO}:dev-no-jit loaded in kind-cp" >/dev/stderr
"${REPO_ROOT}/systest/nova/build_and_copy_nova_images_to.sh" ${AGENT_IMAGE_TAG} "agent" "workload-1" "workload-2"
