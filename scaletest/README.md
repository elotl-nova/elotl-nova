# Nova scale tests

## Prerequisites

- `vcluster` CLI installed
- `kubectl` installed
- `DOCKER_USERNAME` and `DOCKER_PASSWORD` environment variables set
- Git repository initialized

### GKE-specific

- `gcloud` CLI configured for your GCP project

### AKS-specific

- `az` CLI logged in (`az login`)
- Azure subscription with sufficient VM quota

## Quick Start

### GKE

#### Create initial scale test setup

```bash
./scaletest/setup_nova_vclusters.sh -v 10
```

This will:
1. Create GKE control plane cluster (`scale-nova-cp`)
2. Create GKE workload cluster with auto-sized node pools (`scale-nova-workload`)
3. Install Nova control plane
4. Create and connect 10 vClusters with Nova agents

**Optional arguments:**
- `-c <prefix>`: Cluster name prefix (default: `scale`)
- `-z <zone>`: GKE zone (default: `us-central1-a`)
- `-t <version>`: Nova version tag (default: latest from git tag)

Example with custom version:
```bash
./scaletest/setup_nova_vclusters.sh -v 10 -t v1.5.0
```

#### Add more vClusters to existing setup

```bash
./scaletest/add_more_vclusters.sh -v 100
```

This will:
1. Calculate how many nodes are needed
2. Auto-scale the workload cluster if necessary
3. Create and connect 100 additional vClusters
4. Retry any failed vClusters

**Optional arguments:**
- `-c <prefix>`: Cluster name prefix (default: `scale`)
- `-z <zone>`: GKE zone (default: `us-central1-a`)
- `-t <version>`: Nova version tag (default: latest from git tag)

#### Manual workload cluster resizing

```bash
./scaletest/auto-resize-workload-cluster.sh -n 50
```

### AKS

#### Create initial AKS scale test setup

```bash
./scaletest/setup_nova_vclusters_aks.sh -v 10
```

This will:
1. Create Azure resource group (`nova-scale-test`)
2. Create AKS control plane cluster (`scale-nova-cp`)
3. Create AKS workload cluster (`scale-nova-workload`) with auto-calculated nodes
4. Install Nova control plane
5. Create and connect 10 vClusters with Nova agents

**Optional arguments:**
- `-c <prefix>`: Cluster name prefix (default: `scale`)
- `-r <resource-group>`: Azure resource group (default: `nova-scale-test`)
- `-l <location>`: Azure region (default: `eastus`)
- `-s <vm-size>`: Workload node VM size (default: `Standard_D8s_v3`)
- `-t <version>`: Nova version tag (default: latest from git tag)

Example:
```bash
./scaletest/setup_nova_vclusters_aks.sh -v 50 -s Standard_D4s_v5 -l westus2
```

#### Add more vClusters to AKS setup

```bash
./scaletest/add_more_vclusters_aks.sh -v 100
```

This will:
1. Calculate how many nodes are needed (15 vClusters per node)
2. Scale existing AKS nodepools or add new ones with different VM sizes
3. Create and connect 100 additional vClusters
4. Retry any failed vClusters

**Optional arguments:**
- `-c <prefix>`: Cluster name prefix (default: `scale`)
- `-r <resource-group>`: Azure resource group (default: `nova-scale-test`)
- `-t <version>`: Nova version tag (default: latest from git tag)

#### AKS Nodepool Management

The AKS scripts automatically manage nodepools to meet your vCluster count:

1. **First**, they try to scale existing nodepools (fastest)
2. **If quota is exhausted**, they add new nodepools with different VM sizes

Default VM size order (configurable by editing `aks_nodepool_utils.sh`):
- `Standard_D8s_v3` (up to 50 nodes)
- `Standard_D8s_v4` (up to 50 nodes)
- `Standard_L8s_v4` (up to 50 nodes)
- `Standard_D4s_v5` (up to 50 nodes)
- `Standard_D2s_v5` (up to 50 nodes)
- `Standard_B2s` (up to 60 nodes)
- `Standard_DS2_v2` (up to 90 nodes)
- `Standard_B2as_v2` (up to 40 nodes)

To customize, edit the `DEFAULT_NODEPOOL_CONFIG` array in `scaletest/aks_nodepool_utils.sh`.

## Measurement Capture

The `measure_scale_test.sh` script automatically captures `kubectl top pod` metrics at each phase of the scale test, replacing manual metric collection.

### Quick Usage

```bash
# Initialize results directory
./scaletest/measure_scale_test.sh init

# Capture a snapshot at a specific phase
./scaletest/measure_scale_test.sh capture "baseline"
./scaletest/measure_scale_test.sh capture "step1-all-ready"

# Periodic monitoring (every 60s for 10 checks)
./scaletest/measure_scale_test.sh monitor 60 10

# View results as a table
./scaletest/measure_scale_test.sh summary

# Export to CSV
./scaletest/measure_scale_test.sh summary results.txt csv > summary.csv

# Filter by phase name
./scaletest/measure_scale_test.sh summary results.txt table "step1"
```

### Commands

| Command | Description |
|---------|-------------|
| `init` | Initialize a new results directory with timestamp |
| `capture <phase>` | Capture one measurement snapshot (control plane + workload) |
| `monitor [interval] [max]` | Periodic capture every N seconds (default: 120s, 30 checks) |
| `summary [file] [format]` | Parse results into CSV or table (default: table) |
| `help` | Show detailed usage information |

### What Is Captured

**Control Plane (per phase):**
- `kubectl top pod -n elotl` — Nova control plane pods (apiserver, etcd, scheduler, etc.)
- `kubectl top pod -n kube-system` — Cloud infrastructure pods
- `kubectl top pod -n elotl --sum=true` — Resource totals
- Retail-store namespace count
- Connected vCluster count
- Workload cluster node count

**Workload Cluster (per phase):**
- `kubectl top pod` across vCluster namespaces (sampled: first 3, last 3, every 10th)
- Nova-agent resource totals
- vCluster namespace count

### Output Files

Each run creates a timestamped directory under `scaletest/`:

```
scaletest/results-incremental-20260429-201000/
├── control-plane-pods-20260429-201000.txt   # Control plane metrics
└── workload-pods-20260429-201000.txt        # Workload cluster metrics
```

### Comparing Results Across Runs

Use the `summary` command to generate a comparison table or CSV from any results file:

```bash
# Human-readable table
./scaletest/measure_scale_test.sh summary scaletest/results-incremental-20260429-201000/control-plane-pods-all-phases-20260429-201000.txt

# CSV for spreadsheet analysis
./scaletest/measure_scale_test.sh summary scaletest/results-incremental-20260429-201000/control-plane-pods-all-phases-20260429-201000.txt csv > results.csv

# Filter to a specific step
./scaletest/measure_scale_test.sh summary results.txt table "step5"
```

### Integration with Scale Tests

The setup and teardown scripts automatically call `measure_scale_test.sh` when it exists:

- **`setup_nova_vclusters.sh`** — Captures baseline (before vClusters) and final metrics (after all vClusters)
- **`add_more_vclusters.sh`** — Captures baseline (before adding) and final metrics (after adding)
- **`teardown_gke.sh`** / **`teardown_aks.sh`** — Captures teardown metrics before cluster deletion

To add manual captures at key phases:

```bash
# 1. Baseline (automatic with setup script)
# ./scaletest/measure_scale_test.sh capture "baseline"

# 2. Deploy workloads, then:
./scaletest/measure_scale_test.sh capture "step1-deploy-immediate"

# 3. Wait for all pods ready, then:
./scaletest/measure_scale_test.sh capture "step1-all-ready"

# 4. Let it settle, then capture again
./scaletest/measure_scale_test.sh capture "step1-settled"

# 5. Repeat for each scale-up step
```

## Teardown

### GKE

```bash
./scaletest/teardown_gke.sh
```

This will:
1. Disconnect all vClusters
2. Delete both GKE clusters
3. Clean up local kubeconfig files and Nova config directory

Skip the confirmation prompt:
```bash
./scaletest/teardown_gke.sh -f
```

### AKS

```bash
./scaletest/teardown_aks.sh
```

This will:
1. Disconnect all vClusters
2. Delete the entire Azure resource group (all clusters, nodepools, etc.)
3. Clean up local kubeconfig files and Nova config directory

Skip the confirmation prompt:
```bash
./scaletest/teardown_aks.sh -f
```

**Optional arguments (both scripts):**
- `-c <prefix>`: Cluster name prefix (default: `scale`)
- `-f`: Force mode — skip confirmation prompt
- GKE: `-z <zone>` (default: `us-central1-a`); the GCP project is `GKE_PROJECT_ID` if set, else your gcloud default project (`gcloud config set project <project>`)
- AKS: `-r <resource-group>` (default: `nova-scale-test`)

## Verify Setup

### GKE

```bash
KUBECONFIG=${HOME}/.nova/gke_${GKE_PROJECT_ID:-$(gcloud config get-value project)}_us-central1-a_scale-nova-cp/nova-kubeconfig kubectl get clusters --no-headers | wc -l
```

### AKS

```bash
# Find your nova kubeconfig context
ls ${HOME}/.nova/ | grep scale-nova-cp

# Check connected clusters
KUBECONFIG=${HOME}/.nova/<your-context>/nova-kubeconfig kubectl get clusters --no-headers | wc -l
```

## Node Configuration

### GKE
- Control plane cluster: 2 nodes
- Workload cluster: Automatically sized based on vClusters (15 vClusters per node)
- Machine type: `e2-standard-16` for workload nodes
- Max pods per node: 256

### AKS
- Control plane cluster: 2 nodes (`Standard_D4s_v3`)
- Workload cluster: Automatically sized based on vClusters (15 vClusters per node)
- Default VM size: `Standard_D8s_v3` (configurable with `-s` flag)
- Max pods per node: 250
- Multiple VM families used to work around Azure quota limits

Edit `vcluster-values.yaml` to customize vCluster resource requests/limits.

## File Overview

| Script | Description |
|--------|-------------|
| `measure_scale_test.sh` | Capture and analyze `kubectl top pod` metrics at each scale test phase |
| `setup_nova_vclusters.sh` | GKE: Create initial scale test setup |
| `add_more_vclusters.sh` | GKE: Add more vClusters to existing setup |
| `auto-resize-workload-cluster.sh` | GKE: Manually resize workload cluster |
| `teardown_gke.sh` | GKE: Delete clusters and clean up |
| `setup_nova_vclusters_aks.sh` | AKS: Create initial scale test setup |
| `add_more_vclusters_aks.sh` | AKS: Add more vClusters to existing setup |
| `aks_nodepool_utils.sh` | AKS: Shared nodepool management functions |
| `teardown_aks.sh` | AKS: Delete resource group and clean up |
| `vcluster_common.sh` | Shared: vCluster creation and retry logic |
| `vcluster-values.yaml` | Shared: vCluster resource configuration |
| `nodepools_setup.md` | Reference: Manual AKS nodepool commands |

## Scale tests with app

I used `https://github.com/selvik/retail-store`

with policy `https://github.com/selvik/retail-store/blob/main/manifests/policies/spread-policy.yaml` modified with adding more labels:

```yaml
apiVersion: policy.elotl.co/v1alpha1
kind: SchedulePolicy
metadata:
  name: retail-spread-policy
spec:
  spreadConstraints:
    spreadMode: Duplicate
    topologyKey: kubernetes.io/metadata.name

  resourceSelectors:
    labelSelectors:
    - matchLabels:
        retail-store-sample: spread
    - matchLabels:
        retail-store-sample: onprem
    - matchLabels:
        retail-store-sample: spill

  namespaceSelector:
    matchExpressions:
    - key: kubernetes.io/metadata.name
      operator: Exists

  groupBy:
    labelKey: retail-store-sample
```

and deployment from `https://github.com/selvik/retail-store/blob/main/manifests/kubernetes.yaml`
