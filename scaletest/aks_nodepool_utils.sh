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
# AKS Nodepool Utilities
############################

# Default nodepool configuration: VM size -> max nodes we can create
# (respecting typical Azure subscription quota limits)
# These are ordered by preference (largest/most capable first)
DEFAULT_NODEPOOL_CONFIG=(
  "Standard_D8s_v3:50"
  "Standard_D8s_v4:50"
  "Standard_L8s_v4:50"
  "Standard_D4s_v5:50"
  "Standard_D2s_v5:50"
  "Standard_B2s:60"
  "Standard_DS2_v2:90"
  "Standard_B2as_v2:40"
)

# Get current node count for the workload cluster
# Usage: get_aks_node_count <cluster_name> <resource_group>
get_aks_node_count() {
  local cluster_name="$1"
  local resource_group="$2"

  az aks show \
    --name "${cluster_name}" \
    --resource-group "${resource_group}" \
    --query "agentPoolProfiles[].count" \
    --output tsv \
    2>/dev/null | awk '{s+=$1} END {print s}'
}

# Get list of nodepool names
# Usage: list_aks_nodepools <cluster_name> <resource_group>
list_aks_nodepools() {
  local cluster_name="$1"
  local resource_group="$2"

  az aks nodepool list \
    --cluster-name "${cluster_name}" \
    --resource-group "${resource_group}" \
    --query "[].name" \
    --output tsv \
    2>/dev/null
}

# Scale an existing nodepool
# Usage: scale_aks_nodepool <cluster_name> <resource_group> <nodepool_name> <new_count>
scale_aks_nodepool() {
  local cluster_name="$1"
  local resource_group="$2"
  local nodepool_name="$3"
  local new_count="$4"

  echo "Scaling nodepool ${nodepool_name} to ${new_count} nodes..."
  az aks nodepool scale \
    --cluster-name "${cluster_name}" \
    --resource-group "${resource_group}" \
    --name "${nodepool_name}" \
    --node-count "${new_count}" \
    --output none
}

# Add a new nodepool
# Usage: add_aks_nodepool <cluster_name> <resource_group> <nodepool_name> <vm_size> <node_count>
add_aks_nodepool() {
  local cluster_name="$1"
  local resource_group="$2"
  local nodepool_name="$3"
  local vm_size="$4"
  local node_count="$5"

  echo "Adding nodepool ${nodepool_name} (${vm_size}, ${node_count} nodes)..."
  az aks nodepool add \
    --cluster-name "${cluster_name}" \
    --resource-group "${resource_group}" \
    --name "${nodepool_name}" \
    --node-vm-size "${vm_size}" \
    --node-count "${node_count}" \
    --max-pods 250 \
    --mode User \
    --output none
}

# Calculate nodes needed and scale/add nodepools to meet the target
# This is the main entry point for scaling the AKS workload cluster.
#
# Strategy:
#   1. Try to scale existing nodepools first (fastest)
#   2. If quota exhausted, add new nodepools with different VM sizes
#
# Usage: ensure_aks_nodes <cluster_name> <resource_group> <desired_total_nodes>
ensure_aks_nodes() {
  local cluster_name="$1"
  local resource_group="$2"
  local desired_total="$3"

  local current_total
  current_total=$(get_aks_node_count "${cluster_name}" "${resource_group}")
  echo "Current nodes: ${current_total}, Desired: ${desired_total}"

  if [[ "${current_total}" -ge "${desired_total}" ]]; then
    echo "Already have enough nodes (${current_total} >= ${desired_total})"
    return 0
  fi

  local nodes_needed=$((desired_total - current_total))
  echo "Need to add ${nodes_needed} nodes"

  # Try to scale existing user nodepools first
  local nodepool_names
  nodepool_names=$(list_aks_nodepools "${cluster_name}" "${resource_group}")

  for np in ${nodepool_names}; do
    if [[ "${nodes_needed}" -le 0 ]]; then
      break
    fi

    # Get current count and VM size for this nodepool
    local np_info
    np_info=$(az aks nodepool show \
      --cluster-name "${cluster_name}" \
      --resource-group "${resource_group}" \
      --name "${np}" \
      --query "{count:count, vmSize:vmSize, mode:mode}" \
      --output json 2>/dev/null)

    local np_mode
    np_mode=$(echo "${np_info}" | jq -r '.mode')
    local np_count
    np_count=$(echo "${np_info}" | jq -r '.count')
    local np_vm_size
    np_vm_size=$(echo "${np_info}" | jq -r '.vmSize')

    # Skip system nodepool (we don't want to mess with it)
    if [[ "${np_mode}" == "System" ]]; then
      echo "Skipping system nodepool ${np}"
      continue
    fi

    # Scale this nodepool up by the needed amount (up to a reasonable max)
    local max_per_pool=100
    local new_count=$((np_count + nodes_needed))
    if [[ "${new_count}" -gt "${max_per_pool}" ]]; then
      new_count="${max_per_pool}"
    fi

    local increase=$((new_count - np_count))
    if [[ "${increase}" -gt 0 ]]; then
      echo "Scaling nodepool ${np} (${np_vm_size}) from ${np_count} to ${new_count} (+${increase})"
      scale_aks_nodepool "${cluster_name}" "${resource_group}" "${np}" "${new_count}" || {
        echo "WARNING: Failed to scale nodepool ${np}, will try adding a new nodepool"
        continue
      }
      nodes_needed=$((nodes_needed - increase))
    fi
  done

  # If we still need more nodes, add new nodepools with different VM sizes
  if [[ "${nodes_needed}" -gt 0 ]]; then
    echo "Still need ${nodes_needed} more nodes, adding new nodepools..."

    local pool_index=100
    for config in "${DEFAULT_NODEPOOL_CONFIG[@]}"; do
      if [[ "${nodes_needed}" -le 0 ]]; then
        break
      fi

      local vm_size="${config%%:*}"
      local max_nodes="${config##*:}"

      # Check if this VM size already has a nodepool (re-query each time)
      local already_exists=false
      local current_pools
      current_pools=$(list_aks_nodepools "${cluster_name}" "${resource_group}")
      for np in ${current_pools}; do
        local existing_vm
        existing_vm=$(az aks nodepool show \
          --cluster-name "${cluster_name}" \
          --resource-group "${resource_group}" \
          --name "${np}" \
          --query "vmSize" \
          --output tsv 2>/dev/null || true)
        if [[ "${existing_vm}" == "${vm_size}" ]]; then
          already_exists=true
          break
        fi
      done

      if [[ "${already_exists}" == "true" ]]; then
        continue
      fi

      local count_to_add="${nodes_needed}"
      if [[ "${count_to_add}" -gt "${max_nodes}" ]]; then
        count_to_add="${max_nodes}"
      fi

      local pool_name="scalepool${pool_index}"
      add_aks_nodepool "${cluster_name}" "${resource_group}" "${pool_name}" "${vm_size}" "${count_to_add}" || {
        echo "WARNING: Failed to add nodepool ${pool_name} (${vm_size}), trying next VM size"
        ((pool_index++))
        continue
      }

      nodes_needed=$((nodes_needed - count_to_add))
      ((pool_index++))
    done
  fi

  if [[ "${nodes_needed}" -gt 0 ]]; then
    echo "WARNING: Could not add all needed nodes. Still short by ${nodes_needed}"
    echo "You may need to request a quota increase or use different VM sizes"
  fi

  echo "Node scaling complete. Current total: $(get_aks_node_count "${cluster_name}" "${resource_group}")"
}
