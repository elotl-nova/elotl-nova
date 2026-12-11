# Workload-Aware Scheduling on kind

For how Nova handles Workload-Aware Scheduling, see
[docs/advanced-use-cases/workload-aware-scheduling.md](../../../docs/advanced-use-cases/workload-aware-scheduling.md).

A local Nova environment for exploring Kubernetes Workload-Aware Scheduling (`Workload` / `PodGroup` objects, gang
scheduling and topology-aware scheduling of a group of pods; see
https://kubernetes.io/blog/2026/05/13/kubernetes-v1-36-advancing-workload-aware-scheduling/).

It is the usual Nova kind setup (`cp` + `workload-1` + `workload-2`), except that:

| | Default kind setup | This setup |
|---|---|---|
| Kubernetes (kind nodes) | `K8S_VERSION` in `k8s-versions.env` | v1.37.0 (`WAS_K8S_VERSION`) |
| Worker nodes per workload cluster | 0 | 3 (`NOVA_KIND_WORKLOAD_WORKERS`) |
| Feature gates | none | `GenericWorkload` |
| Runtime config | none | `scheduling.k8s.io/v1beta1` |
| Nova control plane kube-apiserver / kube-controller-manager | `K8S_VERSION` in `k8s-versions.env` | v1.37.0, same gates and runtime config |

The feature gates and runtime config are in `kind-cluster-config.yaml`, which is added to every kind cluster
definition through the opt-in `NOVA_KIND_EXTRA_CLUSTER_CONFIG` variable of
`try-nova-public-dir/scripts/setup_kind_cluster.sh.inc`. When that variable is unset (the default), the normal kind
setup and CI are unchanged.

Only beta features are enabled, so the environment is like a cluster where Workload-Aware Scheduling is turned on but
alpha features are not. A gang set on a Job's `.spec.scheduling` needs the alpha `WorkloadWithJob` gate, so Nova's
check for it is not exercised here. To try alpha features such as `TopologyAwareWorkloadScheduling` or `WorkloadWithJob`,
set `WAS_KIND_CLUSTER_CONFIG` to a copy of `kind-cluster-config.yaml` that adds them, and `WAS_FEATURE_GATES` and
`WAS_RUNTIME_CONFIG` (for the Nova control plane) to match, for example
`WAS_FEATURE_GATES=GenericWorkload=true,WorkloadWithJob=true`.

The Nova control plane runs its own kube-apiserver (a pod in the `cp` cluster). The setup script installs Nova with the
chart's `scheduler.workloadAwareScheduling` values enabled, through novactl's `NOVA_WORKLOAD_AWARE_SCHEDULING*`
variables, so the control plane runs v1.37.0 with the same gates and runtime config, and `Workload` and `PodGroup`
objects can be created through Nova, not only directly in a workload cluster. It also adds
`podgroup-protection-controller` to the control plane's kube-controller-manager: the API server puts a
deletion-protection finalizer on every `PodGroup`, and without that controller a `PodGroup` on the control plane, and
its namespace, can never be deleted. To do the same outside kind:

```bash
NOVA_WORKLOAD_AWARE_SCHEDULING=true kubectl nova install cp ...
# or, with Helm
helm upgrade --install nova-scheduler <chart> --set scheduler.workloadAwareScheduling.enabled=true ...
```

The chart's `scheduler.workloadAwareScheduling` values (`minKubernetesVersion`, default v1.37.0, `featureGates` and
`runtimeConfig`) are set by `NOVA_WORKLOAD_AWARE_SCHEDULING_MIN_K8S_VERSION`,
`NOVA_WORKLOAD_AWARE_SCHEDULING_FEATURE_GATES` and `NOVA_WORKLOAD_AWARE_SCHEDULING_RUNTIME_CONFIG`. The control plane's
image tags are raised to `minKubernetesVersion` if older, never lowered, and one older than v1.37 is rejected, since the
APIs are not beta there. The workload clusters are not changed by Nova: their API server, controller manager, scheduler and
kubelet need the gates and runtime config.

## Run

```bash
./systest/nova/workloadaware/setup_workloadaware.sh   # builds Nova images, creates clusters, installs Nova
./systest/nova/workloadaware/run_gang_smoke_test.sh   # gang scheduling check on workload-1 (WAS_CLUSTER=workload-2 for the other)
./systest/nova/workloadaware/run_nova_gang_test.sh    # the same gang placed through Nova, plus status and deletion checks
./systest/nova/workloadaware/run_nova_gang_split_test.sh  # Nova does not split a gang across clusters
./systest/nova/teardown_kind_cluster.sh               # when done
```

The script needs `kind`, `kubectl`, `jq`, `envsubst` and Docker. Run it from anywhere in the repo. It refuses to
start if `cp`, `workload-1` or `workload-2` kind clusters already exist, because the shared kind setup would reuse
them without the feature gates. It sets these defaults, and you can override each one:
`IMAGE_TAG=$(make get-nova-image-tag)`, `SKIP_PRELOAD_TEST_IMAGES=true`, and
`DOCKER_BUILD_EXTRA_ARGS=--platform=linux/arm64` on Apple Silicon.

Kubeconfigs:

```bash
export KUBECONFIG=${HOME}/.nova/nova/nova-kubeconfig                  # Nova control plane
kind get kubeconfig --name workload-1 > /tmp/kubeconfig-workload-1    # a workload cluster
kubectl api-resources --api-group=scheduling.k8s.io
kubectl explain workload --api-version=scheduling.k8s.io/v1beta1
```

Use a kubectl client of v1.36 or later so that `kubectl explain` knows the new types.

`run_gang_smoke_test.sh` creates a `PodGroup` with `gang.minCount: 4`. It checks that 3 member pods (joined to the
group with `spec.schedulingGroup.podGroupName`) stay Pending, and that all 4 are scheduled once the 4th pod is
created.

## Mixed fleet

To test a fleet where only some clusters support Workload-Aware Scheduling, create workload-2 without the gates and
runtime config, then run the test:

```bash
./systest/nova/teardown_kind_cluster.sh
WAS_UNSUPPORTED_CLUSTER=workload-2 ./systest/nova/workloadaware/setup_workloadaware.sh
./systest/nova/workloadaware/run_nova_mixed_fleet_test.sh
```

It checks what each agent reports, that a gang avoids workload-2 even though the policy prefers it, that an ordinary
Job still goes there, and that a gang whose policy allows only workload-2 is not placed.

## Notes

- During cluster creation, `kind load` can print `failed to load image ... content digest ... not found` for the MetalLB
  images on some nodes. You can ignore it: those nodes pull the images from quay.io instead.

- Docker needs enough memory for 7 kind nodes plus the Nova control plane (8 GB works for light use).
- Nova watches `Workload` and `PodGroup` (`scheduling.k8s.io/v1beta1`) only where they are served. nova-scheduler checks
  when it starts, so restart it if the API is enabled later. Its capacity check does not
  read `minCount` or topology constraints, and it does not use `PodGroup` status to decide when to reschedule.
- A group that contains a `Workload` or `PodGroup`, or a workload whose pods set `schedulingGroup`, only goes to clusters
  whose agent reports `status.workloadAwareSchedulingSupported`. The agent checks that the API server serves the APIs and
  keeps the field on a dry-run pod in `kube-system`. It cannot see kube-scheduler's feature gate, so a cluster with the
  gate on for the API server only is still reported as supported, and its gangs would not be scheduled as gangs.
- Nova does not split a group with a gang across clusters, since each cluster would get part of the pods and an unchanged
  `minCount`, and none could ever schedule its part. A spread policy with `spreadMode: Divide` is rejected with a warning
  event on the `ScheduleGroup`, for the whole group, even if it has one matching cluster; `spreadMode: Duplicate` places a
  complete copy on each cluster. With `--multi-cluster-capacity`, the gang waits for a single cluster with room.
- `run_nova_gang_test.sh` also reports the pod and `PodGroup` conditions of a complete gang that does not fit. Nothing in
  Nova depends on them yet; they are printed to inform that work.
