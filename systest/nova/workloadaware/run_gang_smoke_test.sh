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
# Check that gang scheduling works in a workload cluster set up by setup_workloadaware.sh, directly (not through Nova):
# create a PodGroup with gang minCount=N, then N-1 member pods, which must stay Pending, then the last member, after
# which all N must be scheduled.
#
# Options (environment variables):
#   WAS_CLUSTER       kind cluster to test                          (default: workload-1)
#   WAS_GANG_SIZE     gang minCount                                 (default: 4)
#   WAS_WAIT_SECONDS  how long to wait for each phase               (default: 20)
#   WAS_KEEP=1        leave the was-smoke namespace in place

set -euo pipefail
source "$(dirname "${BASH_SOURCE[0]}")/common.sh"

WAS_CLUSTER="${WAS_CLUSTER:-$NOVA_WORKLOAD_CLUSTER_1}"
WAS_GANG_SIZE="${WAS_GANG_SIZE:-4}"
WAS_WAIT_SECONDS="${WAS_WAIT_SECONDS:-20}"
ns=was-smoke

kc() { kubectl --kubeconfig "$(kind_kubeconfig "$WAS_CLUSTER")" "$@"; }

member_pod_yaml() {
	cat <<EOF
apiVersion: v1
kind: Pod
metadata:
  name: gang-$1
  namespace: ${ns}
spec:
  schedulingGroup:
    podGroupName: gang
  containers:
  - name: c
    image: registry.k8s.io/pause:3.10
    resources:
      requests:
        cpu: 10m
EOF
}

scheduled_count() {
	kc -n "$ns" get pods -o jsonpath='{range .items[*]}{.spec.nodeName}{"\n"}{end}' | grep -c . || true
}

kc delete namespace "$ns" --ignore-not-found --wait >/dev/null
kc create namespace "$ns" >/dev/null
kc apply -f - >/dev/null <<EOF
apiVersion: scheduling.k8s.io/v1beta1
kind: PodGroup
metadata:
  name: gang
  namespace: ${ns}
spec:
  schedulingPolicy:
    gang:
      minCount: ${WAS_GANG_SIZE}
EOF

failures=0
echo "=== ${WAS_CLUSTER}: PodGroup gang minCount=${WAS_GANG_SIZE}; creating $((WAS_GANG_SIZE - 1)) members"
for ((i = 1; i < WAS_GANG_SIZE; i++)); do member_pod_yaml "$i" | kc apply -f - >/dev/null; done
sleep "$WAS_WAIT_SECONDS"
got=$(scheduled_count)
if [ "$got" -eq 0 ]; then
	echo "PASS: incomplete gang stays Pending"
else
	echo "FAIL: ${got} member(s) of an incomplete gang were scheduled"
	failures=$((failures + 1))
fi

echo "=== creating the last member"
member_pod_yaml "$WAS_GANG_SIZE" | kc apply -f - >/dev/null
deadline=$((SECONDS + WAS_WAIT_SECONDS))
while [ "$(scheduled_count)" -lt "$WAS_GANG_SIZE" ] && [ $SECONDS -lt $deadline ]; do sleep 2; done
got=$(scheduled_count)
if [ "$got" -eq "$WAS_GANG_SIZE" ]; then
	echo "PASS: complete gang scheduled"
else
	echo "FAIL: only ${got} of ${WAS_GANG_SIZE} members scheduled"
	failures=$((failures + 1))
fi
kc -n "$ns" get pods -o wide --no-headers | awk '{print "      " $1, $3, $7}'

[ "${WAS_KEEP:-0}" = 1 ] || kc delete namespace "$ns" --wait=false >/dev/null

if [ "$failures" -gt 0 ]; then
	echo "${failures} check(s) failed"
	exit 1
fi
echo "gang scheduling works on ${WAS_CLUSTER}"
