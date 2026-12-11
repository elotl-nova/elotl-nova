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
# Exercise Nova's multi-host topology-aware (MNNVL clique) placement against the fleet simulated by
# setup_mnnvl_sim.sh. Each scenario submits a ComputeDomain plus a Deployment whose pods require the same
# nvidia.com/gpu.clique (pod affinity) and separate nodes (pod anti-affinity), then checks which workload
# cluster Nova picked. With the default layout (workload-1: one 3-node clique; workload-2: a 2-node and a
# 1-node clique) and a policy that prefers workload-2 first:
#
#   replicas=2  -> workload-2   (fits its 2-node clique, and it is preferred)
#   replicas=3  -> workload-1   (workload-2 has 3 nodes but no 3-node clique; only workload-1 fits)
#   replicas=4  -> nowhere      (no clique anywhere has 4 nodes)
#
# Options (environment variables):
#   MNNVL_WITH_CHANNEL_CLAIM=1  also create the ResourceClaimTemplate the ComputeDomain controller would
#                               auto-create, and have pods reference it. There is no driver to allocate it,
#                               so pods stay Pending; use this to check placement/ordering only.
#   MNNVL_KEEP=1                leave the objects in place after each scenario
#   MNNVL_WAIT_SECONDS          how long to wait for a placement decision (default: 60)

set -euo pipefail
source "$(dirname "${BASH_SOURCE[0]}")/common.sh"

MNNVL_WITH_CHANNEL_CLAIM="${MNNVL_WITH_CHANNEL_CLAIM:-0}"
MNNVL_KEEP="${MNNVL_KEEP:-0}"
MNNVL_WAIT_SECONDS="${MNNVL_WAIT_SECONDS:-60}"

# scenario_manifest <name> <replicas>
scenario_manifest() {
	local name=$1 replicas=$2
	local labels="    mnnvl-sim: \"yes\"
    mnnvl-group: ${name}"

	cat <<EOF
apiVersion: resource.nvidia.com/v1beta1
kind: ComputeDomain
metadata:
  name: ${name}-cd
  namespace: ${MNNVL_NAMESPACE}
  labels:
${labels}
spec:
  numNodes: 0
  channel:
    resourceClaimTemplate:
      name: ${name}-channel
---
EOF

	local container_claims="" pod_claims=""
	if [ "$MNNVL_WITH_CHANNEL_CLAIM" = "1" ]; then
		cat <<EOF
apiVersion: resource.k8s.io/v1
kind: ResourceClaimTemplate
metadata:
  name: ${name}-channel
  namespace: ${MNNVL_NAMESPACE}
  labels:
${labels}
spec:
  spec:
    devices:
      requests:
      - name: channel
        exactly:
          deviceClassName: compute-domain-default-channel.nvidia.com
---
EOF
		container_claims="          claims:
          - name: channel"
		pod_claims="      resourceClaims:
      - name: channel
        resourceClaimTemplateName: ${name}-channel"
	fi

	cat <<EOF
apiVersion: apps/v1
kind: Deployment
metadata:
  name: ${name}
  namespace: ${MNNVL_NAMESPACE}
  labels:
${labels}
spec:
  replicas: ${replicas}
  selector:
    matchLabels:
      app: ${name}
  template:
    metadata:
      labels:
        app: ${name}
    spec:
      affinity:
        podAffinity:
          requiredDuringSchedulingIgnoredDuringExecution:
          - topologyKey: nvidia.com/gpu.clique
            labelSelector:
              matchLabels:
                app: ${name}
        podAntiAffinity:
          requiredDuringSchedulingIgnoredDuringExecution:
          - topologyKey: kubernetes.io/hostname
            labelSelector:
              matchLabels:
                app: ${name}
${pod_claims}
      containers:
      - name: worker
        image: registry.k8s.io/pause:3.9
        resources:
${container_claims}
          requests:
            cpu: 50m
            memory: 32Mi
          limits:
            nvidia.com/gpu: 1
EOF
}

# Prints the workload cluster that has the scenario's Deployment, or "none".
placed_cluster() {
	local name=$1
	if kw1 -n "$MNNVL_NAMESPACE" get deployment "$name" >/dev/null 2>&1; then
		echo "$NOVA_CLUSTER_1"
	elif kw2 -n "$MNNVL_NAMESPACE" get deployment "$name" >/dev/null 2>&1; then
		echo "$NOVA_CLUSTER_2"
	else
		echo none
	fi
}

failures=0

# run_scenario <name> <replicas> <expected cluster or "none">
run_scenario() {
	local name=$1 replicas=$2 expected=$3
	echo "=== scenario ${name}: ${replicas} replicas, one per node in a single clique; expecting: ${expected}"

	scenario_manifest "$name" "$replicas" | knova apply -f - >/dev/null

	local got=none deadline=$((SECONDS + MNNVL_WAIT_SECONDS))
	while [ $SECONDS -lt $deadline ]; do
		got=$(placed_cluster "$name")
		# For an expected placement, stop as soon as it happens; for "none", wait out the full window.
		if [ "$expected" != none ] && [ "$got" != none ]; then break; fi
		sleep 3
	done

	if [ "$got" = "$expected" ]; then
		echo "PASS: ${name} placed on: ${got}"
		# The ComputeDomain must accompany the workload (group ordering puts it first).
		if [ "$got" != none ]; then
			local kc=kw1
			[ "$got" = "$NOVA_CLUSTER_2" ] && kc=kw2
			$kc -n "$MNNVL_NAMESPACE" get computedomain "${name}-cd" >/dev/null 2>&1 &&
				echo "      ComputeDomain ${name}-cd present on ${got}" ||
				{ echo "FAIL: ComputeDomain ${name}-cd missing on ${got}"; failures=$((failures + 1)); }
			echo "      pods on ${got}:"
			$kc -n "$MNNVL_NAMESPACE" get pods -l "app=${name}" -o wide --no-headers 2>/dev/null | sed 's/^/        /' || true
		fi
	else
		echo "FAIL: ${name} expected ${expected} but got ${got}"
		echo "      (see: kubectl --kubeconfig ${NOVA_KUBECONFIG} get schedulegroups; nova-scheduler logs at -v=4)"
		failures=$((failures + 1))
	fi

	if [ "$MNNVL_KEEP" != 1 ]; then
		scenario_manifest "$name" "$replicas" | knova delete --ignore-not-found -f - >/dev/null || true
		# Give the agent time to remove the objects and report freed capacity before the next scenario.
		sleep 15
	fi
}

# Namespace is duplicated into both workload clusters by Nova (nova.elotl.co/spread-onto annotation).
knova apply -f - >/dev/null <<EOF
apiVersion: v1
kind: Namespace
metadata:
  name: ${MNNVL_NAMESPACE}
  annotations:
    nova.elotl.co/spread-onto: "${NOVA_CLUSTER_1},${NOVA_CLUSTER_2}::Duplicate"
EOF
NOVA_CLUSTER_1="$NOVA_CLUSTER_1" NOVA_CLUSTER_2="$NOVA_CLUSTER_2" \
	envsubst <"${MNNVL_DIR}/policy.yaml" | knova apply -f - >/dev/null

run_scenario cd2 2 "$NOVA_CLUSTER_2"
run_scenario cd3 3 "$NOVA_CLUSTER_1"
run_scenario cd4 4 none

if [ "$failures" -gt 0 ]; then
	echo "${failures} scenario check(s) failed"
	exit 1
fi
echo "all scenarios passed"
