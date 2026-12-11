# Scale test — known issues & live patches

Two chart defaults hard-limit Nova around ~150 vClusters. Live patches below
revert on `kubectl nova install cp`; permanent fix belongs in the helm chart.

| Component | Field | Default | Set to | Why |
|---|---|---|---|---|
| `apiserver` | `resources.limits.cpu` | 500m | **3** (req 1) | Needs ~1.6 cores at ~160 clusters; at 500m it CPU-throttles → kcm crash-loops → new agents can't register (`secrets "<cluster>-kubecfg" not found`). |
| `nova-scheduler` | `resources.limits.ephemeral-storage` | 64Mi | **512Mi** (req 64Mi), or remove | Container logs (~0.66Mi/min under load) exceed 64Mi over a few hours → kubelet evicts pod (exit 137), scheduler churns. |

## apiserver CPU limit

Cascade at ~150-160 clusters: apiserver pinned at 500m, unresponsive →
kube-controller-manager CrashLoopBackOff → `<cluster>-kubecfg` registration
secrets never created → new agents crash-loop. The "~150 wall" was partly this
limit, not just node/vCPU quota.

```bash
CP=kubeconfig-scale-nova-cp
KUBECONFIG=$CP kubectl patch deploy apiserver -n elotl --type json -p '[
  {"op":"replace","path":"/spec/template/spec/containers/0/resources/limits/cpu","value":"3"},
  {"op":"replace","path":"/spec/template/spec/containers/0/resources/requests/cpu","value":"1"}
]'
```

CP nodes are D4s_v3 (~3.86 cores allocatable), so limit 3 fits. After patching,
apiserver settled at ~1.6 cores and kcm + stuck agents recovered on their own.

## nova-scheduler ephemeral-storage limit

Kubelet `stats/summary` shows usage is ~100% container logs (peak ~16Mi observed;
idle 0.3Mi). Only the scheduler has an ephemeral-storage limit — apiserver, etcd,
kcm have none. 512Mi is a safe bound (32× observed peak); removing the limit also
works. Deeper fix: log rotation / lower scheduler verbosity.

```bash
CP=kubeconfig-scale-nova-cp
KUBECONFIG=$CP kubectl patch deploy nova-scheduler -n elotl --type json -p '[
  {"op":"replace","path":"/spec/template/spec/containers/0/resources/limits/ephemeral-storage","value":"512Mi"},
  {"op":"replace","path":"/spec/template/spec/containers/0/resources/requests/ephemeral-storage","value":"64Mi"}
]'
# clear any already-evicted pod:
KUBECONFIG=$CP kubectl delete pod -n elotl -l app=nova-scheduler --field-selector=status.phase=Failed
```
