# Simulated MNNVL (Multi-Node NVLink) placement test on kind

Tests Nova's multi-host, topology-aware GPU placement (clique-aware `FitPodsOntoNodes`, and `ComputeDomain`
ordering in schedule groups) on a laptop, with no GPUs and no NVIDIA driver.

## Why this works

Nova's placement check never talks to the NVIDIA driver or the `ComputeDomain` controller. It reads, through
the Nova agent's `Cluster.status`:

| Input | Real source | Simulated here by |
|---|---|---|
| `nvidia.com/gpu.clique` node label | GPU Operator | `kubectl label node` |
| `nvidia.com/gpu` allocatable (static path) | device plugin | `kubectl patch node --subresource=status` |
| `gpu.nvidia.com` `ResourceSlice`s (DRA path) | gpu-kubelet-plugin | hand-made `ResourceSlice`s |
| required pod affinity on `nvidia.com/gpu.clique` | the workload | the test Deployments |

The `ComputeDomain` CRD (`computedomain-crd.yaml`, copied from NVIDIA's DRA driver chart) is installed on the Nova
control plane and the workload clusters so Nova can create `ComputeDomain` objects, but no controller reconciles
them.

## Run

```bash
export NOVA_KIND_WORKLOAD_WORKERS=3          # 3 worker nodes per workload cluster (default 0)
export IMAGE_TAG="$(make get-nova-image-tag)"
export SKIP_PRELOAD_TEST_IMAGES=true
export DOCKER_BUILD_EXTRA_ARGS=--platform=linux/arm64
./systest/nova/setup_e2e_test_novactl.sh

./systest/nova/mnnvl/setup_mnnvl_sim.sh      # label nodes, fake GPUs, install CRD
./systest/nova/mnnvl/run_mnnvl_sim_test.sh   # run scenarios

./systest/nova/teardown_kind_cluster.sh      # when done
```

`setup_mnnvl_sim.sh` and `run_mnnvl_sim_test.sh` need `kind`, `kubectl`, `envsubst`. Run them from anywhere in the repo.

## Layout and scenarios

Default layout (`MNNVL_CLIQUES_W1="a a a"`, `MNNVL_CLIQUES_W2="b b c"`, 4 GPUs per node):

- workload-1: one clique of 3 nodes
- workload-2: a clique of 2 nodes and a clique of 1 node (3 nodes in total, but no 3-node clique)

`policy.yaml` prefers workload-2 (`orderedClusterSelector`), so a workload only lands on workload-1 when
workload-2 is rejected:

| Scenario | Replicas (1 GPU, 1 per node, same clique) | Expected |
|---|---|---|
| `cd2` | 2 | workload-2 (fits its 2-node clique; preferred) |
| `cd3` | 3 | workload-1 (workload-2 has 3 nodes but no 3-node clique) |
| `cd4` | 4 | nowhere (no 4-node clique) |

`cd3` is the one that distinguishes clique-aware placement from plain node counting.

## Limits of the simulation

- Static-GPU pods (`nvidia.com/gpu` limit) actually run on the simulated nodes (pause image; no GPU used).
- The DRA slices are visible to Nova but no driver serves them, so pods that reference a real claim stay
  `Pending`. `MNNVL_WITH_CHANNEL_CLAIM=1` adds the `ResourceClaimTemplate` a real `ComputeDomain` controller would
  auto-create, to check placement and ordering only.
- No IMEX, no NVLink, no `ComputeDomain` status: this validates Nova's decisions, not the driver's behavior.
