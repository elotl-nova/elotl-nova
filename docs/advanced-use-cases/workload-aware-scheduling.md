# Workload-Aware Scheduling

Kubernetes Workload-Aware Scheduling lets kube-scheduler place a group of pods together, for example all-or-nothing
(gang scheduling). A `PodGroup` (API group `scheduling.k8s.io`) declares the group and its scheduling policy, such as
`gang.minCount`. An optional `Workload` describes the groups that make up a larger workload. Pods join a `PodGroup`
with `spec.schedulingGroup.podGroupName`. See
[Advancing Workload-Aware Scheduling](https://kubernetes.io/blog/2026/05/13/kubernetes-v1-36-advancing-workload-aware-scheduling/)
for the Kubernetes feature.

Nova places such a gang on a workload cluster, and that cluster's kube-scheduler places its pods all-or-nothing. Nova
chooses the cluster; it does not split a gang, create a `PodGroup`, or decide which pods of a gang run.

This feature is beta in Kubernetes v1.37 and is off by default; Nova support for the feature is experimental.

## When to Use This

Use this pattern when:

- A distributed job, such as AI/ML training, is useful only when all of its pods run at once
- Partly scheduled jobs waste accelerators while they wait for the rest of their pods
- Several clusters could run such a job, and Nova should pick one that can

## Requirements

Workload-Aware Scheduling is beta in Kubernetes v1.37 and off by default. Nova uses the `scheduling.k8s.io/v1beta1`
API, so it needs v1.37 or later on the Nova control plane and on each workload cluster that runs gangs.

### Nova control plane

The Nova control plane's own kube-apiserver must serve the `Workload` and `PodGroup` APIs, so they can be created
through Nova.  Its kube-controller-manager must run `podgroup-protection-controller`, since the API server puts a
deletion-protection finalizer on every `PodGroup`, and only that controller removes it; without it, a `PodGroup`, and
its namespace, can never be deleted.

The nova-scheduler installation does this when `scheduler.workloadAwareScheduling.enabled` is `true`:

```bash
NOVA_WORKLOAD_AWARE_SCHEDULING=true kubectl nova install control-plane ...
```

or, with Helm:

```bash
helm upgrade --install nova-scheduler <chart> --set scheduler.workloadAwareScheduling.enabled=true ...
```

The kube-apiserver and kube-controller-manager then run with the values below. Their image tags
(`apiserver.image.tag`, `controllerManager.image.tag`) are raised to `minKubernetesVersion` if older, never lowered.

| Helm value under `scheduler.workloadAwareScheduling` | novactl environment variable | Default |
|---|---|---|
| `enabled` | `NOVA_WORKLOAD_AWARE_SCHEDULING` | `false` |
| `minKubernetesVersion` | `NOVA_WORKLOAD_AWARE_SCHEDULING_MIN_K8S_VERSION` | `v1.37.0` |
| `featureGates` | `NOVA_WORKLOAD_AWARE_SCHEDULING_FEATURE_GATES` | `GenericWorkload=true` |
| `runtimeConfig` | `NOVA_WORKLOAD_AWARE_SCHEDULING_RUNTIME_CONFIG` | `scheduling.k8s.io/v1beta1=true` |

The chart rejects a `minKubernetesVersion` older than v1.37, and image tags that are not Kubernetes versions such as
`v1.37.0`. To try alpha features, such as
`TopologyAwareWorkloadScheduling` or `WorkloadWithJob`, add their gates to `featureGates`.

nova-scheduler checks which APIs the control plane serves only once, when it starts. If you enable
Workload-Aware Scheduling with the chart or novactl as shown above, this is handled for you:

- nova-scheduler starts with `--workload-aware-scheduling`, so it waits until the workload aware APIs are served before it starts
  watching them. If they are still not served after 5 minutes, nova-scheduler exits, and Kubernetes restarts it.
- The chart restarts nova-scheduler whenever these values change.

If you enable the APIs on the control plane's kube-apiserver some other way, restart nova-scheduler afterwards so it
finds them.

### Workload clusters

Nova does not configure workload clusters. On each cluster that should run gangs, enable the `GenericWorkload` feature
gate on the control plane components, including kube-apiserver and kube-scheduler, and `scheduling.k8s.io/v1beta1=true`
in kube-apiserver's `--runtime-config`. Where your Kubernetes provider manages these components, use its option for
Workload-Aware Scheduling, if it has one.

Each cluster's Nova agent reports whether its cluster supports Workload-Aware Scheduling, in the cluster's
`status.workloadAwareSchedulingSupported`, shown in the `Workload-Aware` column of `kubectl get clusters -o wide`:

```bash
kubectl --context=nova get clusters \
  -o custom-columns=NAME:.metadata.name,K8S-VERSION:.spec.kubernetesversion,WORKLOAD-AWARE:.status.workloadAwareSchedulingSupported
```

```
NAME    K8S-VERSION   WORKLOAD-AWARE
wlc-1   1.37          true
wlc-2   1.36          false
```

The agent reports support if the cluster's API server serves the `Workload` and `PodGroup` APIs and keeps a pod's
`schedulingGroup` field, which it drops when the gate is off. It checks this with a dry-run pod in `kube-system`, which
is never created. The agent cannot see kube-scheduler's flags: on a cluster where only the API server has the gate on,
it reports support, but kube-scheduler places the gang's pods one by one.

## How Nova Places a Gang

A schedule group needs Workload-Aware Scheduling if it contains a `Workload` or `PodGroup`, or a workload whose pods
set `schedulingGroup`, such as a Pod, Job, CronJob, Deployment or StatefulSet. For such a group, Nova:

- Considers only clusters that report support. If none of the clusters the policy selects do, Nova does not place the
  group, raises a `SchedulingFailed` warning event on its `ScheduleGroup`, and tries again periodically, so the group
  is placed once a cluster gains support.
- Creates the `Workload` and `PodGroup` on the cluster before the pods that join them.
- Does not split the group across clusters. Each cluster would get part of the gang's pods but an unchanged
  `minCount`, so none could ever schedule its part:
  - A `SchedulePolicy` with `spreadMode: Divide` is not applied to the group: Nova raises a `SchedulingFailed` warning
    event on its `ScheduleGroup`. This holds for the whole group, even if only one cluster matches. Use
    `spreadMode: Duplicate` to run a complete copy of the gang on each cluster.
  - With multi-cluster capacity placement (`scheduler.multiClusterCapacity`), the group waits for a single cluster
    with room.

Other schedule groups are placed as usual.

## Example

Put the gang's `PodGroup`, its `Workload` if any, and the workload whose pods join it in the same schedule group, by
giving them the same `groupBy` label value, so Nova places them on the same cluster. Nova does not create a
namespace on a workload cluster unless the namespace is placed too, so give the namespace the same labels.

```yaml
apiVersion: policy.elotl.co/v1alpha1
kind: SchedulePolicy
metadata:
  name: training-policy
spec:
  namespaceSelector:
    matchLabels:
      kubernetes.io/metadata.name: training
  groupBy:
    labelKey: training-group
  orderedClusterSelector:
    matchExpressions:
      - key: kubernetes.io/metadata.name
        operator: In
        values: [wlc-1, wlc-2]
  resourceSelectors:
    labelSelectors:
      - matchLabels:
          app: training
---
apiVersion: v1
kind: Namespace
metadata:
  name: training
  labels: {app: training, training-group: job-1}
---
apiVersion: scheduling.k8s.io/v1beta1
kind: Workload
metadata:
  name: job-1
  namespace: training
  labels: {app: training, training-group: job-1}
spec:
  podGroupTemplates:
  - name: workers
    schedulingPolicy:
      gang:
        minCount: 4
---
apiVersion: scheduling.k8s.io/v1beta1
kind: PodGroup
metadata:
  name: job-1
  namespace: training
  labels: {app: training, training-group: job-1}
spec:
  workloadRef:
    workloadName: job-1
    templateName: workers
  schedulingPolicy:
    gang:
      minCount: 4
---
apiVersion: batch/v1
kind: Job
metadata:
  name: job-1
  namespace: training
  labels: {app: training, training-group: job-1}
spec:
  parallelism: 4
  completions: 4
  template:
    spec:
      restartPolicy: Never
      schedulingGroup:
        podGroupName: job-1
      containers:
      - name: worker
        image: registry.k8s.io/pause:3.10
        resources:
          requests:
            cpu: 100m
```

Nova places the group on `wlc-1` if it supports Workload-Aware Scheduling, otherwise on `wlc-2`. On the workload
cluster, kube-scheduler then schedules the Job's 4 pods together, or none of them.

## Current Limitations

- **kube-scheduler.** A cluster's agent cannot tell whether kube-scheduler has the feature gate on (see
  [Workload clusters](#workload-clusters)).
- **Capacity.** Capacity-based placement currently counts all of a group's pods, not just `minCount`.  Support for
  topology constraints on `Workload` or `PodGroup` requires the alpha `TopologyAwareWorkloadScheduling` feature gate,
  which is not currently supported on Nova
- **Rescheduling.** Like other groups, Nova moves a gang to another cluster when its pods cannot be scheduled. It
  decides this from the pods and their Job or other workload, not from PodGroup status.
- **Custom resources.** A custom resource whose pods join a `PodGroup` is recognized as needing Workload-Aware
  Scheduling only if the `PodGroup` or `Workload` is in its schedule group.
- **Gangs declared on a Job.** A gang declared in a Job's `spec.scheduling`, for the Job controller to create the
  `Workload` and `PodGroup`, needs the alpha `WorkloadWithJob` gate, which is not currently supported on Nova.
- **Annotation-based scheduling.** When you choose the cluster yourself with the `nova.elotl.co/cluster` annotation,
  Nova does not check that the cluster supports Workload-Aware Scheduling.
- **Upgrades.** Agents older than this feature do not report WAS support, so their clusters are treated as unsupported
  until their agents are upgraded.
