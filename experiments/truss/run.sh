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

# Nova schedules a Truss model server onto one of two kind workload clusters.
#
#   ./run.sh up            create kind clusters + Nova (try-nova trial setup)
#   ./run.sh build         build the Truss image and load it into both workload clusters
#   ./run.sh deploy        apply the SchedulePolicy (target: $TARGET_CLUSTER) and the Truss workload via Nova
#   ./run.sh status        show where Nova placed the workload
#   ./run.sh test          port-forward to the placed Service and send a prediction
#   ./run.sh move <wlc>    retarget the policy to another workload cluster
#   ./run.sh clean         delete the workload and policy from Nova
#   ./run.sh down          delete the kind clusters
#   ./run.sh all           up + build + deploy + status + test

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" &>/dev/null && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/../.." && pwd)"
TRY_NOVA="${REPO_ROOT}/try-nova-public-dir"
cd "${SCRIPT_DIR}"

export NOVA_NAMESPACE=elotl
export NOVA_CONTROLPLANE_CONTEXT=nova
export K8S_HOSTING_CLUSTER=hosting-cluster
export K8S_HOSTING_CLUSTER_CONTEXT=kind-hosting-cluster
export NOVA_WORKLOAD_CLUSTER_1=wlc-1
export NOVA_WORKLOAD_CLUSTER_2=wlc-2
export TARGET_CLUSTER="${TARGET_CLUSTER:-wlc-1}"

IMAGE=truss-demo:dev
NOVA_KUBECONFIG="${HOME}/.nova/nova/nova-kubeconfig"
LOCAL_PORT="${LOCAL_PORT:-18080}"

nova() { KUBECONFIG="${NOVA_KUBECONFIG}" kubectl --context=nova "$@"; }
wlc() {
	local cluster=$1; shift
	local n=${cluster#wlc-}
	KUBECONFIG="${SCRIPT_DIR}/kubeconfig-workload-${n}" kubectl --context="kind-${cluster}" "$@"
}

placed_cluster() {
	for c in "${NOVA_WORKLOAD_CLUSTER_1}" "${NOVA_WORKLOAD_CLUSTER_2}"; do
		if wlc "$c" get deploy truss-demo &>/dev/null; then echo "$c"; return; fi
	done
}

cmd_up() {
	"${TRY_NOVA}/scripts/setup_env_on_kind.sh"
	echo "--- waiting for workload clusters to register with Nova"
	for c in "${NOVA_WORKLOAD_CLUSTER_1}" "${NOVA_WORKLOAD_CLUSTER_2}"; do
		until nova get cluster "$c" &>/dev/null; do sleep 5; done
	done
	nova get clusters
}

cmd_build() {
	[[ -x .venv/bin/truss ]] || { python3 -m venv .venv && .venv/bin/pip install -q truss; }
	.venv/bin/truss image build truss-demo --tag "${IMAGE}" --non-interactive
	for c in "${NOVA_WORKLOAD_CLUSTER_1}" "${NOVA_WORKLOAD_CLUSTER_2}"; do
		kind load docker-image "${IMAGE}" --name "$c"
	done
}

cmd_deploy() {
	envsubst '${TARGET_CLUSTER}' < policy.yaml > policy.rendered.yaml
	nova apply -f policy.rendered.yaml
	nova apply -f truss-demo.yaml
	cmd_wait
}

cmd_wait() {
	echo "--- waiting for truss-demo to become available on a workload cluster"
	local c=""
	for _ in $(seq 1 60); do
		c=$(placed_cluster)
		[[ -n "$c" ]] && break
		sleep 5
	done
	[[ -n "$c" ]] || { echo "truss-demo was not placed on any workload cluster"; exit 1; }
	wlc "$c" rollout status deploy/truss-demo --timeout=180s
}

cmd_status() {
	echo "--- Nova control plane view"
	nova get schedulepolicy truss-demo
	nova get deploy,svc truss-demo
	for c in "${NOVA_WORKLOAD_CLUSTER_1}" "${NOVA_WORKLOAD_CLUSTER_2}"; do
		echo "--- ${c}"
		wlc "$c" get deploy,svc,pods -l app=truss-demo 2>/dev/null || true
	done
}

cmd_test() {
	local c
	c=$(placed_cluster)
	[[ -n "$c" ]] || { echo "truss-demo is not on any workload cluster"; exit 1; }
	echo "--- truss-demo is on ${c}; port-forwarding to localhost:${LOCAL_PORT}"
	wlc "$c" port-forward svc/truss-demo "${LOCAL_PORT}:8080" >/dev/null 2>&1 &
	local pf=$!
	for _ in $(seq 1 20); do curl -sf "localhost:${LOCAL_PORT}/v1/models/model" >/dev/null && break; sleep 1; done
	curl -s -X POST "localhost:${LOCAL_PORT}/v1/models/model:predict" \
		-d '{"text": "nova scheduling is great and fast"}' || true
	echo
	# $! is the subshell running wlc(); kubectl is its child.
	pkill -P "${pf}" 2>/dev/null || true
	kill "${pf}" 2>/dev/null || true
	wait "${pf}" 2>/dev/null || true
}

cmd_move() {
	export TARGET_CLUSTER="${1:?usage: run.sh move <wlc-1|wlc-2>}"
	envsubst '${TARGET_CLUSTER}' < policy.yaml > policy.rendered.yaml
	nova apply -f policy.rendered.yaml
	echo "--- waiting for truss-demo to move to ${TARGET_CLUSTER}"
	for _ in $(seq 1 60); do
		[[ "$(placed_cluster)" == "${TARGET_CLUSTER}" ]] && break
		sleep 5
	done
	cmd_wait
	cmd_status
}

cmd_clean() {
	nova delete -f truss-demo.yaml --ignore-not-found
	nova delete schedulepolicy truss-demo --ignore-not-found
}

cmd_down() {
	"${TRY_NOVA}/scripts/teardown_kind_cluster.sh"
	rm -f kubeconfig kubeconfig-cp kubeconfig-workload-1 kubeconfig-workload-2 policy.rendered.yaml
}

case "${1:-}" in
	up) cmd_up ;;
	build) cmd_build ;;
	deploy) cmd_deploy ;;
	status) cmd_status ;;
	test) cmd_test ;;
	move) shift; cmd_move "$@" ;;
	clean) cmd_clean ;;
	down) cmd_down ;;
	all) cmd_up; cmd_build; cmd_deploy; cmd_status; cmd_test ;;
	*) sed -n '2,13p' "$0"; exit 1 ;;
esac
