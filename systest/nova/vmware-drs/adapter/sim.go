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
	"flag"
	"fmt"
	"log"
	"net/url"
	"strconv"
	"strings"

	"github.com/vmware/govmomi"
	"github.com/vmware/govmomi/find"
	"github.com/vmware/govmomi/object"
	"github.com/vmware/govmomi/simulator"
	"github.com/vmware/govmomi/vim25/types"
)

type stringList []string

func (l *stringList) String() string     { return strings.Join(*l, ",") }
func (l *stringList) Set(v string) error { *l = append(*l, v); return nil }

// runSim serves a vCenter simulator (govmomi vcsim) shaped for placement tests: one datacenter DC0 with DRS
// clusters DC0_C0, DC0_C1, ... of identical hosts DC0_C<i>_H<j>, pre-loaded with powered-on VMs.
func runSim(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("sim", flag.ExitOnError)
	listen := fs.String("listen", "127.0.0.1:8989", "address to serve the vCenter SDK on")
	clusters := fs.Int("clusters", 2, "number of DRS clusters")
	hostsPerCluster := fs.Int("hosts-per-cluster", 3, "ESXi hosts per cluster")
	hostCores := fs.Int("host-cores", 16, "CPU cores per host")
	hostMemGiB := fs.Int("host-memory-gib", 64, "memory per host (GiB)")
	vmsPerHost := fs.String("vms-per-host", "2", "pre-existing powered-on VMs per host; comma list per cluster, last value repeats")
	vmCPUs := fs.Int("vm-cpus", 4, "vCPUs of each pre-existing VM")
	vmMemGiB := fs.Int("vm-memory-gib", 16, "memory of each pre-existing VM (GiB)")
	var hostLabels, hostVGPUs, maintenance stringList
	fs.Var(&hostLabels, "host-label", `"<host>:<key>=<value>": set custom attribute nova.label.<key> on a host; repeatable`)
	fs.Var(&hostVGPUs, "host-vgpus", `"<host>=<n>": set custom attribute `+customVGPUsField+` (vGPUs the host can run); repeatable`)
	fs.Var(&maintenance, "maintenance", "host to put into maintenance mode; repeatable")
	if err := fs.Parse(args); err != nil {
		return err
	}
	perCluster, err := parseIntList(*vmsPerHost)
	if err != nil {
		return fmt.Errorf("--vms-per-host: %w", err)
	}

	m := simulator.VPX()
	m.Datacenter = 1
	m.Cluster = *clusters
	m.ClusterHost = *hostsPerCluster
	m.Host = 0    // no standalone hosts
	m.Machine = 0 // VMs are created below, sized and counted per cluster
	if err := m.Create(); err != nil {
		return err
	}
	defer m.Remove()

	memBytes := int64(*hostMemGiB) << 30
	for _, e := range m.Service.Context.Map.All("HostSystem") {
		h := e.(*simulator.HostSystem)
		h.Summary.Hardware.NumCpuCores = int16(*hostCores)
		h.Summary.Hardware.NumCpuThreads = int16(*hostCores)
		h.Summary.Hardware.MemorySize = memBytes
		if h.Hardware != nil {
			h.Hardware.MemorySize = memBytes
			h.Hardware.CpuInfo.NumCpuCores = int16(*hostCores)
			h.Hardware.CpuInfo.NumCpuThreads = int16(*hostCores)
		}
	}

	m.Service.Listen = &url.URL{Host: *listen}
	s := m.Service.NewServer()
	defer s.Close()

	c, err := govmomi.NewClient(ctx, s.URL, true)
	if err != nil {
		return err
	}
	finder := find.NewFinder(c.Client, true)
	dc, err := finder.DefaultDatacenter(ctx)
	if err != nil {
		return err
	}
	finder.SetDatacenter(dc)
	folders, err := dc.Folders(ctx)
	if err != nil {
		return err
	}

	for ci := 0; ci < *clusters; ci++ {
		n := perCluster[min(ci, len(perCluster)-1)]
		clusterName := fmt.Sprintf("DC0_C%d", ci)
		cluster, err := finder.ClusterComputeResource(ctx, clusterName)
		if err != nil {
			return err
		}
		pool, err := cluster.ResourcePool(ctx)
		if err != nil {
			return err
		}
		hosts, err := cluster.Hosts(ctx)
		if err != nil {
			return err
		}
		for _, host := range hosts {
			for v := 0; v < n; v++ {
				name := fmt.Sprintf("%s_VM%d", host.Name(), v)
				if err := createPoweredOnVM(ctx, folders.VmFolder, pool, host, name, int32(*vmCPUs), int64(*vmMemGiB)*1024); err != nil {
					return fmt.Errorf("creating %s: %w", name, err)
				}
			}
		}
	}

	attrs, err := hostAttributes(hostLabels, hostVGPUs)
	if err != nil {
		return err
	}
	if err := setHostAttributes(ctx, c, finder, attrs); err != nil {
		return err
	}
	for _, name := range maintenance {
		host, err := finder.HostSystem(ctx, name)
		if err != nil {
			return err
		}
		task, err := host.EnterMaintenanceMode(ctx, 0, false, nil)
		if err == nil {
			err = task.Wait(ctx)
		}
		if err != nil {
			return fmt.Errorf("maintenance mode for %s: %w", name, err)
		}
	}

	_ = c.Logout(ctx)
	log.Printf("sim: %d cluster(s) x %d host(s) of %d cores / %d GiB, VMs per host %v, serving %s",
		*clusters, *hostsPerCluster, *hostCores, *hostMemGiB, perCluster, s.URL)
	fmt.Println(s.URL.String())
	<-ctx.Done()
	return nil
}

func createPoweredOnVM(ctx context.Context, folder *object.Folder, pool *object.ResourcePool, host *object.HostSystem,
	name string, cpus int32, memMB int64) error {
	spec := types.VirtualMachineConfigSpec{
		Name:     name,
		NumCPUs:  cpus,
		MemoryMB: memMB,
		GuestId:  string(types.VirtualMachineGuestOsIdentifierOtherGuest64),
		Files:    &types.VirtualMachineFileInfo{VmPathName: "[LocalDS_0]"},
	}
	task, err := folder.CreateVM(ctx, spec, pool, host)
	if err != nil {
		return err
	}
	info, err := task.WaitForResult(ctx)
	if err != nil {
		return err
	}
	vm := object.NewVirtualMachine(folder.Client(), info.Result.(types.ManagedObjectReference))
	task, err = vm.PowerOn(ctx)
	if err != nil {
		return err
	}
	return task.Wait(ctx)
}

// hostAttribute is a custom attribute value to set on a host.
type hostAttribute struct{ host, field, value string }

// hostAttributes parses --host-label ("<host>:<key>=<value>") and --host-vgpus ("<host>=<n>") flags.
func hostAttributes(labels, vgpus []string) ([]hostAttribute, error) {
	attrs := make([]hostAttribute, 0, len(labels)+len(vgpus))
	for _, spec := range labels {
		hostName, kv, ok := strings.Cut(spec, ":")
		k, v, ok2 := strings.Cut(kv, "=")
		if !ok || !ok2 {
			return nil, fmt.Errorf("--host-label %q: want <host>:<key>=<value>", spec)
		}
		attrs = append(attrs, hostAttribute{hostName, customLabelPrefix + k, v})
	}
	for _, spec := range vgpus {
		hostName, v, ok := strings.Cut(spec, "=")
		if n, err := strconv.Atoi(v); !ok || err != nil || n < 0 {
			return nil, fmt.Errorf("--host-vgpus %q: want <host>=<count>", spec)
		}
		attrs = append(attrs, hostAttribute{hostName, customVGPUsField, v})
	}
	return attrs, nil
}

func setHostAttributes(ctx context.Context, c *govmomi.Client, finder *find.Finder, attrs []hostAttribute) error {
	if len(attrs) == 0 {
		return nil
	}
	fields, err := object.GetCustomFieldsManager(c.Client)
	if err != nil {
		return err
	}
	keys := map[string]int32{}
	for _, a := range attrs {
		field, hostName, v := a.field, a.host, a.value
		key, found := keys[field]
		if !found {
			def, err := fields.Add(ctx, field, "HostSystem", nil, nil)
			if err != nil {
				return err
			}
			key = def.Key
			keys[field] = key
		}
		host, err := finder.HostSystem(ctx, hostName)
		if err != nil {
			return err
		}
		if err := fields.Set(ctx, host.Reference(), key, v); err != nil {
			return err
		}
	}
	return nil
}

func parseIntList(s string) ([]int, error) {
	var out []int
	for _, f := range strings.Split(s, ",") {
		n, err := strconv.Atoi(strings.TrimSpace(f))
		if err != nil || n < 0 {
			return nil, fmt.Errorf("bad count %q", f)
		}
		out = append(out, n)
	}
	return out, nil
}
