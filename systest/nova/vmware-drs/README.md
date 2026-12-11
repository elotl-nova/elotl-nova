# Prototype: Nova placing VMware VMs onto DRS clusters (schedule-only mode)

Nova picks the workload cluster; the cluster's own scheduler picks the node. vSphere splits placement the same
way: something picks the DRS cluster, then DRS picks the ESXi host. This prototype puts Nova in the first role for
VMs, without changing Nova. It runs on a laptop against a simulated vCenter (govmomi `vcsim`).

## Mapping

| vSphere | Nova / Kubernetes | Done by |
|---|---|---|
| DRS cluster | a Nova workload cluster: a kind cluster used only as a *shadow* of the DRS cluster | setup |
| ESXi host | KWOK `Node` (no kubelet); allocatable = cores × `VCPUS_PER_CORE`, memory − `HOST_MEMORY_RESERVE_PERCENT` | `sync` |
| host in maintenance / disconnected | cordoned Node (the nova-agent leaves it out of `Cluster.status`) | `sync` |
| host custom attribute `nova.label.<k>=<v>` | Node label `vmware.elotl.co/<k>=<v>` | `sync` |
| host custom attribute `nova.vgpus=<n>` | Node allocatable `nvidia.com/gpu: <n>` | `sync` |
| powered-on VM | Pod bound to its host's Node with requests = vCPUs / configured memory | `sync` |
| VM's vGPU devices | that Pod's `nvidia.com/gpu` request and limit, one per device | `sync` |
| VM to place | Pod on the Nova control plane labeled `vmware.elotl.co/vm-request=true` | user |
| VM-host "must" / "must not" rule | the request's `nodeSelector` and required node affinity, on host labels or the Node name | user |
| VMs that must land together | same `vm-group` label (`SchedulePolicy.groupBy`) | user |
| VM-VM "separate hosts" rule | required pod anti-affinity on `kubernetes.io/hostname` among requests of one `vm-group` | user |
| VM-VM "keep together" rule | required pod affinity on `kubernetes.io/hostname` among requests of one `vm-group` | user |
| Nova's decision | `nova.elotl.co/target-cluster` label on the request, schedule status `delegated` | Nova |
| carrying out the decision | create + power on the VM in that DRS cluster's resource pool, with one vGPU per `nvidia.com/gpu` limit; destroy it when the request is deleted | `place` |

The nova-agents run with `--orchestration-enabled=false --rescheduling-enabled=false`, so Nova only decides.
The nova-scheduler runs with `--capacity-reservation-ttl=90s` (`NOVA_CAPACITY_RESERVATION_TTL`; `0` disables), so
capacity Nova has just committed to a VM counts against its cluster until the VM shows up in `Cluster.status`.
The stock agent reports each shadow cluster's per-node free capacity, and Nova's capacity check bin-packs VMs
per host (`FitPodsOntoNodes`). A VM has to fit on one host, not only within the cluster's total free capacity.
This includes vGPUs: Nova already counts `nvidia.com/gpu` (node allocatable minus pod limits), so they need no
Nova changes. It also includes host constraints: Nova only counts hosts that match the request's `nodeSelector` and
required node affinity, so VM-host rules need no Nova changes either. The same goes for VMs that must run on
separate hosts or together on one host: among the requests of one `vm-group`, Nova fits requests with required
pod anti-affinity on `kubernetes.io/hostname` onto different hosts, and requests with required pod affinity on it
onto a host with the VMs they select (see Known limits).

```
 vcsim ──sync──▶ workload-1 (KWOK nodes) ─┐ nova-agents (schedule-only)
       ──sync──▶ workload-2 (KWOK nodes) ─┘        │ Cluster.status
                                            Nova control plane ◀── VM request Pods
       ◀─place── target-cluster label + schedule "delegated"
```

## Run

```bash
export DOCKER_BUILD_EXTRA_ARGS=--platform=linux/arm64     # Apple Silicon
./systest/nova/vmware-drs/run_vmware_drs_sim.sh           # kind env + sim + scenarios + teardown
KEEP_CLUSTERS=yes ./systest/nova/vmware-drs/run_vmware_drs_sim.sh
```

Or step by step, against an existing kind env from `./systest/nova/setup_e2e_test_novactl.sh`:

```bash
./systest/nova/vmware-drs/setup_vmware_drs_sim.sh      # schedule-only agents, reservation TTL, KWOK, vcsim, sync, place, policy
./systest/nova/vmware-drs/run_vmware_drs_sim_test.sh   # scenarios
./systest/nova/vmware-drs/teardown_vmware_drs_sim.sh   # stop sim/adapter; kind clusters stay
```

Needs `kind`, `kubectl`, `jq`, `go`, `curl`, `envsubst`. KWOK manifests are fetched from GitHub
(`KWOK_VERSION`, default v0.8.0). Logs and pid files: `$TMPDIR/nova-vmware-drs-sim/`.

Once set up, you can submit your own requests:

```yaml
apiVersion: v1
kind: Pod
metadata:
  name: db-1
  namespace: vm-requests
  labels: {vmware.elotl.co/vm-request: "true", vm-group: db-1}
  annotations: {vmware.elotl.co/vm-name: "db-1"}   # optional; default <namespace>-<name>
spec:
  nodeSelector: {vmware.elotl.co/esxi-host: "true"}  # add e.g. vmware.elotl.co/gpu: a100 to require a host label
  tolerations: [{key: kwok.x-k8s.io/node, operator: Exists, effect: NoSchedule}]
  containers:
  - {name: vm, image: registry.k8s.io/pause:3.9, resources: {requests: {cpu: "4", memory: 16Gi}}}
```

To restrict hosts beyond exact label matches, add required node affinity. For example, this allows only
`gpu=a100` or `gpu=h100` hosts, and never host `DC0_C0_H0`:

```yaml
  affinity:
    nodeAffinity:
      requiredDuringSchedulingIgnoredDuringExecution:
        nodeSelectorTerms:
        - matchExpressions: [{key: vmware.elotl.co/gpu, operator: In, values: [a100, h100]}]
          matchFields: [{key: metadata.name, operator: NotIn, values: [dc0-c0-h0]}]
```

Node names are host names in lower case, with each run of characters other than letters, digits, `-` and `.`
replaced by `-` (`DC0_C0_H0` is `dc0-c0-h0`).
Preferred node affinity is ignored, by Nova and by the placer.

To keep the VMs of a group on separate hosts, give each request required pod anti-affinity on
`kubernetes.io/hostname` that selects the group:

```yaml
  affinity:
    podAntiAffinity:
      requiredDuringSchedulingIgnoredDuringExecution:
      - topologyKey: kubernetes.io/hostname
        labelSelector: {matchLabels: {vm-group: db}}
```

To keep them on one host instead, use `podAffinity` with the same term. As in Kubernetes, a request may only go
to a host running a VM whose request matches all of its terms; if there is none and the request matches its own
terms, as in a group selecting itself, it may go to any host, and the rest of the group follows it there. A
request can also select another group's VMs, e.g. `{app: db}` to run with the database VM, which must then be in
the same `vm-group` for Nova to check it (see Known limits).

To ask for vGPUs, add a limit, e.g. `limits: {nvidia.com/gpu: "1"}`. Kubernetes requires a limit for extended
resources, and Nova counts GPUs by limit. The VM gets one vGPU device per unit, with the profile from the
`vmware.elotl.co/vgpu-profile` annotation or else the placer's `--vgpu-profile` (setup default `grid_a100-40c`,
`VGPU_PROFILE`).

## Scenarios

The default fleet has hosts of 16 cores / 64 GiB, pre-loaded with 4 vCPU / 16 GiB VMs.

- `DC0_C0` is shadowed by workload-1, which the policy prefers. Each host runs 2 VMs, leaving 8 vCPU / 32 GiB
  free. `DC0_C0_H2` is in maintenance. `DC0_C0_H0` has 1 vGPU.
- `DC0_C1` is shadowed by workload-2. Each host runs 1 VM, leaving 12 vCPU / 48 GiB free. `DC0_C1_H0` has
  `gpu=a100` and 2 vGPUs.

vGPUs per host come from `VCSIM_HOST_VGPUS` (default `DC0_C0_H0=1 DC0_C1_H0=2`).

| scenario | request | expected | shows |
|---|---|---|---|
| small | 2 vCPU | workload-1 | preference order |
| wide | 10 vCPU | workload-2 | per-host fit: workload-1 has 16 vCPU free in total but ≤8 per host |
| gpu | 2 vCPU + `gpu=a100` | workload-2, on `DC0_C1_H0` | host attributes as node labels |
| affinity | 2 vCPU + node affinity `gpu In (a100, h100)` | workload-2, on `DC0_C1_H0` | required node affinity on host labels |
| avoid | 2 vCPU + node affinity `metadata.name NotIn (DC0_C0_H0, DC0_C0_H1)` | workload-2 | VM-host "must not" rule: with `DC0_C0_H2` in maintenance, workload-1 has no eligible host |
| huge | 14 vCPU | none | nothing fits → stays pending (no autoscaler on shadow clusters) |
| spread3 | 3 × 2 vCPU, one group, anti-affinity on hostname | workload-2, each VM on its own host | VM-VM "separate hosts" rule: workload-1 has the vCPU but only 2 schedulable hosts |
| pack3 | 3 × 2 vCPU, one group | workload-1 | the contrast to spread3: capacity alone fits workload-1 |
| together3 | 3 × 4 vCPU, one group, affinity on hostname | workload-2, all VMs on one host | VM-VM "keep together" rule: no workload-1 host has 12 vCPU free |
| loose3 | 3 × 4 vCPU, one group | workload-1 | the contrast to together3: 2 hosts with 8 vCPU free each fit the VMs apart |
| app3 | 3 × 6 vCPU, one group | workload-2 | maintenance mode leaves workload-1 room for only 2; the group is not split |
| vgpu1 | 2 vCPU + 1 vGPU | workload-1 | vGPUs as `nvidia.com/gpu`; `DC0_C0_H0` has one free |
| vgpu2 | 2 vCPU + 2 vGPU | workload-2 | per-host vGPU fit: no workload-1 host has 2 |
| vgpuapp | 2 × (2 vCPU + 1 vGPU), one group | workload-2 | workload-1 has only 1 vGPU in total |
| burst | 4 × 6 vCPU, independent, at once | ≤2 on workload-1 | capacity reservations cover the capacity lag (below) |

Each check covers both Nova's decision and the VM actually running in the matching DRS cluster.

## Adapter (`adapter/`)

`adapter/` is a separate Go module, so govmomi stays out of Nova's `go.mod`. `go test ./...` there runs unit
tests, including an in-process vcsim test.

- `vmware-drs-adapter sim`: vcsim with N DRS clusters × M hosts, configurable host size, pre-existing VMs, host
  labels, host vGPU counts (`--host-vgpus <host>=<n>`) and maintenance mode.
- `vmware-drs-adapter sync --drs-cluster <path> --kubeconfig <shadow>`: runs once per DRS cluster and polls
  vCenter every 5s. It takes flags `--vcpus-per-core` and `--host-memory-reserve-percent`.
- `vmware-drs-adapter place --map <nova-cluster>=<drs-path> ...`: the external orchestrator.
  - `--host-selection drs` (the default) leaves the host to vCenter/DRS.
  - `--host-selection most-free` picks a host itself, counting cpu, memory and vGPUs, among the hosts whose shadow
    Node matches the request's `nodeSelector` and required node affinity. It skips hosts where a VM it placed for
    another request conflicts with the request's required hostname pod anti-affinity, or the other request's with
    this one, and, for a request with required hostname pod affinity, hosts without a VM it placed whose request
    matches all its terms (any host, if there is no such VM and the request matches its own terms). Requests
    without pod affinity are placed first in each round; one whose affinity is unsatisfied is retried in the next.
    This is needed on vcsim, which picks hosts at random instead of running DRS.
    It counts host capacity the way sync reports it to Nova, so pass the placer the same `--vcpus-per-core` and
    `--host-memory-reserve-percent` as sync (the setup script does).
  - The placer keeps each request's VM powered on: if the VM exists but is off (for example, power-on failed
    after the VM was created), it powers the VM on again in the next round.
  - `--vgpu-profile` is the default vGPU profile for requests with `nvidia.com/gpu` limits. The VM's memory is
    reserved in full, as vSphere requires for vGPU VMs.

It should work against a real vCenter (`--vcenter-url https://user:pass@vc/sdk`, `--host-selection drs`), but
it has only been run against vcsim.

## Known limits of the Simulation

- **Capacity lag and bursts.** Nova does not see a new VM in `Cluster.status` until the following happen in order:
  1. The placer creates the VM.
  2. `sync` mirrors it.
  3. The agent's next full reconcile runs (every 30s).

  Without reservations, requests that arrive in that window can over-commit a cluster: in a reference run with
  `NOVA_CAPACITY_RESERVATION_TTL=0`, Nova sent all 4 `burst` requests to workload-1, which had room for 2. The
  placer refused the other 2, and with rescheduling off they stayed unplaced until resubmitted. The setup therefore
  sets the nova-scheduler `--capacity-reservation-ttl` (default 90s, covering the window above plus margin), and
  the `burst` scenario fails if more requests go to workload-1 than fit there. A reservation lasts the full TTL
  even after the VM appears in `Cluster.status`, so for up to 90s after a placement its capacity may be counted
  twice, which can push a following request to a less-preferred cluster. Other remedies are submitting related VMs
  as one group, or a placer-side admission check with retry.

  vGPUs feel this most, because hosts have few. Nova fits reserved VMs onto GPU hosts first. In a reference run,
  the `app3` reservations (3 × 6 vCPU) took all the free vCPU of `DC0_C1_H0`, so a 2-vGPU request that followed
  within the TTL fit nowhere, although that host's 2 vGPUs were free. Requests that only one host can take
  (`gpu`, `affinity`) are hit the same way when earlier reservations land on that host. The test script waits out
  the TTL before each vGPU scenario and each of those.

  Note that when Nova is run with `--rescheduling-enabled=true` (default), Nova automatically attempts to remediate
  an over-committed cluster via rescheduling.  When the Nova agent detects that a scheduling group is pending due
  to insufficient appropriate resources, it requests the Nova control plane to reschedule the scheduling group.

- **VM-host and VM-VM rules are not passed to DRS.** Nova picks a cluster with eligible hosts, and
  `--host-selection most-free` keeps to them, but with `--host-selection drs` the placer creates no DRS rules, so
  DRS may put the VM on any host in the cluster, anti-affine VMs on one host, and affine VMs on different hosts. A
  real deployment would create a DRS VM group, host group and "must run on" rule per host-constrained request, and
  a "separate virtual machines" or "keep virtual machines together" rule per anti-affine or affine group. vcsim
  does not enforce DRS rules.
- **VM-VM rules only within a group.** Nova checks required hostname pod anti-affinity and affinity only among
  the requests it fits together, i.e. one `vm-group`. It does not check them against VMs already running, against
  capacity reservations, or between requests submitted separately, so put VMs that must be apart, or together, in
  one group. A request whose affinity terms do not all match requests in its group has its affinity ignored by
  Nova (left to the cluster, as with pods). The placer (`most-free`) also checks both rules against the VMs it
  placed for earlier requests, which can make it refuse a VM Nova sent (see placer.log): for example, an affine
  request whose group-mates' host has filled up, or one whose terms select a VM placed earlier that Nova did not
  consider. Rules on other topology keys (e.g. a rack host label) are not supported. Use a `vm-group` to keep VMs
  in one cluster.
- **Resources modeled:** cpu, memory and vGPUs. Datastore free space and networks are not modeled. Yes/no
  reachability can be a host label. Other quantities would need estimator support (extended resources or DRA
  slices).
- **vGPUs are counted, not typed.** A host's vGPU count is its `nova.vgpus` custom attribute, set by the operator.
  It is not read from the host's GPU inventory. Each vGPU counts as one `nvidia.com/gpu` whatever its profile.
  That is exact for full-GPU profiles or passthrough. For a fractional profile (for example `grid_a100-4c`, 10 per
  A100), set `nova.vgpus` to GPUs × vGPUs per GPU and keep one profile per host. You can pin the profile with a
  host label that requests select. Mixed profiles on one host, and the rule that all vGPUs on one physical GPU
  share a profile, are not modeled. They would need a resource per profile or DRA. vcsim accepts vGPU devices but
  does not enforce GPU capacity, so only a real vCenter checks the placement against its hardware.
- **CPU and memory basis.** One vCPU counts as one cpu against cores × overcommit ratio. Memory is the
  configured size, not reservations or shares.
- **No cross-cluster moves.** Rescheduling is off. vMotion between clusters would need a relocation executor in
  the placer.
