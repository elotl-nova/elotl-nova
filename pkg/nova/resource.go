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

package nova

import (
	"context"
	"iter"
	"slices"

	elotlk8s "github.com/elotl-nova/elotl-nova/pkg/kubernetes"
	corev1 "k8s.io/api/core/v1"
	resourcev1 "k8s.io/api/resource/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/kubernetes"
	"k8s.io/klog/v2"
	"k8s.io/utils/ptr"
)

const (
	NvidiaDRAGPUDriver      = "gpu.nvidia.com"
	NvidiaDRAGPUDeviceClass = "gpu.nvidia.com"
	NvidiaDRAGPUDeviceType  = "gpu"
	NvidiaDRAMIGDeviceClass = "mig.nvidia.com"
	NvidiaDRAMIGDeviceType  = "mig"

	// Device classes NVIDIA's DRA driver uses for ComputeDomain IMEX channels and daemons. Nova does not
	// model their capacity; placement for ComputeDomain workloads is instead driven by the workload's
	// nvidia.com/gpu.clique pod affinity (see podRequestRequiresGPUClique) and its GPU requests.
	NvidiaDRAComputeDomainChannelDeviceClass = "compute-domain-default-channel.nvidia.com"
	NvidiaDRAComputeDomainDaemonDeviceClass  = "compute-domain-daemon.nvidia.com"
)

func getDRAResourceDeviceClass(device resourcev1.Device) string {
	if attr, exists := device.Attributes["type"]; exists && attr.StringValue != nil {
		if *attr.StringValue == NvidiaDRAGPUDeviceType {
			return NvidiaDRAGPUDeviceClass
		}
		if *attr.StringValue == NvidiaDRAMIGDeviceType {
			return NvidiaDRAMIGDeviceClass
		}
	}
	return ""
}

// addResourceSliceDevices adds the supported devices in sliceSpec to draByNode[nodeName], grouped by device
// class. A node may publish its devices across several ResourceSlices (e.g. a pool with ResourceSliceCount > 1),
// and one slice may hold devices of several classes (e.g. full GPUs alongside MIG devices), so devices are
// merged into the node's existing entries rather than replacing them.
//
// Limitation: each device is counted as independently available. With DRA partitionable devices (e.g.
// NVIDIA dynamic MIG), a driver publishes a full GPU alongside the MIG devices that can be carved from it,
// linked through shared counters (ResourceSliceSpec.SharedCounters / Device.ConsumesCounters), so
// allocating one makes the others unavailable. Nova doesn't model those counters, so it overstates the
// capacity of such nodes. Static MIG is unaffected: the driver publishes either a GPU or its MIG devices.
func addResourceSliceDevices(
	draByNode map[string]map[string]resourcev1.ResourceSliceSpec, nodeName string, sliceSpec resourcev1.ResourceSliceSpec,
) {
	for _, device := range sliceSpec.Devices {
		devClass := getDRAResourceDeviceClass(device)
		if len(devClass) == 0 {
			continue
		}
		devClassMap, ok := draByNode[nodeName]
		if !ok {
			devClassMap = make(map[string]resourcev1.ResourceSliceSpec)
			draByNode[nodeName] = devClassMap
		}
		classSpec, ok := devClassMap[devClass]
		if !ok {
			klog.V(4).Infof("Found supported deviceClass %s resource slice on node %s", devClass, nodeName)
			sliceSpec.Devices = nil // sliceSpec is a copy; avoids deep-copying devices only to discard them
			classSpec = *sliceSpec.DeepCopy()
		}
		classSpec.Devices = append(classSpec.Devices, *device.DeepCopy())
		devClassMap[devClass] = classSpec
	}
}

func poolKey(sliceSpec resourcev1.ResourceSliceSpec) string {
	return sliceSpec.Driver + "/" + sliceSpec.Pool.Name
}

// latestPoolGenerations returns the newest generation of each driver's pool among resourceSlices. When a driver
// updates a pool, it republishes the pool's slices with a higher generation, and slices from older
// generations, which may still exist, must be ignored (see resourcev1.ResourcePool.Generation). The newest
// generation is used even while some of its slices are still being published, as the DRA allocator does
// for ExactCount requests.
func latestPoolGenerations(resourceSlices []resourcev1.ResourceSlice) map[string]int64 {
	generations := make(map[string]int64, len(resourceSlices))
	for _, slice := range resourceSlices {
		key := poolKey(slice.Spec)
		if gen, ok := generations[key]; !ok || slice.Spec.Pool.Generation > gen {
			generations[key] = slice.Spec.Pool.Generation
		}
	}
	return generations
}

// Get capacity DRA resources and initialize available DRA to capacity DRA
func parseDRAResourcesList(
	ctx context.Context, c kubernetes.Interface,
) (availableDRA, capacityDRA map[string]map[string]resourcev1.ResourceSliceSpec) {
	resourceSliceList, err := c.ResourceV1().ResourceSlices().List(ctx, metav1.ListOptions{})
	if err != nil {
		klog.Warningf("Cannot get resource slice list: %s", err)
		availableDRA = make(map[string]map[string]resourcev1.ResourceSliceSpec)
		capacityDRA = make(map[string]map[string]resourcev1.ResourceSliceSpec)
	} else {
		availableDRA = make(map[string]map[string]resourcev1.ResourceSliceSpec, len(resourceSliceList.Items))
		capacityDRA = make(map[string]map[string]resourcev1.ResourceSliceSpec, len(resourceSliceList.Items))
		poolGenerations := latestPoolGenerations(resourceSliceList.Items)
		for _, resourceSlice := range resourceSliceList.Items {
			nodeName := resourceSlice.Spec.NodeName
			if nodeName == nil || len(*nodeName) == 0 || resourceSlice.Spec.Driver != NvidiaDRAGPUDriver {
				klog.V(5).Infof("Unsupported resource slice: %+v", resourceSlice) // can spew
				continue
			}
			if resourceSlice.Spec.Pool.Generation < poolGenerations[poolKey(resourceSlice.Spec)] {
				klog.V(4).Infof("Ignoring resource slice %s from outdated generation %d of pool %s",
					resourceSlice.Name, resourceSlice.Spec.Pool.Generation, resourceSlice.Spec.Pool.Name)
				continue
			}
			addResourceSliceDevices(capacityDRA, *nodeName, resourceSlice.Spec)
			addResourceSliceDevices(availableDRA, *nodeName, resourceSlice.Spec)
		}
	}
	return
}

// For GPUs managed by the gpu.nvidia.com DRA driver, ResourceSlices are advertised in a pool for each node; poolName == nodeName.
// resourceSlice.Spec.Driver is set to gpu.nvidia.com
// resourceSlice.Spec.NodeName is set to the nodeName, which BTW matches resourceSlice.Spec.Pool.Name
// resourceSlice.Spec.Devices is resource slice devices array; Attributes["type"] == 'gpu' -> NvidiaDRAGPUDeviceClass, 'mig' -> NvidiaDRAMIGDeviceClass
// resourceSlice.Spec.Pool.resourceSliceCount is the count of the resource slices per device
// So, e.g., a 4-gpu node would have len(resourceSlice.Spec.Devices)==4 and resourceSlice.Spec.Pool.resourceSliceCount==1
//
// Each bound resource claim allocation has a [namespaced] resourceClaim with Status.Allocation set.  The bound devices list is in
// resourceClaim.Status.Allocation.Devices.Results.  For gpu.nvidia.com entries, deviceAllocationResult.Driver is gpu.nvidia.com,
// w/deviceAllocationResult.Pool set to nodeName.  The allocated device is removed from the node's available devices by name,
// whatever device class the claim requested it through (e.g. a custom DeviceClass selecting NVIDIA GPUs), since device names are
// unique within a node's pool.
//
// This method returns capacityDRA set to the ResourceSliceSpecs capacity in the format map[nodeName]map[deviceClassName]ResourceSliceSpec
// and availableDRA set to set to the ResourceSliceSpecs available in the format map[nodeName]map[deviceClassName]ResourceSliceSpec
//
// Note: This method does not currently handle GPU topology information, published by the compute-domain.nvidia.com driver.
func GetNvidiaDRAGPUResources(
	ctx context.Context, c kubernetes.Interface,
) (availableDRA, capacityDRA map[string]map[string]resourcev1.ResourceSliceSpec) {

	// Get capacity DRA resources and initialize available DRA to capacity DRA
	availableDRA, capacityDRA = parseDRAResourcesList(ctx, c)

	// If no node reports any DRA capacity, then there would be no bound resource claims
	if len(capacityDRA) == 0 {
		return
	}

	// Get bound resource claims and use to update available DRA
	resourceClaimList, err := c.ResourceV1().ResourceClaims("").List(ctx, metav1.ListOptions{})
	if err != nil {
		klog.Warningf("Cannot get resource claim list: %s", err)
	} else {
		for _, resourceClaim := range resourceClaimList.Items {
			if resourceClaim.Status.Allocation != nil { // bound

				for _, deviceAllocationResult := range resourceClaim.Status.Allocation.Devices.Results {
					nodeName := deviceAllocationResult.Pool // For node devices, pool name == node name.
					if len(nodeName) == 0 || deviceAllocationResult.Driver != NvidiaDRAGPUDriver {
						continue
					}
					// Admin access doesn't take the device exclusively, so it stays available to other claims.
					if ptr.Deref(deviceAllocationResult.AdminAccess, false) {
						continue
					}
					klog.V(4).Infof("Found %s bound resource claim for device %s on node %s",
						NvidiaDRAGPUDriver, deviceAllocationResult.Device, nodeName)
					devClassMap, ok := availableDRA[nodeName]
					if !ok {
						// Expected for a node whose gpu.nvidia.com devices are all of types Nova doesn't track.
						klog.V(4).Infof("Nodename %s not in available slices", nodeName)
						continue
					}
					// Since every slice's GPU and MIG devices are tracked, an unmatched device is one of a type Nova
					// doesn't track (e.g. a VFIO passthrough GPU), so this is expected and not worth a warning.
					if !removeAllocatedDevice(devClassMap, deviceAllocationResult.Device) {
						klog.V(4).Infof("allocated device %s on node %s is not a device type Nova tracks",
							deviceAllocationResult.Device, nodeName)
					}
				}
			}
		}
	}
	return
}

// Copied from https://github.com/kubernetes/kubernetes/blob/1e11e4a2108024935ecfcb2912226cedeafd99df/pkg/controller/garbagecollector/garbagecollector.go#L638-L667
// Modified so we don't try to discover all resources in this function
func GetDeletableResources(discoveryClient discovery.ServerResourcesInterface, groupVersion string) map[schema.GroupVersionResource]struct{} {
	resourceList, err := discoveryClient.ServerResourcesForGroupVersion(groupVersion)
	if err != nil {
		if discovery.IsGroupDiscoveryFailedError(err) {
			klog.Warningf("failed to discover some groups for groupVersion %s: %v", groupVersion, err.(*discovery.ErrGroupDiscoveryFailed).Groups)
		} else {
			klog.Warningf("failed to discover preferred resources for groupVersion %s: %v", groupVersion, err)
		}
	}
	if resourceList == nil {
		return map[schema.GroupVersionResource]struct{}{}
	}

	deletableGroupVersionResources := make(map[schema.GroupVersionResource]struct{}, len(resourceList.APIResources))
	gv, err := schema.ParseGroupVersion(resourceList.GroupVersion)
	if err != nil {
		klog.Warningf("ignoring invalid discovered resource %q: %v", resourceList.GroupVersion, err)
		return deletableGroupVersionResources
	}
	for i := range resourceList.APIResources {
		deletableGroupVersionResources[schema.GroupVersionResource{Group: gv.Group, Version: gv.Version, Resource: resourceList.APIResources[i].Name}] = struct{}{}
	}

	return deletableGroupVersionResources
}

// addResourceList adds the resources in newList to list
func addResourceList(list, new corev1.ResourceList) {
	for name, quantity := range new {
		if value, ok := list[name]; !ok {
			list[name] = quantity.DeepCopy()
		} else {
			value.Add(quantity)
			list[name] = value
		}
	}
}

// maxResourceList sets list to the greater of list/newList for every resource
// either list
func maxResourceList(list, new corev1.ResourceList) {
	for name, quantity := range new {
		if value, ok := list[name]; !ok {
			list[name] = quantity.DeepCopy()
			continue
		} else if quantity.Cmp(value) > 0 {
			list[name] = quantity.DeepCopy()
		}

	}
}

// COPIED and modified from: https://github.com/kubernetes/kubectl/blob/69bcd40e86afd5e00d56ce35aadcd9b64a69fb8c/pkg/describe/describe.go#L3514
func GetNodeAvailableAndCapacityResources(podSeq iter.Seq2[*corev1.Pod, error], node *corev1.Node) (corev1.ResourceList, corev1.ResourceList) {
	allocatable := node.Status.Capacity
	if len(node.Status.Allocatable) > 0 {
		allocatable = node.Status.Allocatable
	}
	capacityCpu := allocatable[corev1.ResourceCPU]
	capacityMemory := allocatable[corev1.ResourceMemory]
	capacityNvidiaGpu := allocatable[corev1.ResourceName(elotlk8s.NvidiaGPULabel)]
	capacityAmdGpu := allocatable[corev1.ResourceName(elotlk8s.AmdGPULabel)]

	// Collect MIG resource capacity (nvidia.com/mig-*).
	capacityMIG := corev1.ResourceList{}
	availableMIG := corev1.ResourceList{}
	for resourceName, quantity := range allocatable {
		if elotlk8s.IsMIGResource(string(resourceName)) {
			capacityMIG[resourceName] = quantity.DeepCopy()
			availableMIG[resourceName] = quantity.DeepCopy()
		}
	}

	availableCpu := capacityCpu.DeepCopy()
	availableMemory := capacityMemory.DeepCopy()
	availableNvidiaGpu := capacityNvidiaGpu.DeepCopy()
	availableAmdGpu := capacityAmdGpu.DeepCopy()

	for pod, err := range podSeq {
		if err != nil {
			klog.V(4).Infof("failed to stream pods: %v", err)
			return nil, nil
		}
		req, limit := PodRequestsAndLimits(&pod.Spec)
		cpuReq, memoryReq := req[corev1.ResourceCPU], req[corev1.ResourceMemory]
		availableCpu.Sub(cpuReq)
		availableMemory.Sub(memoryReq)
		if nvidiaGpuLimit, ok := limit[corev1.ResourceName(elotlk8s.NvidiaGPULabel)]; ok {
			availableNvidiaGpu.Sub(nvidiaGpuLimit)
		}
		if amdGpuLimit, ok := limit[corev1.ResourceName(elotlk8s.AmdGPULabel)]; ok {
			availableAmdGpu.Sub(amdGpuLimit)
		}
		for resourceName, migLimit := range limit {
			if elotlk8s.IsMIGResource(string(resourceName)) {
				if avMIG, ok := availableMIG[resourceName]; ok {
					avMIG.Sub(migLimit)
					availableMIG[resourceName] = avMIG
				}
			}
		}
	}

	capacityResources := corev1.ResourceList{
		corev1.ResourceCPU:                           capacityCpu,
		corev1.ResourceMemory:                        capacityMemory,
		corev1.ResourceName(elotlk8s.NvidiaGPULabel): capacityNvidiaGpu,
		corev1.ResourceName(elotlk8s.AmdGPULabel):    capacityAmdGpu,
	}
	for resourceName, quantity := range capacityMIG {
		capacityResources[resourceName] = quantity
	}

	availableResources := corev1.ResourceList{
		corev1.ResourceCPU:                           availableCpu,
		corev1.ResourceMemory:                        availableMemory,
		corev1.ResourceName(elotlk8s.NvidiaGPULabel): availableNvidiaGpu,
		corev1.ResourceName(elotlk8s.AmdGPULabel):    availableAmdGpu,
	}
	for resourceName, quantity := range availableMIG {
		availableResources[resourceName] = quantity
	}

	return availableResources, capacityResources
}

func GetPercentAvailableResources(availableResources, capacityResources corev1.ResourceList) map[corev1.ResourceName]int {
	percentAvailableResources := make(map[corev1.ResourceName]int, len(capacityResources))

	capacityCPU := capacityResources[corev1.ResourceCPU]
	if capacityCPU.MilliValue() == 0 {
		percentAvailableResources[corev1.ResourceCPU] = 100
	} else {
		availableCPU := availableResources[corev1.ResourceCPU]
		percentAvailableResources[corev1.ResourceCPU] =
			int(float64(availableCPU.MilliValue()) / float64(capacityCPU.MilliValue()) * 100)
	}

	capacityMem := capacityResources[corev1.ResourceMemory]
	if capacityMem.MilliValue() == 0 {
		percentAvailableResources[corev1.ResourceMemory] = 100
	} else {
		availableMem := availableResources[corev1.ResourceMemory]
		percentAvailableResources[corev1.ResourceMemory] =
			int(float64(availableMem.MilliValue()) / float64(capacityMem.MilliValue()) * 100)
	}

	capacityNvidiaGPU := capacityResources[corev1.ResourceName(elotlk8s.NvidiaGPULabel)]
	if capacityNvidiaGPU.Value() == 0 {
		percentAvailableResources[corev1.ResourceName(elotlk8s.NvidiaGPULabel)] = 100
	} else {
		availableNvidiaGPU := availableResources[corev1.ResourceName(elotlk8s.NvidiaGPULabel)]
		percentAvailableResources[corev1.ResourceName(elotlk8s.NvidiaGPULabel)] =
			int(float64(availableNvidiaGPU.Value()) / float64(capacityNvidiaGPU.Value()) * 100)
	}

	capacityAmdGPU := capacityResources[corev1.ResourceName(elotlk8s.AmdGPULabel)]
	if capacityAmdGPU.Value() == 0 {
		percentAvailableResources[corev1.ResourceName(elotlk8s.AmdGPULabel)] = 100
	} else {
		availableAmdGPU := availableResources[corev1.ResourceName(elotlk8s.AmdGPULabel)]
		percentAvailableResources[corev1.ResourceName(elotlk8s.AmdGPULabel)] =
			int(float64(availableAmdGPU.Value()) / float64(capacityAmdGPU.Value()) * 100)
	}

	for resourceName, capacityMIG := range capacityResources {
		if !elotlk8s.IsMIGResource(string(resourceName)) {
			continue
		}
		if capacityMIG.Value() == 0 {
			percentAvailableResources[resourceName] = 100
		} else {
			availableMIG := availableResources[resourceName]
			percentAvailableResources[resourceName] =
				int(float64(availableMIG.Value()) / float64(capacityMIG.Value()) * 100)
		}
	}

	return percentAvailableResources
}

// removeAllocatedDevice removes the device named deviceName from whichever of devClassMap's device classes
// lists it, and reports whether one did.
func removeAllocatedDevice(devClassMap map[string]resourcev1.ResourceSliceSpec, deviceName string) bool {
	for devClass, sliceSpec := range devClassMap {
		i := slices.IndexFunc(sliceSpec.Devices, func(device resourcev1.Device) bool { return device.Name == deviceName })
		if i < 0 {
			continue
		}
		sliceSpec.Devices = slices.Delete(sliceSpec.Devices, i, i+1)
		devClassMap[devClass] = sliceSpec
		return true
	}
	return false
}
