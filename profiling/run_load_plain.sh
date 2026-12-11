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

# Plain-kubectl replacement for the kube-burner load generator (kept as a
# separate file; kube-burner's dynamic client kept hanging against Nova's
# aggregated apiserver under load).
#
# Usage: ./profiling/run_load_plain.sh [iterations] [replicas]
# Requires: KUBECONFIG whose current-context reaches Nova's aggregated API
# (see profiling/run_pprof_load_kind.sh).
# Env:
#   THROTTLE_SEC   sleep between each namespace's create (default 0.2)
#   WAIT_TIMEOUT   kubectl wait timeout per phase (default 120s)
#   NS_PREFIX      namespace name prefix (default nova-load)
#   PEAK_HOOK      command eval'd once every load object exists (optional)
set -euo pipefail

ITERATIONS="${1:?usage: $0 <iterations> <replicas>}"
REPLICAS="${2:?usage: $0 <iterations> <replicas>}"
THROTTLE_SEC="${THROTTLE_SEC:-0.2}"
WAIT_TIMEOUT="${WAIT_TIMEOUT:-120s}"
NS_PREFIX="${NS_PREFIX:-nova-load}"

# Own label keys, distinct from kube-burner's, so the two never cross-match.
LABEL_JOB="nova-pprof-load"
LABEL_SPREAD="nova-pprof-load-spread"
LABEL_GROUP="nova-pprof-load-group"

log() { echo "[plain-load] $*"; }

# Runs on any exit (set -e can abort mid-script) so namespaces never get
# orphaned; best-effort so a cleanup hiccup can't mask a real failure.
cleanup() {
    log "Cleaning up: deleting all ${NS_PREFIX}-* namespaces..."
    kubectl delete ns -l "${LABEL_JOB}=true" --wait=false 2>/dev/null || true
}
trap cleanup EXIT

context_name=$(kubectl config current-context)
if [[ "${context_name}" != "nova" ]]; then
    echo "please configure your kubectl context to Nova Control Plane (current-context must be 'nova')" >&2
    exit 1
fi

log "Applying SchedulePolicies (namespace spread + workload spread)..."
kubectl --context=nova apply -f - <<EOF
apiVersion: policy.elotl.co/v1alpha1
kind: SchedulePolicy
metadata:
  name: ${LABEL_JOB}-ns-spread
spec:
  namespaceSelector:
    matchExpressions:
      - key: kubernetes.io/metadata.name
        operator: Exists
  groupBy:
    labelKey: kubernetes.io/metadata.name
  spreadConstraints:
    spreadMode: Duplicate
    topologyKey: kubernetes.io/metadata.name
  resourceSelectors:
    labelSelectors:
      - matchExpressions:
          - key: ${LABEL_JOB}
            operator: Exists
          - key: ${LABEL_SPREAD}
            operator: In
            values:
              - "yes"
---
apiVersion: policy.elotl.co/v1alpha1
kind: SchedulePolicy
metadata:
  name: ${LABEL_JOB}-workload-spread
spec:
  namespaceSelector:
    matchExpressions:
      - key: kubernetes.io/metadata.name
        operator: Exists
  groupBy:
    labelKey: ${LABEL_GROUP}
  resourceSelectors:
    labelSelectors:
      - matchExpressions:
          - key: ${LABEL_JOB}
            operator: Exists
          - key: ${LABEL_SPREAD}
            operator: DoesNotExist
EOF

log "Creating ${ITERATIONS} namespaces x 1 Deployment (${REPLICAS} replicas) + ConfigMap + Secret + Service each..."
for ((i = 0; i < ITERATIONS; i++)); do
    ns="${NS_PREFIX}-${i}"
    kubectl create ns "$ns" --dry-run=client -o yaml \
        | kubectl label --local -f - "${LABEL_JOB}=true" "${LABEL_SPREAD}=yes" -o yaml \
        | kubectl apply -f - >/dev/null

    kubectl apply -f - >/dev/null <<EOF
apiVersion: apps/v1
kind: Deployment
metadata:
  name: workload
  namespace: ${ns}
  labels:
    ${LABEL_JOB}: "true"
    ${LABEL_GROUP}: "${ns}"
spec:
  replicas: ${REPLICAS}
  selector:
    matchLabels:
      app: workload
  template:
    metadata:
      labels:
        app: workload
        ${LABEL_JOB}: "true"
    spec:
      terminationGracePeriodSeconds: 1
      containers:
        - name: workload
          image: registry.k8s.io/pause:3.1
          resources:
            requests:
              cpu: 10m
              memory: 10M
          volumeMounts:
            - name: configmap
              mountPath: /var/configmap
            - name: secret
              mountPath: /var/secret
      volumes:
        - name: configmap
          configMap:
            name: cfg
        - name: secret
          secret:
            secretName: sec
---
apiVersion: v1
kind: ConfigMap
metadata:
  name: cfg
  namespace: ${ns}
  labels:
    ${LABEL_JOB}: "true"
    ${LABEL_GROUP}: "${ns}"
data:
  key: value
---
apiVersion: v1
kind: Secret
metadata:
  name: sec
  namespace: ${ns}
  labels:
    ${LABEL_JOB}: "true"
    ${LABEL_GROUP}: "${ns}"
stringData:
  key: value
---
apiVersion: v1
kind: Service
metadata:
  name: workload
  namespace: ${ns}
  labels:
    ${LABEL_JOB}: "true"
    ${LABEL_GROUP}: "${ns}"
spec:
  selector:
    app: workload
  ports:
    - port: 80
      targetPort: 80
EOF
    sleep "$THROTTLE_SEC"
done
log "Create phase done."

log "Waiting (up to ${WAIT_TIMEOUT}) for all Deployments to become Available..."
kubectl wait deployment -A -l "${LABEL_JOB}=true" --for=condition=Available=True --timeout="$WAIT_TIMEOUT"

log "Patching: label churn + adding a second container to every Deployment (forces reschedule)..."
kubectl get deployments -A -l "${LABEL_JOB}=true" -o jsonpath='{range .items[*]}{.metadata.namespace}{" "}{.metadata.name}{"\n"}{end}' \
    | while read -r ns name; do
        kubectl --context=nova -n "$ns" patch deployment "$name" --type=merge \
            -p '{"metadata":{"labels":{"patched":"true"}}}' >/dev/null
        kubectl --context=nova -n "$ns" patch deployment "$name" --type=strategic \
            -p '{"spec":{"template":{"spec":{"containers":[{"name":"sidecar","image":"registry.k8s.io/pause:3.1","resources":{"requests":{"cpu":"10m","memory":"10M"}}}]}}}}' >/dev/null
        sleep "$THROTTLE_SEC"
    done
log "Patch phase done."

log "Waiting (up to ${WAIT_TIMEOUT}) for post-patch rollout..."
kubectl wait deployment -A -l "${LABEL_JOB}=true" --for=condition=Available=True --timeout="$WAIT_TIMEOUT"

[ -z "${PEAK_HOOK:-}" ] || eval "$PEAK_HOOK"

log "Done."
# Namespace cleanup happens in the cleanup() trap above, on this normal exit
# path same as any early-error one.
