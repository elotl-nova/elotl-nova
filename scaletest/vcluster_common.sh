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


############################
# Common vCluster functions
############################

# Create and connect a vCluster with Nova agent installation
# Usage: create_vcluster <index> <repo_root> <workload_kubeconfig> <nova_kubeconfig> <version>
create_vcluster() {
  local i="$1"
  local REPO_ROOT="$2"
  local W_KUBECONFIG="$3"
  local NOVA_KUBECONFIG="$4"
  local VERSION="$5"
  
  local VCLUSTER_NAME="vcluster-${i}"
  local VCLUSTER_NS="vc-${i}"
  local VCLUSTER_KUBECONFIG="${REPO_ROOT}/kubeconfig-${VCLUSTER_NAME}"
  local LOCAL_PORT=$((10000 + 10#$i))

  echo "Creating ${VCLUSTER_NAME}"

  # create namespace
  KUBECONFIG="${W_KUBECONFIG}" kubectl create namespace "${VCLUSTER_NS}" \
    --dry-run=client -o yaml \
    | KUBECONFIG="${W_KUBECONFIG}" kubectl apply -f -

  KUBECONFIG="${W_KUBECONFIG}" vcluster create "${VCLUSTER_NAME}" \
    --namespace "${VCLUSTER_NS}" \
    --connect=false \
    --upgrade \
    -f "${REPO_ROOT}/scaletest/vcluster-values.yaml"

  echo "Waiting for ${VCLUSTER_NAME} pod to be ready..."
  KUBECONFIG="${W_KUBECONFIG}" kubectl wait --for=condition=Ready pod \
    --namespace "${VCLUSTER_NS}" \
    --selector=app=vcluster \
    --timeout=300s || return 1

  # Connect with retry logic (port-forwards can be flaky under load)
  local connect_attempt
  local CONNECT_PID=""
  local connected=false

  for connect_attempt in 1 2 3; do
    echo "==> [connect ${connect_attempt}/3] ${VCLUSTER_NAME} on port ${LOCAL_PORT}"

    # Clean up any previous attempt
    if [[ -n "$CONNECT_PID" ]]; then
      kill $CONNECT_PID 2>/dev/null || true
      wait $CONNECT_PID || true
      CONNECT_PID=""
    fi

    local VCLUSTER_TEMP="${VCLUSTER_KUBECONFIG}.tmp"
    rm -f "${VCLUSTER_TEMP}" "${VCLUSTER_KUBECONFIG}"

    KUBECONFIG="${W_KUBECONFIG}" vcluster connect "$VCLUSTER_NAME" \
      --namespace "$VCLUSTER_NS" \
      --local-port "${LOCAL_PORT}" \
      --print > "${VCLUSTER_TEMP}" &
    CONNECT_PID=$!

    # Wait for kubeconfig to appear in temp file (up to 30s)
    local wait_count=0
    while [[ ! -s "${VCLUSTER_TEMP}" ]]; do
      if [[ $wait_count -ge 60 ]]; then
        echo "==> [connect] TIMEOUT waiting for kubeconfig ${VCLUSTER_NAME}"
        break
      fi
      sleep 0.5
      ((wait_count++))
    done

    if [[ ! -s "${VCLUSTER_TEMP}" ]]; then
      echo "ERROR: kubeconfig file ${VCLUSTER_TEMP} was not created for ${VCLUSTER_NAME}"
      continue
    fi

    # Extract YAML content (before any port-forward messages)
    sed '/^Forwarding from/,$d' "${VCLUSTER_TEMP}" > "${VCLUSTER_KUBECONFIG}"
    rm -f "${VCLUSTER_TEMP}"

    # Give port-forward time to fully establish
    sleep 5

    # Verify connection (30 attempts × 2s = 60s)
    local max_attempts=30
    local attempt=0
    until KUBECONFIG="${VCLUSTER_KUBECONFIG}" kubectl get ns kube-system >/dev/null 2>&1; do
      if [[ $attempt -ge $max_attempts ]]; then
        echo "==> [connect] verify FAILED for ${VCLUSTER_NAME} (attempt ${connect_attempt})"
        break
      fi
      sleep 2
      ((attempt++))
    done

    if [[ $attempt -lt $max_attempts ]]; then
      echo "==> [connect] SUCCESS ${VCLUSTER_NAME}"
      connected=true
      break
    fi
  done

  # Final check: did we connect?
  if [[ "$connected" != "true" ]]; then
    echo "ERROR: Could not connect to ${VCLUSTER_NAME} after 3 attempts"
    if [[ -n "$CONNECT_PID" ]]; then
      kill $CONNECT_PID 2>/dev/null || true
      wait $CONNECT_PID || true
    fi
    rm -f "${VCLUSTER_KUBECONFIG}"
    return 1
  fi

  # Create workload namespace
  KUBECONFIG="${VCLUSTER_KUBECONFIG}" kubectl create namespace elotl \
    --dry-run=client -o yaml \
    | KUBECONFIG="${VCLUSTER_KUBECONFIG}" kubectl apply -f -

  # Inject Nova init secret
  KUBECONFIG="${NOVA_KUBECONFIG}" kubectl get secret nova-cluster-init-kubeconfig -n elotl -o yaml \
    | KUBECONFIG="${VCLUSTER_KUBECONFIG}" kubectl apply -f -

  # Install Nova agent
  KUBECONFIG="${VCLUSTER_KUBECONFIG}" \
    kubectl nova install agent \
      --image-repository "$(make -s --no-print-directory -C "${REPO_ROOT}" print-NOVA_AGENT_REPO)" \
      --image-tag "${VERSION}" \
      --image-pull-policy="${AGENT_IMAGE_PULL_POLICY:-Always}" \
      "${VCLUSTER_NAME}"

  # CLEANUP: Kill port-forward and wait for full exit to release the port
  echo "Disconnecting ${VCLUSTER_NAME}..."
  kill $CONNECT_PID 2>/dev/null || true
  wait $CONNECT_PID || true
  KUBECONFIG="${W_KUBECONFIG}" vcluster disconnect "${VCLUSTER_NAME}" \
    --namespace "${VCLUSTER_NS}" 2>/dev/null || true
}

# Retry failed vClusters with error reporting
# Usage: retry_failed_vclusters <failed_array_name> <repo_root> <workload_kubeconfig> <nova_kubeconfig> <version>
retry_failed_vclusters() {
  local failed_array_name="$1"
  local repo_root="$2"
  local workload_kubeconfig="$3"
  local nova_kubeconfig="$4"
  local version="$5"
  local -n failed_array=$failed_array_name
  
  if [[ ${#failed_array[@]} -gt 0 ]]; then
    echo ""
    echo "========================================"
    echo "Retrying ${#failed_array[@]} failed vClusters..."
    echo "========================================"
    
    STILL_FAILED=()
    for i in "${failed_array[@]}"; do
      echo "Retrying vcluster-${i}..."
      if ! create_vcluster "$i" "$repo_root" "$workload_kubeconfig" "$nova_kubeconfig" "$version"; then
        echo "ERROR: vcluster-${i} failed again on retry"
        STILL_FAILED+=("$i")
      fi
      sleep 1
    done

    if [[ ${#STILL_FAILED[@]} -gt 0 ]]; then
      echo ""
      echo "========================================"
      echo "ERROR: ${#STILL_FAILED[@]} vClusters failed after retry:"
      for i in "${STILL_FAILED[@]}"; do
        echo "  - vcluster-${i}"
      done
      echo "========================================"
      exit 1
    fi
  fi
}
