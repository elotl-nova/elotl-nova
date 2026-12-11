// Copyright The Nova Authors
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.
//
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"cmp"
	"context"
	"encoding/hex"
	"flag"
	"fmt"
	"hash/fnv"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/vmware/govmomi/find"
	"github.com/vmware/govmomi/object"
	"github.com/vmware/govmomi/vim25"
	"github.com/vmware/govmomi/vim25/types"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apivalidation "k8s.io/apimachinery/pkg/api/validation"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/component-helpers/scheduling/corev1/nodeaffinity"
)

const (
	// LabelVMRequest marks a Pod submitted to the Nova control plane as a VM placement request.
	LabelVMRequest = labelPrefix + "vm-request"
	// AnnotationRequestVMName optionally sets the VM name; the default is "<namespace>-<name>".
	AnnotationRequestVMName = labelPrefix + "vm-name"
	// AnnotationVGPUProfile optionally sets the vGPU profile of a request with nvidia.com/gpu limits; the
	// default is the placer's --vgpu-profile.
	AnnotationVGPUProfile = labelPrefix + "vgpu-profile"

	// Written by Nova (see pkg/nova/schedule_object.go and pkg/nova/schedule.go).
	novaTargetClusterLabel = "nova.elotl.co/target-cluster"
	novaScheduleDelegated  = "delegated"
)

type placer struct {
	vcURL            string
	nova             kubernetes.Interface
	clusters         map[string]string // Nova cluster name -> DRS cluster inventory path
	hostSelection    string
	capacity         CapacityModel // must match the sync processes', so most-free agrees with Nova's view
	vgpuProfile      string
	requireDelegated bool
	vc               *vim25.Client
	// placed remembers requests handled in this process so a slow vCenter listing does not cause a double
	// create; vCenter (VM name + annotation) stays the source of truth across restarts.
	placed map[string]bool
}

type clusterMapFlag map[string]string

func (m clusterMapFlag) String() string { return fmt.Sprint(map[string]string(m)) }
func (m clusterMapFlag) Set(v string) error {
	nova, drs, ok := strings.Cut(v, "=")
	if !ok || nova == "" || drs == "" {
		return fmt.Errorf("want <nova-cluster>=<drs-cluster-path>, got %q", v)
	}
	m[nova] = drs
	return nil
}

// runPlace plays the "external orchestrator" that Nova's schedule-only mode delegates to. It watches VM
// request Pods on the Nova control plane; once Nova has picked a cluster (target-cluster label) and that
// cluster's agent has accepted it (schedule status "delegated"), it creates and powers on the VM in the
// matching DRS cluster. When a request is deleted, the VM is destroyed.
func runPlace(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("place", flag.ExitOnError)
	p := &placer{clusters: clusterMapFlag{}, placed: map[string]bool{}}
	var kubeconfig string
	var interval time.Duration
	fs.StringVar(&p.vcURL, "vcenter-url", "", "vCenter SDK URL with credentials")
	fs.StringVar(&kubeconfig, "nova-kubeconfig", "", "kubeconfig of the Nova control plane")
	fs.Var(clusterMapFlag(p.clusters), "map", "<nova-cluster>=<drs-cluster-path>; repeat per cluster")
	fs.StringVar(&p.hostSelection, "host-selection", "drs",
		`"drs": let vCenter/DRS pick the host (vcsim picks at random); `+
			`"most-free": pick the host with the most free memory that fits (emulates DRS initial placement on vcsim)`)
	fs.Float64Var(&p.capacity.VCPUsPerCore, "vcpus-per-core", 1,
		"vCPU:pCPU overcommit ratio for most-free host selection; use the value given to sync")
	fs.Float64Var(&p.capacity.HostMemoryReservePercent, "host-memory-reserve-percent", 0,
		"percent of each host's memory held back for most-free host selection; use the value given to sync")
	fs.StringVar(&p.vgpuProfile, "vgpu-profile", "",
		"vGPU profile (e.g. grid_a100-40c) for requests with nvidia.com/gpu limits and no "+AnnotationVGPUProfile+" annotation")
	fs.BoolVar(&p.requireDelegated, "require-delegated", true,
		"wait until the target cluster's nova-agent marks the schedule delegated before creating the VM")
	fs.DurationVar(&interval, "interval", 2*time.Second, "poll interval")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if p.vcURL == "" || kubeconfig == "" || len(p.clusters) == 0 {
		return fmt.Errorf("--vcenter-url, --nova-kubeconfig and at least one --map are required")
	}
	if p.hostSelection != "drs" && p.hostSelection != "most-free" {
		return fmt.Errorf("--host-selection must be drs or most-free")
	}
	cfg, err := clientcmd.BuildConfigFromFlags("", kubeconfig)
	if err != nil {
		return err
	}
	p.nova = kubernetes.NewForConfigOrDie(cfg)
	vc, err := connect(ctx, p.vcURL)
	if err != nil {
		return err
	}
	defer func() { _ = vc.Logout(context.Background()) }()
	p.vc = vc.Client

	log.Printf("place: clusters %v, host selection %s", p.clusters, p.hostSelection)
	return every(ctx, interval, func() {
		if err := p.reconcile(ctx); err != nil {
			log.Printf("place: %v", err)
		}
	})
}

func (p *placer) reconcile(ctx context.Context) error {
	reqs, err := p.nova.CoreV1().Pods(metav1.NamespaceAll).List(ctx, metav1.ListOptions{LabelSelector: LabelVMRequest + "=true"})
	if err != nil {
		return fmt.Errorf("listing VM requests: %w", err)
	}
	active := make(map[string]*corev1.Pod, len(reqs.Items))
	for i := range reqs.Items {
		active[requestKey(&reqs.Items[i])] = &reqs.Items[i]
	}

	inventories := make(map[string]*ClusterInventory, len(p.clusters))
	for nova, path := range p.clusters {
		inv, err := readCluster(ctx, p.vc, path)
		if err != nil {
			return err
		}
		inventories[nova] = inv
	}

	// VMs this placer created, by request key.
	existing := map[string]bool{}
	for nova, inv := range inventories {
		for i := range inv.VMs {
			vm := &inv.VMs[i]
			key, ok := strings.CutPrefix(vm.Annotation, managedVMAnnotationPrefix)
			if !ok {
				continue
			}
			existing[key] = true
			switch {
			case active[key] == nil:
				p.destroy(ctx, *vm, nova)
				delete(p.placed, key)
			case !vm.PoweredOn:
				// create failed after CreateVM (power-on error, or the placer stopped), or the VM was powered
				// off outside the placer: a request's VM should run, so retry the power-on every round.
				p.powerOn(ctx, vm, key)
			}
		}
	}

	// Place requests without hostname pod affinity first, so that VMs placed in this round can satisfy the
	// affinity of the rest; a request whose affinity is still unsatisfied is retried in a later round.
	pending := make([]*corev1.Pod, 0, len(reqs.Items))
	for i := range reqs.Items {
		pending = append(pending, &reqs.Items[i])
	}
	slices.SortStableFunc(pending, func(a, b *corev1.Pod) int {
		return cmp.Compare(len(hostnameAffinityTerms(a)), len(hostnameAffinityTerms(b)))
	})
	for _, req := range pending {
		key := requestKey(req)
		if existing[key] || p.placed[key] || req.DeletionTimestamp != nil {
			continue
		}
		target := req.Labels[novaTargetClusterLabel]
		if target == "" {
			continue // Nova has not decided yet (or nothing fits)
		}
		inv, ok := inventories[target]
		if !ok {
			log.Printf("place: %s: Nova picked cluster %s, which has no --map entry", key, target)
			continue
		}
		if p.requireDelegated {
			delegated, err := p.scheduleDelegated(ctx, req, target)
			if err != nil || !delegated {
				continue
			}
		}
		if err := p.create(ctx, req, target, inv, active); err != nil {
			log.Printf("place: %s: %v", key, err)
			continue
		}
		p.placed[key] = true
	}
	return nil
}

func requestKey(req *corev1.Pod) string { return req.Namespace + "/" + req.Name }

func requestVMName(req *corev1.Pod) string {
	if n := req.Annotations[AnnotationRequestVMName]; n != "" {
		return n
	}
	return req.Namespace + "-" + req.Name
}

// scheduleDelegated reports whether the nova-agent of cluster has marked the request's Schedule as
// delegated. Schedules are ConfigMaps in the per-cluster namespace on the control plane; see
// clusterNamespace and scheduleName in pkg/nova/schedule.go.
func (p *placer) scheduleDelegated(ctx context.Context, req *corev1.Pod, cluster string) (bool, error) {
	name := novaScheduleName("pod", req.Namespace, req.Name)
	cm, err := p.nova.CoreV1().ConfigMaps(novaClusterNamespace(cluster)).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return cm.Data["status"] == novaScheduleDelegated, nil
}

// novaClusterNamespace mirrors clusterNamespace() in pkg/nova/schedule.go.
func novaClusterNamespace(cluster string) string {
	return "elotl-cluster-" + novaHash(cluster)
}

// novaScheduleName mirrors scheduleName() in pkg/nova/schedule.go: "<kind>-<namespace>-<name>", or
// "<kind>-<hash>" when that is not a valid DNS subdomain (too long, for example).
func novaScheduleName(kind, namespace, name string) string {
	preferred := strings.ToLower(kind + "-" + namespace + "-" + name)
	if namespace == "" {
		preferred = strings.ToLower(kind + "-" + name)
	}
	if errs := apivalidation.NameIsDNSSubdomain(preferred, false); len(errs) > 0 {
		preferred = strings.ToLower(kind + "-" + novaHash(preferred))
		if len(preferred) > validation.DNS1123SubdomainMaxLength {
			preferred = preferred[:validation.DNS1123SubdomainMaxLength]
		}
	}
	return preferred
}

// novaHash mirrors ComputeHashFromString() in pkg/kubernetes/hash.go.
func novaHash(s string) string {
	h := fnv.New128a()
	_, _ = h.Write([]byte(s))
	return hex.EncodeToString(h.Sum(nil))
}

// create creates and powers on the VM for req in novaCluster's DRS cluster. requests maps request keys to the
// active VM requests, for pod affinity and anti-affinity with the VMs already placed (see affinityMatcher and
// antiAffinityMatcher).
func (p *placer) create(
	ctx context.Context, req *corev1.Pod, novaCluster string, inv *ClusterInventory, requests map[string]*corev1.Pod,
) error {
	path := p.clusters[novaCluster]
	cpus, memMB := vmSizeFromPod(&req.Spec)
	vgpus := vGPUsFromPod(&req.Spec)
	vmName := requestVMName(req)
	profile := req.Annotations[AnnotationVGPUProfile]
	if profile == "" {
		profile = p.vgpuProfile
	}
	if vgpus > 0 && profile == "" {
		return fmt.Errorf("request asks for %d vGPU(s) but has no %s annotation and --vgpu-profile is unset",
			vgpus, AnnotationVGPUProfile)
	}

	cluster, err := findCluster(ctx, p.vc, path)
	if err != nil {
		return err
	}
	pool, err := cluster.ResourcePool(ctx)
	if err != nil {
		return err
	}
	datastores, err := cluster.Datastores(ctx)
	if err != nil || len(datastores) == 0 {
		return fmt.Errorf("no datastore in %s: %v", path, err)
	}
	dsName, err := datastores[0].ObjectName(ctx)
	if err != nil {
		return err
	}
	dc, err := find.NewFinder(p.vc, true).DatacenterOrDefault(ctx, datacenterOf(path))
	if err != nil {
		return err
	}
	folders, err := dc.Folders(ctx)
	if err != nil {
		return err
	}

	var host *object.HostSystem
	hostDesc := "DRS"
	if p.hostSelection == "most-free" {
		matches, apart := hostMatcher(req, inv.Name), antiAffinityMatcher(req, inv, requests)
		together := affinityMatcher(req, inv, requests)
		h, ok := mostFreeHost(inv, p.capacity, cpus, memMB, vgpus, func(h Host) bool { return matches(h) && apart(h) && together(h) })
		if !ok {
			return fmt.Errorf("no eligible host in %s has room for %d vCPU / %d MiB / %d vGPU and satisfies the "+
				"request's pod affinity and anti-affinity (Nova's view was stale, or a VM it must join is not placed yet?)",
				path, cpus, memMB, vgpus)
		}
		host = object.NewHostSystem(p.vc, h.Ref)
		hostDesc = h.Name
	}

	spec := types.VirtualMachineConfigSpec{
		Name:       vmName,
		NumCPUs:    cpus,
		MemoryMB:   memMB,
		GuestId:    string(types.VirtualMachineGuestOsIdentifierOtherGuest64),
		Annotation: managedVMAnnotationPrefix + requestKey(req),
		Files:      &types.VirtualMachineFileInfo{VmPathName: "[" + dsName + "]"},
	}
	gpuDesc := ""
	if vgpus > 0 {
		// vSphere requires a vGPU VM's memory to be fully reserved.
		spec.MemoryReservationLockedToMax = types.NewBool(true)
		for range vgpus {
			spec.DeviceChange = append(spec.DeviceChange, vGPUDevice(profile))
		}
		gpuDesc = fmt.Sprintf(", %d x vGPU %s", vgpus, profile)
	}
	log.Printf("place: %s -> Nova cluster %s -> creating VM %q (%d vCPU, %d MiB%s) in %s on host %s",
		requestKey(req), novaCluster, vmName, cpus, memMB, gpuDesc, path, hostDesc)
	task, err := folders.VmFolder.CreateVM(ctx, spec, pool, host)
	if err != nil {
		return err
	}
	info, err := task.WaitForResult(ctx)
	if err != nil {
		return fmt.Errorf("creating VM: %w", err)
	}
	vm := object.NewVirtualMachine(p.vc, info.Result.(types.ManagedObjectReference))
	task, err = vm.PowerOn(ctx)
	if err != nil {
		return err
	}
	if err := task.Wait(ctx); err != nil {
		return err
	}
	// Count the new VM in this round's inventory so the next request placed in the same round sees it.
	if host != nil {
		inv.VMs = append(inv.VMs, VM{Name: vmName, HostName: hostDesc, CPUs: cpus, MemoryMB: int32(memMB), VGPUs: vgpus,
			PoweredOn: true, Annotation: spec.Annotation})
	}
	return nil
}

// powerOn powers on the existing VM for request key and, on success, counts it as powered on in this round's
// inventory.
func (p *placer) powerOn(ctx context.Context, vm *VM, key string) {
	log.Printf("place: %s: VM %q is powered off; powering it on", key, vm.Name)
	task, err := object.NewVirtualMachine(p.vc, vm.Ref).PowerOn(ctx)
	if err == nil {
		err = task.Wait(ctx)
	}
	if err != nil {
		log.Printf("place: %s: powering on VM %q: %v", key, vm.Name, err)
		return
	}
	vm.PoweredOn = true
}

func (p *placer) destroy(ctx context.Context, vm VM, novaCluster string) {
	log.Printf("place: request for VM %q (cluster %s) is gone; destroying VM", vm.Name, novaCluster)
	o := object.NewVirtualMachine(p.vc, vm.Ref)
	if vm.PoweredOn {
		if task, err := o.PowerOff(ctx); err == nil {
			_ = task.Wait(ctx)
		}
	}
	task, err := o.Destroy(ctx)
	if err == nil {
		err = task.Wait(ctx)
	}
	if err != nil {
		log.Printf("place: destroying VM %q: %v", vm.Name, err)
	}
}

// hostMatcher reports whether a host's shadow Node satisfies the request's nodeSelector and required node
// affinity, the host constraints Nova checked when it picked the cluster. Preferred terms are ignored, as in Nova.
func hostMatcher(req *corev1.Pod, clusterName string) func(Host) bool {
	required := nodeaffinity.GetRequiredNodeAffinity(req)
	return func(h Host) bool {
		ok, err := required.Match(hostNode(h, clusterName, CapacityModel{}))
		return err == nil && ok
	}
}

// mostFreeHost picks, among schedulable hosts that eligible accepts, the one with the most free memory that can
// fit the VM. It counts the same way as the shadow Nodes and placeholder Pods sync gives Nova: host allocatable
// from cm (see hostAllocatable), powered-on VMs at their configured size (one cpu per vCPU), and vGPUs against
// the host's customVGPUsField attribute. A nil eligible accepts every host.
func mostFreeHost(
	inv *ClusterInventory, cm CapacityModel, cpus int32, memMB, vgpus int64, eligible func(Host) bool,
) (Host, bool) {
	const mib = 1024 * 1024
	usedMilliCPU := map[string]int64{}
	usedMem := map[string]int64{}
	usedGPU := map[string]int64{}
	for _, vm := range inv.VMs {
		if vm.PoweredOn {
			usedMilliCPU[vm.HostName] += int64(vm.CPUs) * 1000
			usedMem[vm.HostName] += int64(vm.MemoryMB) * mib
			usedGPU[vm.HostName] += vm.VGPUs
		}
	}
	var best Host
	bestFree := int64(-1)
	for _, h := range inv.Hosts {
		if h.InMaintenance || !h.Connected || (eligible != nil && !eligible(h)) {
			continue
		}
		alloc := hostAllocatable(h, cm)
		freeMilliCPU := alloc.Cpu().MilliValue() - usedMilliCPU[h.Name]
		freeMem := alloc.Memory().Value() - usedMem[h.Name]
		freeGPU := h.VGPUs - usedGPU[h.Name]
		if freeMilliCPU >= int64(cpus)*1000 && freeMem >= memMB*mib && freeGPU >= vgpus && freeMem > bestFree {
			best, bestFree = h, freeMem
		}
	}
	return best, bestFree >= 0
}

// datacenterOf returns the datacenter part of an inventory path like /DC0/host/DC0_C0.
func datacenterOf(path string) string {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) > 0 && parts[0] != "" {
		return parts[0]
	}
	return ""
}
