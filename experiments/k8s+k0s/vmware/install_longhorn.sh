#!/bin/bash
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


# Install Longhorn on k0s (VMware Fusion Ubuntu VM)
set -e

GREEN='\033[0;32m'
BLUE='\033[0;34m'
RED='\033[0;31m'
YELLOW='\033[1;33m'
NC='\033[0m'

echo -e "${BLUE}=== Installing Longhorn ===${NC}"

# Verify cluster access
if ! kubectl get nodes &>/dev/null; then
    echo -e "${RED}Error: kubectl not configured or cluster not reachable${NC}"
    exit 1
fi

# CPU + memory requirements (useful for small VMs)
echo -e "${YELLOW}Note: Longhorn requires at least 2 CPUs and 4GB RAM per node${NC}"

# Install Longhorn (latest stable as of 2025)
echo -e "${BLUE}Applying Longhorn manifests...${NC}"
kubectl apply -f https://raw.githubusercontent.com/longhorn/longhorn/v1.7.1/deploy/longhorn.yaml

echo "Waiting for Longhorn components to start..."
kubectl -n longhorn-system wait \
    --for=condition=ready pod \
    --selector=app=longhorn-manager \
    --timeout=300s

kubectl -n longhorn-system wait \
    --for=condition=ready pod \
    --selector=app=longhorn-driver-deployer \
    --timeout=300s

echo -e "${GREEN}✓ Longhorn pods are starting${NC}"

# Optional: Wait for all pods to become ready
echo "Waiting for all longhorn-system pods to be ready..."
kubectl -n longhorn-system wait \
    --for=condition=ready pod \
    --all \
    --timeout=600s || true

echo -e "${GREEN}✓ Longhorn installed successfully${NC}"

# Create StorageClass (set as default)
echo -e "${BLUE}Creating Longhorn default StorageClass...${NC}"

cat <<EOF | kubectl apply -f -
apiVersion: storage.k8s.io/v1
kind: StorageClass
metadata:
  name: longhorn-single-node
  annotations:
    storageclass.kubernetes.io/is-default-class: "true"
provisioner: driver.longhorn.io
allowVolumeExpansion: true
reclaimPolicy: Delete
volumeBindingMode: Immediate
parameters:
  numberOfReplicas: "1"
  staleReplicaTimeout: "30"
  dataLocality: "best-effort"
EOF

echo -e "${GREEN}✓ Longhorn default StorageClass created${NC}"

echo -e "${GREEN}=== Longhorn Installation Complete ===${NC}"
echo ""
echo "Validate StorageClass:"
echo "  kubectl get sc"
echo ""
