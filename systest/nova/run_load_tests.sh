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

iterations=$1; shift
replicas=$1; shift

readonly qps=100000
readonly burst=200000

REPO_ROOT=$(git rev-parse --show-toplevel)

context_name=$(kubectl config current-context)
if [[ "${context_name}" != "nova" ]]
then
  echo "please configure your kubectl context to Nova Control Plane"
  exit 1
fi

pushd "${REPO_ROOT}/systest/nova/kube-burner/api-intensive"
kubectl --context=nova apply -f ../policy.yaml
kubectl --context=nova apply -f ../ns-policy.yaml
filename="api-intensive-iterations-${iterations}-qps-${qps}-burst-${burst}-replicas-${replicas}.yml"
env JOB_ITERATIONS=${iterations} QPS=${qps} BURST=${burst} REPLICAS=${replicas} envsubst < api-intensive.yml.template > "${filename}"
kube-burner init -c "${filename}"

popd
