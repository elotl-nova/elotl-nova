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
	"context"
	"strings"
	"testing"

	"github.com/vmware/govmomi/find"
	"github.com/vmware/govmomi/object"
	"github.com/vmware/govmomi/simulator"
	"github.com/vmware/govmomi/vim25"
	"github.com/vmware/govmomi/vim25/types"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/kubernetes/fake"
)

func TestDNSName(t *testing.T) {
	for in, want := range map[string]string{
		"DC0_C0_H0":         "dc0-c0-h0",
		"esx01.Example.com": "esx01.example.com",
		"web server #3":     "web-server-3",
		"__":                "x",
	} {
		if got := dnsName(in); got != want {
			t.Errorf("dnsName(%q) = %q, want %q", in, got, want)
		}
	}
	if a, b := placeholderPodName("a_b"), placeholderPodName("a-b"); a == b {
		t.Errorf("placeholder names collide: %s", a)
	}
	long := placeholderPodName(string(make([]byte, 400)) + "vm")
	if errs := validation.IsDNS1123Subdomain(long); len(errs) > 0 {
		t.Errorf("long name invalid: %v", errs)
	}
}

func TestHostNode(t *testing.T) {
	h := Host{Name: "DC0_C1_H0", Cores: 16, MemoryBytes: 64 << 30, Connected: true,
		CustomLabels: map[string]string{"gpu": "a100", "bad key!": "x"}, VGPUs: 4}
	n := hostNode(h, "DC0_C1", CapacityModel{VCPUsPerCore: 4, HostMemoryReservePercent: 25})

	if n.Name != "dc0-c1-h0" || n.Labels[LabelDRSCluster] != "dc0-c1" || n.Labels[labelPrefix+"gpu"] != "a100" {
		t.Errorf("unexpected node metadata: %s %v", n.Name, n.Labels)
	}
	if _, ok := n.Labels[labelPrefix+"bad key!"]; ok {
		t.Error("invalid custom label key copied onto node")
	}
	if got := n.Status.Allocatable[corev1.ResourceCPU]; got.Cmp(resource.MustParse("64")) != 0 {
		t.Errorf("cpu allocatable = %s, want 64", got.String())
	}
	if got := n.Status.Allocatable[corev1.ResourceMemory]; got.Cmp(resource.MustParse("48Gi")) != 0 {
		t.Errorf("memory allocatable = %s, want 48Gi", got.String())
	}
	if got := n.Status.Allocatable[ResourceVGPU]; got.Value() != 4 {
		t.Errorf("vGPU allocatable = %s, want 4", got.String())
	}
	if n.Spec.Unschedulable {
		t.Error("connected host should be schedulable")
	}
	h.VGPUs = 0
	if _, ok := hostNode(h, "DC0_C1", CapacityModel{VCPUsPerCore: 1}).Status.Allocatable[ResourceVGPU]; ok {
		t.Error("host without vGPUs should not advertise " + string(ResourceVGPU))
	}
	h.InMaintenance = true
	if !hostNode(h, "DC0_C1", CapacityModel{VCPUsPerCore: 1}).Spec.Unschedulable {
		t.Error("host in maintenance mode should be cordoned")
	}
}

func TestVMPodAndSize(t *testing.T) {
	p := vmPod(VM{Name: "web-1", HostName: "DC0_C0_H1", CPUs: 6, MemoryMB: 24 * 1024}, "vmware-vms")
	if p.Spec.NodeName != "dc0-c0-h1" {
		t.Errorf("nodeName = %s", p.Spec.NodeName)
	}
	cpus, mem := vmSizeFromPod(&p.Spec)
	if cpus != 6 || mem != 24*1024 || vGPUsFromPod(&p.Spec) != 0 {
		t.Errorf("round trip size = %d vCPU %d MiB %d vGPU", cpus, mem, vGPUsFromPod(&p.Spec))
	}
	if _, ok := p.Spec.Containers[0].Resources.Requests[ResourceVGPU]; ok {
		t.Error("VM without vGPUs should not request " + string(ResourceVGPU))
	}
	vm := VM{Name: "ml-1", HostName: "DC0_C0_H1", CPUs: 6, MemoryMB: 24 * 1024, VGPUs: 2}
	gp := vmPod(vm, "vmware-vms")
	if got := vGPUsFromPod(&gp.Spec); got != 2 {
		t.Errorf("vGPU round trip = %d, want 2", got)
	}
	if r, l := gp.Spec.Containers[0].Resources.Requests[ResourceVGPU], gp.Spec.Containers[0].Resources.Limits[ResourceVGPU]; r.Cmp(l) != 0 {
		t.Errorf("vGPU request %s != limit %s", r.String(), l.String())
	}
	if vmSpecHash(vm) == p.Annotations[AnnotationVMSpecHash] || vmSpecHash(vm) == vmSpecHash(VM{Name: "ml-1", HostName: "DC0_C0_H1", CPUs: 6, MemoryMB: 24 * 1024}) {
		t.Error("vGPU count should change the VM spec hash")
	}
	fractional := &corev1.PodSpec{Containers: []corev1.Container{{Resources: corev1.ResourceRequirements{
		Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1500m"), corev1.ResourceMemory: resource.MustParse("1G")},
	}}}}
	if cpus, mem := vmSizeFromPod(fractional); cpus != 2 || mem != 954 {
		t.Errorf("fractional size = %d vCPU %d MiB, want 2 / 954", cpus, mem)
	}
}

// oneToOne is sync's default capacity model.
var oneToOne = CapacityModel{VCPUsPerCore: 1}

func TestReadClusterAndMostFreeHost(t *testing.T) {
	m := simulator.VPX()
	m.Cluster, m.ClusterHost, m.Host, m.Machine = 1, 2, 0, 0
	simulator.Test(func(ctx context.Context, c *vim25.Client) {
		finder := find.NewFinder(c, true)
		dc, err := finder.DefaultDatacenter(ctx)
		if err != nil {
			t.Fatal(err)
		}
		folders, _ := dc.Folders(ctx)
		cluster, err := finder.ClusterComputeResource(ctx, "/DC0/host/DC0_C0")
		if err != nil {
			t.Fatal(err)
		}
		pool, _ := cluster.ResourcePool(ctx)
		hosts, _ := cluster.Hosts(ctx)
		if err := createPoweredOnVM(ctx, folders.VmFolder, pool, hosts[0], "busy", 1, 1024); err != nil {
			t.Fatal(err)
		}

		fields, _ := object.GetCustomFieldsManager(c)
		def, err := fields.Add(ctx, customLabelPrefix+"gpu", "HostSystem", nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := fields.Set(ctx, hosts[1].Reference(), def.Key, "a100"); err != nil {
			t.Fatal(err)
		}
		vgpuDef, err := fields.Add(ctx, customVGPUsField, "HostSystem", nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		for i, n := range []string{"2", "1"} {
			if err := fields.Set(ctx, hosts[i].Reference(), vgpuDef.Key, n); err != nil {
				t.Fatal(err)
			}
		}
		// A VM with one vGPU on hosts[0] uses one of its two.
		spec := types.VirtualMachineConfigSpec{
			Name: "ml", NumCPUs: 1, MemoryMB: 1024,
			GuestId:      string(types.VirtualMachineGuestOsIdentifierOtherGuest64),
			Files:        &types.VirtualMachineFileInfo{VmPathName: "[LocalDS_0]"},
			DeviceChange: []types.BaseVirtualDeviceConfigSpec{vGPUDevice("grid_a100-40c")},
		}
		task, err := folders.VmFolder.CreateVM(ctx, spec, pool, hosts[0])
		if err != nil {
			t.Fatal(err)
		}
		info, err := task.WaitForResult(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if task, err = object.NewVirtualMachine(c, info.Result.(types.ManagedObjectReference)).PowerOn(ctx); err == nil {
			err = task.Wait(ctx)
		}
		if err != nil {
			t.Fatal(err)
		}

		inv, err := readCluster(ctx, c, "/DC0/host/DC0_C0")
		if err != nil {
			t.Fatal(err)
		}
		if len(inv.Hosts) != 2 || len(inv.VMs) != 2 {
			t.Fatalf("got %d hosts, %d VMs", len(inv.Hosts), len(inv.VMs))
		}
		for _, vm := range inv.VMs {
			wantGPUs := map[string]int64{"busy": 0, "ml": 1}[vm.Name]
			if !vm.PoweredOn || vm.HostName != hosts[0].Name() || vm.CPUs != 1 || vm.MemoryMB != 1024 || vm.VGPUs != wantGPUs {
				t.Errorf("unexpected VM %+v", vm)
			}
		}
		for _, h := range inv.Hosts {
			want := map[string]int64{hosts[0].Name(): 2, hosts[1].Name(): 1}[h.Name]
			if h.VGPUs != want {
				t.Errorf("host %s vGPUs = %d, want %d", h.Name, h.VGPUs, want)
			}
		}
		labeled := 0
		for _, h := range inv.Hosts {
			if h.CustomLabels["gpu"] == "a100" {
				labeled++
				if h.Name != hosts[1].Name() {
					t.Errorf("label on wrong host %s", h.Name)
				}
			}
		}
		if labeled != 1 {
			t.Errorf("expected one labeled host, got %d", labeled)
		}

		best, ok := mostFreeHost(inv, oneToOne, 1, 64, 0, nil)
		if !ok || best.Name != hosts[1].Name() {
			t.Errorf("mostFreeHost = %s, %v; want the empty host %s", best.Name, ok, hosts[1].Name())
		}
		// Both hosts have one vGPU free; two fit on neither.
		if best, ok := mostFreeHost(inv, oneToOne, 1, 64, 1, nil); !ok || best.Name != hosts[1].Name() {
			t.Errorf("mostFreeHost(1 vGPU) = %s, %v; want %s", best.Name, ok, hosts[1].Name())
		}
		if best, ok := mostFreeHost(inv, oneToOne, 1, 64, 2, nil); ok {
			t.Errorf("mostFreeHost(2 vGPU) = %s; want none", best.Name)
		}

		// Host constraints. hosts[0] has no vCPU left, so ask for none: pinning to it by label picks it over the
		// emptier hosts[1]; the gpu=a100 nodeSelector plus an affinity term excluding hosts[1] by Node name leaves none.
		pin := hostMatcher(&corev1.Pod{Spec: corev1.PodSpec{Affinity: requiredAffinity(corev1.NodeSelectorTerm{
			MatchExpressions: []corev1.NodeSelectorRequirement{{
				Key: "kubernetes.io/hostname", Operator: corev1.NodeSelectorOpIn, Values: []string{hostNodeName(hosts[0].Name())},
			}},
		})}}, inv.Name)
		if best, ok := mostFreeHost(inv, oneToOne, 0, 64, 0, pin); !ok || best.Name != hosts[0].Name() {
			t.Errorf("mostFreeHost(pinned to %s) = %s, %v", hosts[0].Name(), best.Name, ok)
		}
		a100 := corev1.PodSpec{NodeSelector: map[string]string{labelPrefix + "gpu": "a100"}}
		if best, ok := mostFreeHost(inv, oneToOne, 1, 64, 0, hostMatcher(&corev1.Pod{Spec: a100}, inv.Name)); !ok || best.Name != hosts[1].Name() {
			t.Errorf("mostFreeHost(gpu=a100) = %s, %v; want %s", best.Name, ok, hosts[1].Name())
		}
		a100.Affinity = requiredAffinity(corev1.NodeSelectorTerm{
			MatchFields: []corev1.NodeSelectorRequirement{{
				Key: "metadata.name", Operator: corev1.NodeSelectorOpNotIn, Values: []string{hostNodeName(hosts[1].Name())},
			}},
		})
		if best, ok := mostFreeHost(inv, oneToOne, 0, 64, 0, hostMatcher(&corev1.Pod{Spec: a100}, inv.Name)); ok {
			t.Errorf("mostFreeHost(gpu=a100, not %s) = %s; want none", hosts[1].Name(), best.Name)
		}
	}, m)
}

func requiredAffinity(terms ...corev1.NodeSelectorTerm) *corev1.Affinity {
	return &corev1.Affinity{NodeAffinity: &corev1.NodeAffinity{
		RequiredDuringSchedulingIgnoredDuringExecution: &corev1.NodeSelector{NodeSelectorTerms: terms},
	}}
}

func TestAntiAffinityMatcher(t *testing.T) {
	// h0 has the most free memory even with VM a on it, so mostFreeHost picks it unless anti-affinity rules it out.
	inv := &ClusterInventory{
		Name: "C0",
		Hosts: []Host{
			{Name: "h0", Cores: 16, MemoryBytes: 128 << 30, Connected: true},
			{Name: "h1", Cores: 16, MemoryBytes: 64 << 30, Connected: true},
		},
		VMs: []VM{{Name: "a", HostName: "h0", CPUs: 2, MemoryMB: 1024, PoweredOn: true,
			Annotation: managedVMAnnotationPrefix + "vms/a"}},
	}
	apart := func(selector map[string]string, matchLabelKeys ...string) *corev1.Affinity {
		return &corev1.Affinity{PodAntiAffinity: &corev1.PodAntiAffinity{
			RequiredDuringSchedulingIgnoredDuringExecution: []corev1.PodAffinityTerm{{
				TopologyKey:    corev1.LabelHostname,
				LabelSelector:  &metav1.LabelSelector{MatchLabels: selector},
				MatchLabelKeys: matchLabelKeys,
			}},
		}}
	}
	pod := func(namespace, name string, labels map[string]string, affinity *corev1.Affinity) *corev1.Pod {
		return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name, Labels: labels},
			Spec: corev1.PodSpec{Affinity: affinity}}
	}
	db := map[string]string{"app": "db", "vm-group": "g1"}
	for _, tc := range []struct {
		name     string
		a, b     *corev1.Pod
		wantHost string
	}{
		{"no terms", pod("vms", "a", db, nil), pod("vms", "b", db, nil), "h0"},
		{"b repels a", pod("vms", "a", db, nil), pod("vms", "b", db, apart(map[string]string{"app": "db"})), "h1"},
		{"a repels b", pod("vms", "a", db, apart(map[string]string{"app": "db"})), pod("vms", "b", db, nil), "h1"},
		{"selector does not match", pod("vms", "a", db, nil), pod("vms", "b", db, apart(map[string]string{"app": "web"})), "h0"},
		{"other namespace", pod("vms", "a", db, nil), pod("other", "b", db, apart(map[string]string{"app": "db"})), "h0"},
		{"matchLabelKeys, same group", pod("vms", "a", db, nil),
			pod("vms", "b", db, apart(map[string]string{"app": "db"}, "vm-group")), "h1"},
		{"matchLabelKeys, other group", pod("vms", "a", db, nil),
			pod("vms", "b", map[string]string{"app": "db", "vm-group": "g2"}, apart(map[string]string{"app": "db"}, "vm-group")), "h0"},
	} {
		requests := map[string]*corev1.Pod{"vms/a": tc.a, requestKey(tc.b): tc.b}
		got, ok := mostFreeHost(inv, oneToOne, 2, 1024, 0, antiAffinityMatcher(tc.b, inv, requests))
		if !ok || got.Name != tc.wantHost {
			t.Errorf("%s: mostFreeHost = %s, %v; want %s", tc.name, got.Name, ok, tc.wantHost)
		}
	}

	// With h1 in maintenance, an anti-affine request has no host left.
	inv.Hosts[1].InMaintenance = true
	b := pod("vms", "b", db, apart(map[string]string{"app": "db"}))
	if got, ok := mostFreeHost(inv, oneToOne, 2, 1024, 0, antiAffinityMatcher(b, inv, map[string]*corev1.Pod{
		"vms/a": pod("vms", "a", db, nil), "vms/b": b,
	})); ok {
		t.Errorf("mostFreeHost = %s; want none", got.Name)
	}
}

func TestAffinityMatcher(t *testing.T) {
	// h0 has the most free memory, so mostFreeHost picks it unless affinity rules it out; VM a runs on h1.
	inv := &ClusterInventory{
		Name: "C0",
		Hosts: []Host{
			{Name: "h0", Cores: 16, MemoryBytes: 128 << 30, Connected: true},
			{Name: "h1", Cores: 16, MemoryBytes: 64 << 30, Connected: true},
		},
		VMs: []VM{{Name: "a", HostName: "h1", CPUs: 2, MemoryMB: 1024, PoweredOn: true,
			Annotation: managedVMAnnotationPrefix + "vms/a"}},
	}
	together := func(selectors ...map[string]string) *corev1.Affinity {
		affinity := &corev1.Affinity{PodAffinity: &corev1.PodAffinity{}}
		for _, selector := range selectors {
			affinity.PodAffinity.RequiredDuringSchedulingIgnoredDuringExecution = append(
				affinity.PodAffinity.RequiredDuringSchedulingIgnoredDuringExecution, corev1.PodAffinityTerm{
					TopologyKey:   corev1.LabelHostname,
					LabelSelector: &metav1.LabelSelector{MatchLabels: selector},
				})
		}
		return affinity
	}
	pod := func(namespace, name string, labels map[string]string, affinity *corev1.Affinity) *corev1.Pod {
		return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name, Labels: labels},
			Spec: corev1.PodSpec{Affinity: affinity}}
	}
	db := map[string]string{"app": "db", "vm-group": "g1"}
	web := map[string]string{"app": "web", "vm-group": "g1"}
	for _, tc := range []struct {
		name     string
		a, b     *corev1.Pod
		wantHost string // "" for no host
	}{
		{"no terms", pod("vms", "a", db, nil), pod("vms", "b", web, nil), "h0"},
		{"joins a", pod("vms", "a", db, nil), pod("vms", "b", web, together(map[string]string{"app": "db"})), "h1"},
		{"joins a, matching itself too", pod("vms", "a", db, nil),
			pod("vms", "b", db, together(map[string]string{"vm-group": "g1"})), "h1"},
		{"a's terms do not bind b", pod("vms", "a", db, together(map[string]string{"app": "db"})),
			pod("vms", "b", web, nil), "h0"},
		{"a must match all terms", pod("vms", "a", db, nil),
			pod("vms", "b", db, together(map[string]string{"app": "db"}, map[string]string{"tier": "x"})), ""},
		{"nothing matches, b matches itself", pod("vms", "a", web, nil),
			pod("vms", "b", db, together(map[string]string{"app": "db"})), "h0"},
		{"nothing matches, nor does b", pod("vms", "a", db, nil),
			pod("vms", "b", web, together(map[string]string{"app": "cache"})), ""},
		{"other namespace", pod("vms", "a", db, nil), pod("other", "b", web, together(map[string]string{"app": "db"})), ""},
	} {
		requests := map[string]*corev1.Pod{"vms/a": tc.a, requestKey(tc.b): tc.b}
		got, ok := mostFreeHost(inv, oneToOne, 2, 1024, 0, affinityMatcher(tc.b, inv, requests))
		if tc.wantHost == "" && ok {
			t.Errorf("%s: mostFreeHost = %s; want none", tc.name, got.Name)
		} else if tc.wantHost != "" && (!ok || got.Name != tc.wantHost) {
			t.Errorf("%s: mostFreeHost = %s, %v; want %s", tc.name, got.Name, ok, tc.wantHost)
		}
	}

	// A VM whose request is gone, or that is powered off, does not count.
	b := pod("vms", "b", web, together(map[string]string{"app": "db"}))
	if _, ok := mostFreeHost(inv, oneToOne, 2, 1024, 0, affinityMatcher(b, inv, map[string]*corev1.Pod{"vms/b": b})); ok {
		t.Error("mostFreeHost found a host for affinity to a VM without an active request")
	}
	inv.VMs[0].PoweredOn = false
	if _, ok := mostFreeHost(inv, oneToOne, 2, 1024, 0, affinityMatcher(b, inv, map[string]*corev1.Pod{
		"vms/a": pod("vms", "a", db, nil), "vms/b": b,
	})); ok {
		t.Error("mostFreeHost found a host for affinity to a powered-off VM")
	}

	// With h1 full, the request cannot join a there.
	inv.VMs[0].PoweredOn = true
	inv.VMs[0].CPUs = 16
	if got, ok := mostFreeHost(inv, oneToOne, 2, 1024, 0, affinityMatcher(b, inv, map[string]*corev1.Pod{
		"vms/a": pod("vms", "a", db, nil), "vms/b": b,
	})); ok {
		t.Errorf("mostFreeHost = %s; want none", got.Name)
	}
}

func TestNovaNames(t *testing.T) {
	// Expected values come from scheduleName and clusterNamespace in pkg/nova/schedule.go.
	for _, tc := range []struct{ name, want string }{
		{"DB", "pod-vm-requests-db"},
		{strings.Repeat("a", 250), "pod-c0e4579b3040d39aa4e86089d5705dc4"}, // too long: Nova hashes it
	} {
		if got := novaScheduleName("pod", "vm-requests", tc.name); got != tc.want {
			t.Errorf("novaScheduleName(%q) = %q, want %q", tc.name, got, tc.want)
		}
	}
	if got, want := novaClusterNamespace("kind-workload-1"), "elotl-cluster-5df9e41a19f056b29313fb60f10f1aad"; got != want {
		t.Errorf("novaClusterNamespace = %q, want %q", got, want)
	}
}

func TestMostFreeHostCapacityModel(t *testing.T) {
	// One 16-core, 64 GiB host already running 20 vCPU / 32 GiB of VMs.
	inv := &ClusterInventory{
		Hosts: []Host{{Name: "h0", Cores: 16, MemoryBytes: 64 << 30, Connected: true}},
		VMs:   []VM{{Name: "busy", HostName: "h0", CPUs: 20, MemoryMB: 32 << 10, PoweredOn: true}},
	}
	for _, tc := range []struct {
		name   string
		cm     CapacityModel
		cpus   int32
		memMB  int64
		wantOK bool
	}{
		{"1:1 is already overcommitted", oneToOne, 8, 1024, false},
		{"4:1 leaves 44 vCPU", CapacityModel{VCPUsPerCore: 4}, 8, 1024, true},
		{"no reserve leaves 32 GiB", CapacityModel{VCPUsPerCore: 4}, 1, 30 << 10, true},
		{"25% reserve leaves 16 GiB", CapacityModel{VCPUsPerCore: 4, HostMemoryReservePercent: 25}, 1, 30 << 10, false},
	} {
		if _, ok := mostFreeHost(inv, tc.cm, tc.cpus, tc.memMB, 0, nil); ok != tc.wantOK {
			t.Errorf("%s: mostFreeHost ok = %v, want %v", tc.name, ok, tc.wantOK)
		}
	}
}

func TestReconcilePowersOnStoppedRequestVM(t *testing.T) {
	m := simulator.VPX()
	m.Cluster, m.ClusterHost, m.Host, m.Machine = 1, 1, 0, 0
	err := m.Run(func(ctx context.Context, c *vim25.Client) error {
		dc, err := find.NewFinder(c, true).DefaultDatacenter(ctx)
		if err != nil {
			t.Fatal(err)
		}
		folders, _ := dc.Folders(ctx)
		cluster, err := find.NewFinder(c, true).ClusterComputeResource(ctx, "/DC0/host/DC0_C0")
		if err != nil {
			t.Fatal(err)
		}
		pool, _ := cluster.ResourcePool(ctx)
		// A VM the placer created whose power-on failed: it exists, but is powered off.
		task, err := folders.VmFolder.CreateVM(ctx, types.VirtualMachineConfigSpec{
			Name: "vms-db", NumCPUs: 1, MemoryMB: 64, Annotation: managedVMAnnotationPrefix + "vms/db",
			GuestId: string(types.VirtualMachineGuestOsIdentifierOtherGuest64),
			Files:   &types.VirtualMachineFileInfo{VmPathName: "[LocalDS_0]"},
		}, pool, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := task.WaitForResult(ctx); err != nil {
			t.Fatal(err)
		}

		p := &placer{
			nova: fake.NewSimpleClientset(&corev1.Pod{ObjectMeta: metav1.ObjectMeta{
				Namespace: "vms", Name: "db", Labels: map[string]string{LabelVMRequest: "true"},
			}}),
			clusters: map[string]string{"c1": "/DC0/host/DC0_C0"},
			vc:       c,
			placed:   map[string]bool{},
		}
		if err := p.reconcile(ctx); err != nil {
			t.Fatal(err)
		}
		inv, err := readCluster(ctx, c, "/DC0/host/DC0_C0")
		if err != nil {
			t.Fatal(err)
		}
		if len(inv.VMs) != 1 || !inv.VMs[0].PoweredOn {
			t.Errorf("VMs after reconcile = %+v; want vms-db powered on", inv.VMs)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
