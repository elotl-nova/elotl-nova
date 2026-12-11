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
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/vmware/govmomi"
	"github.com/vmware/govmomi/find"
	"github.com/vmware/govmomi/object"
	"github.com/vmware/govmomi/property"
	"github.com/vmware/govmomi/vim25"
	"github.com/vmware/govmomi/vim25/mo"
	"github.com/vmware/govmomi/vim25/types"
)

// customLabelPrefix marks vCenter custom attributes (on hosts) that the sync adapter copies onto the
// shadow Node as labels: attribute "nova.label.gpu" with value "a100" becomes label "vmware.elotl.co/gpu=a100".
const customLabelPrefix = "nova.label."

// customVGPUsField is the vCenter custom attribute (on hosts) holding the number of vGPUs the host can run,
// which the sync adapter reports as the shadow Node's nvidia.com/gpu allocatable. With full-GPU profiles or
// passthrough that is the number of physical GPUs; with a fractional profile it is GPUs x vGPUs per GPU.
const customVGPUsField = "nova.vgpus"

// managedVMAnnotationPrefix is written into the vCenter "notes" (config.annotation) of every VM the placer
// creates, so it can find and clean up its own VMs: "nova-request=<namespace>/<name>".
const managedVMAnnotationPrefix = "nova-request="

// Host is the subset of an ESXi host that the adapter maps onto a Node.
type Host struct {
	Name          string
	Ref           types.ManagedObjectReference
	Cores         int32
	MemoryBytes   int64
	InMaintenance bool
	Connected     bool
	// CustomLabels are the host's custom attributes that start with customLabelPrefix, with the prefix removed.
	CustomLabels map[string]string
	// VGPUs is the host's customVGPUsField attribute (0 if unset or not a number).
	VGPUs int64
}

// VM is the subset of a virtual machine that the adapter maps onto a placeholder Pod.
type VM struct {
	Name       string
	Ref        types.ManagedObjectReference
	HostName   string
	CPUs       int32
	MemoryMB   int32
	VGPUs      int64 // vGPU devices (PCI passthrough with vmiop backing)
	PoweredOn  bool
	Annotation string
}

// ClusterInventory is a point-in-time view of one DRS cluster.
type ClusterInventory struct {
	Name  string
	Hosts []Host
	VMs   []VM
}

func connect(ctx context.Context, rawURL string) (*govmomi.Client, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("parsing vCenter URL: %w", err)
	}
	// Prototype: accept self-signed certificates (vcsim, lab vCenters).
	return govmomi.NewClient(ctx, u, true)
}

func findCluster(ctx context.Context, c *vim25.Client, path string) (*object.ClusterComputeResource, error) {
	finder := find.NewFinder(c, true)
	cluster, err := finder.ClusterComputeResource(ctx, path)
	if err != nil {
		return nil, fmt.Errorf("finding DRS cluster %q: %w", path, err)
	}
	return cluster, nil
}

// readCluster returns the hosts of the DRS cluster at path and every VM registered on those hosts.
func readCluster(ctx context.Context, c *vim25.Client, path string) (*ClusterInventory, error) {
	cluster, err := findCluster(ctx, c, path)
	if err != nil {
		return nil, err
	}
	pc := property.DefaultCollector(c)

	var ccr mo.ClusterComputeResource
	if err := pc.RetrieveOne(ctx, cluster.Reference(), []string{"name", "host"}, &ccr); err != nil {
		return nil, fmt.Errorf("reading cluster %q: %w", path, err)
	}
	inv := &ClusterInventory{Name: ccr.Name}
	if len(ccr.Host) == 0 {
		return inv, nil
	}

	fieldNames, err := customFieldNames(ctx, c)
	if err != nil {
		return nil, err
	}

	var hosts []mo.HostSystem
	hostProps := []string{"name", "summary.hardware", "runtime", "customValue", "vm"}
	if err := pc.Retrieve(ctx, ccr.Host, hostProps, &hosts); err != nil {
		return nil, fmt.Errorf("reading hosts of %q: %w", path, err)
	}

	hostNames := make(map[types.ManagedObjectReference]string, len(hosts))
	var vmRefs []types.ManagedObjectReference
	for i := range hosts {
		h := &hosts[i]
		hostNames[h.Self] = h.Name
		vmRefs = append(vmRefs, h.Vm...)
		inv.Hosts = append(inv.Hosts, hostFromMO(h, fieldNames))
	}

	if len(vmRefs) == 0 {
		return inv, nil
	}
	var vms []mo.VirtualMachine
	vmProps := []string{"name", "config.hardware", "config.annotation", "config.template", "runtime.powerState", "runtime.host"}
	if err := pc.Retrieve(ctx, vmRefs, vmProps, &vms); err != nil {
		return nil, fmt.Errorf("reading VMs of %q: %w", path, err)
	}
	for i := range vms {
		if vm, ok := vmFromMO(&vms[i], hostNames); ok {
			inv.VMs = append(inv.VMs, vm)
		}
	}
	return inv, nil
}

func customFieldNames(ctx context.Context, c *vim25.Client) (map[int32]string, error) {
	m, err := object.GetCustomFieldsManager(c)
	if err != nil {
		// Not every endpoint (e.g. a standalone ESXi host) has custom fields.
		return map[int32]string{}, nil
	}
	defs, err := m.Field(ctx)
	if err != nil {
		return nil, fmt.Errorf("reading custom field definitions: %w", err)
	}
	names := make(map[int32]string, len(defs))
	for _, d := range defs {
		names[d.Key] = d.Name
	}
	return names, nil
}

func hostFromMO(h *mo.HostSystem, fieldNames map[int32]string) Host {
	host := Host{
		Name:          h.Name,
		Ref:           h.Self,
		InMaintenance: h.Runtime.InMaintenanceMode,
		Connected:     h.Runtime.ConnectionState == types.HostSystemConnectionStateConnected,
		CustomLabels:  map[string]string{},
	}
	if hw := h.Summary.Hardware; hw != nil {
		host.Cores = int32(hw.NumCpuCores)
		host.MemoryBytes = hw.MemorySize
	}
	for _, cv := range h.CustomValue {
		sv, ok := cv.(*types.CustomFieldStringValue)
		if !ok {
			continue
		}
		name := fieldNames[sv.Key]
		if name == customVGPUsField {
			if n, err := strconv.ParseInt(strings.TrimSpace(sv.Value), 10, 64); err == nil && n > 0 {
				host.VGPUs = n
			}
			continue
		}
		if key, found := strings.CutPrefix(name, customLabelPrefix); found && key != "" {
			host.CustomLabels[key] = sv.Value
		}
	}
	return host
}

func vmFromMO(vm *mo.VirtualMachine, hostNames map[types.ManagedObjectReference]string) (VM, bool) {
	if vm.Config == nil || vm.Config.Template {
		return VM{}, false
	}
	out := VM{
		Name:       vm.Name,
		Ref:        vm.Self,
		CPUs:       vm.Config.Hardware.NumCPU,
		MemoryMB:   vm.Config.Hardware.MemoryMB,
		VGPUs:      countVGPUs(vm.Config.Hardware.Device),
		PoweredOn:  vm.Runtime.PowerState == types.VirtualMachinePowerStatePoweredOn,
		Annotation: vm.Config.Annotation,
	}
	if vm.Runtime.Host != nil {
		out.HostName = hostNames[*vm.Runtime.Host]
	}
	return out, true
}

// countVGPUs counts a VM's NVIDIA vGPU devices: PCI passthrough devices backed by a vGPU (vmiop) profile.
func countVGPUs(devices []types.BaseVirtualDevice) int64 {
	var n int64
	for _, d := range devices {
		if pt, ok := d.(*types.VirtualPCIPassthrough); ok {
			if _, ok := pt.Backing.(*types.VirtualPCIPassthroughVmiopBackingInfo); ok {
				n++
			}
		}
	}
	return n
}

// vGPUDevice is a new vGPU device with the given profile (e.g. "grid_a100-40c"), to add to a VM config spec.
func vGPUDevice(profile string) types.BaseVirtualDeviceConfigSpec {
	return &types.VirtualDeviceConfigSpec{
		Operation: types.VirtualDeviceConfigSpecOperationAdd,
		Device: &types.VirtualPCIPassthrough{
			VirtualDevice: types.VirtualDevice{
				Backing: &types.VirtualPCIPassthroughVmiopBackingInfo{Vgpu: profile},
			},
		},
	}
}
