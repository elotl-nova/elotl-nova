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
	"testing"

	"github.com/elotl-nova/elotl-nova/pkg/kubernetes"
	"github.com/stretchr/testify/assert"
	corev1 "k8s.io/api/core/v1"
	resourcev1 "k8s.io/api/resource/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/utils/ptr"
)

func TestGetNodeAvailableAndCapacityResources_MIG(t *testing.T) {
	cases := []struct {
		name              string
		node              *corev1.Node
		pods              *corev1.PodList
		expectedAvailable corev1.ResourceList
		expectedCapacity  corev1.ResourceList
	}{
		{
			name: "MIG resources with no running pods",
			node: &corev1.Node{
				Status: corev1.NodeStatus{
					Allocatable: corev1.ResourceList{
						corev1.ResourceCPU:      resource.MustParse("8000m"),
						corev1.ResourceMemory:   resource.MustParse("32Gi"),
						"nvidia.com/mig-1g.5gb": resource.MustParse("4"),
					},
				},
			},
			pods: &corev1.PodList{},
			expectedCapacity: corev1.ResourceList{
				corev1.ResourceCPU:                             resource.MustParse("8000m"),
				corev1.ResourceMemory:                          resource.MustParse("32Gi"),
				corev1.ResourceName(kubernetes.NvidiaGPULabel): resource.MustParse("0"),
				corev1.ResourceName(kubernetes.AmdGPULabel):    resource.MustParse("0"),
				"nvidia.com/mig-1g.5gb":                        resource.MustParse("4"),
			},
			expectedAvailable: corev1.ResourceList{
				corev1.ResourceCPU:                             resource.MustParse("8000m"),
				corev1.ResourceMemory:                          resource.MustParse("32Gi"),
				corev1.ResourceName(kubernetes.NvidiaGPULabel): resource.MustParse("0"),
				corev1.ResourceName(kubernetes.AmdGPULabel):    resource.MustParse("0"),
				"nvidia.com/mig-1g.5gb":                        resource.MustParse("4"),
			},
		},
		{
			name: "MIG resources with running pod consuming some",
			node: &corev1.Node{
				Status: corev1.NodeStatus{
					Allocatable: corev1.ResourceList{
						corev1.ResourceCPU:      resource.MustParse("8000m"),
						corev1.ResourceMemory:   resource.MustParse("32Gi"),
						"nvidia.com/mig-1g.5gb": resource.MustParse("4"),
					},
				},
			},
			pods: &corev1.PodList{
				Items: []corev1.Pod{
					{
						ObjectMeta: metav1.ObjectMeta{Name: "mig-pod-1"},
						Spec: corev1.PodSpec{
							Containers: []corev1.Container{
								{
									Resources: corev1.ResourceRequirements{
										Requests: corev1.ResourceList{
											corev1.ResourceCPU:    resource.MustParse("500m"),
											corev1.ResourceMemory: resource.MustParse("1Gi"),
										},
										Limits: corev1.ResourceList{
											"nvidia.com/mig-1g.5gb": resource.MustParse("1"),
										},
									},
								},
							},
						},
					},
				},
			},
			expectedCapacity: corev1.ResourceList{
				corev1.ResourceCPU:                             resource.MustParse("8000m"),
				corev1.ResourceMemory:                          resource.MustParse("32Gi"),
				corev1.ResourceName(kubernetes.NvidiaGPULabel): resource.MustParse("0"),
				corev1.ResourceName(kubernetes.AmdGPULabel):    resource.MustParse("0"),
				"nvidia.com/mig-1g.5gb":                        resource.MustParse("4"),
			},
			expectedAvailable: corev1.ResourceList{
				corev1.ResourceCPU:                             resource.MustParse("7500m"),
				corev1.ResourceMemory:                          resource.MustParse("31Gi"),
				corev1.ResourceName(kubernetes.NvidiaGPULabel): resource.MustParse("0"),
				corev1.ResourceName(kubernetes.AmdGPULabel):    resource.MustParse("0"),
				"nvidia.com/mig-1g.5gb":                        resource.MustParse("3"),
			},
		},
		{
			name: "multiple MIG types tracked separately",
			node: &corev1.Node{
				Status: corev1.NodeStatus{
					Allocatable: corev1.ResourceList{
						corev1.ResourceCPU:       resource.MustParse("16000m"),
						corev1.ResourceMemory:    resource.MustParse("64Gi"),
						"nvidia.com/mig-1g.5gb":  resource.MustParse("4"),
						"nvidia.com/mig-2g.10gb": resource.MustParse("2"),
					},
				},
			},
			pods: &corev1.PodList{
				Items: []corev1.Pod{
					{
						ObjectMeta: metav1.ObjectMeta{Name: "mig-pod-small"},
						Spec: corev1.PodSpec{
							Containers: []corev1.Container{
								{
									Resources: corev1.ResourceRequirements{
										Requests: corev1.ResourceList{
											corev1.ResourceCPU:    resource.MustParse("1000m"),
											corev1.ResourceMemory: resource.MustParse("2Gi"),
										},
										Limits: corev1.ResourceList{
											"nvidia.com/mig-1g.5gb": resource.MustParse("2"),
										},
									},
								},
							},
						},
					},
					{
						ObjectMeta: metav1.ObjectMeta{Name: "mig-pod-large"},
						Spec: corev1.PodSpec{
							Containers: []corev1.Container{
								{
									Resources: corev1.ResourceRequirements{
										Requests: corev1.ResourceList{
											corev1.ResourceCPU:    resource.MustParse("2000m"),
											corev1.ResourceMemory: resource.MustParse("4Gi"),
										},
										Limits: corev1.ResourceList{
											"nvidia.com/mig-2g.10gb": resource.MustParse("1"),
										},
									},
								},
							},
						},
					},
				},
			},
			expectedCapacity: corev1.ResourceList{
				corev1.ResourceCPU:                             resource.MustParse("16000m"),
				corev1.ResourceMemory:                          resource.MustParse("64Gi"),
				corev1.ResourceName(kubernetes.NvidiaGPULabel): resource.MustParse("0"),
				corev1.ResourceName(kubernetes.AmdGPULabel):    resource.MustParse("0"),
				"nvidia.com/mig-1g.5gb":                        resource.MustParse("4"),
				"nvidia.com/mig-2g.10gb":                       resource.MustParse("2"),
			},
			expectedAvailable: corev1.ResourceList{
				corev1.ResourceCPU:                             resource.MustParse("13000m"),
				corev1.ResourceMemory:                          resource.MustParse("58Gi"),
				corev1.ResourceName(kubernetes.NvidiaGPULabel): resource.MustParse("0"),
				corev1.ResourceName(kubernetes.AmdGPULabel):    resource.MustParse("0"),
				"nvidia.com/mig-1g.5gb":                        resource.MustParse("2"),
				"nvidia.com/mig-2g.10gb":                       resource.MustParse("1"),
			},
		},
		{
			name: "MIG resources alongside regular nvidia GPU",
			node: &corev1.Node{
				Status: corev1.NodeStatus{
					Allocatable: corev1.ResourceList{
						corev1.ResourceCPU:                             resource.MustParse("8000m"),
						corev1.ResourceMemory:                          resource.MustParse("32Gi"),
						corev1.ResourceName(kubernetes.NvidiaGPULabel): resource.MustParse("2"),
						"nvidia.com/mig-1g.5gb":                        resource.MustParse("7"),
					},
				},
			},
			pods: &corev1.PodList{
				Items: []corev1.Pod{
					{
						ObjectMeta: metav1.ObjectMeta{Name: "gpu-pod"},
						Spec: corev1.PodSpec{
							Containers: []corev1.Container{
								{
									Resources: corev1.ResourceRequirements{
										Requests: corev1.ResourceList{
											corev1.ResourceCPU:    resource.MustParse("1000m"),
											corev1.ResourceMemory: resource.MustParse("4Gi"),
										},
										Limits: corev1.ResourceList{
											corev1.ResourceName(kubernetes.NvidiaGPULabel): resource.MustParse("1"),
										},
									},
								},
							},
						},
					},
					{
						ObjectMeta: metav1.ObjectMeta{Name: "mig-pod"},
						Spec: corev1.PodSpec{
							Containers: []corev1.Container{
								{
									Resources: corev1.ResourceRequirements{
										Requests: corev1.ResourceList{
											corev1.ResourceCPU:    resource.MustParse("500m"),
											corev1.ResourceMemory: resource.MustParse("1Gi"),
										},
										Limits: corev1.ResourceList{
											"nvidia.com/mig-1g.5gb": resource.MustParse("3"),
										},
									},
								},
							},
						},
					},
				},
			},
			expectedCapacity: corev1.ResourceList{
				corev1.ResourceCPU:                             resource.MustParse("8000m"),
				corev1.ResourceMemory:                          resource.MustParse("32Gi"),
				corev1.ResourceName(kubernetes.NvidiaGPULabel): resource.MustParse("2"),
				corev1.ResourceName(kubernetes.AmdGPULabel):    resource.MustParse("0"),
				"nvidia.com/mig-1g.5gb":                        resource.MustParse("7"),
			},
			expectedAvailable: corev1.ResourceList{
				corev1.ResourceCPU:                             resource.MustParse("6500m"),
				corev1.ResourceMemory:                          resource.MustParse("27Gi"),
				corev1.ResourceName(kubernetes.NvidiaGPULabel): resource.MustParse("1"),
				corev1.ResourceName(kubernetes.AmdGPULabel):    resource.MustParse("0"),
				"nvidia.com/mig-1g.5gb":                        resource.MustParse("4"),
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			podSeq := func(yield func(*corev1.Pod, error) bool) {
				if tc.pods == nil {
					return
				}
				for i := range tc.pods.Items {
					if !yield(&tc.pods.Items[i], nil) {
						return
					}
				}
			}

			available, capacity := GetNodeAvailableAndCapacityResources(podSeq, tc.node)
			assert.Len(t, capacity, len(tc.expectedCapacity), "capacity map key count mismatch")
			assert.Len(t, available, len(tc.expectedAvailable), "available map key count mismatch")
			for name, expected := range tc.expectedCapacity {
				actual := capacity[name]
				assert.Truef(t, expected.Equal(actual),
					"capacity[%s]: expected %s, got %s", name, expected.String(), actual.String())
			}
			for name, expected := range tc.expectedAvailable {
				actual := available[name]
				assert.Truef(t, expected.Equal(actual),
					"available[%s]: expected %s, got %s", name, expected.String(), actual.String())
			}
		})
	}
}

func TestGetPercentAvailableResources_MIG(t *testing.T) {
	cases := []struct {
		name             string
		available        corev1.ResourceList
		capacity         corev1.ResourceList
		expectedPercents map[corev1.ResourceName]int
	}{
		{
			name: "MIG resource 50 percent available",
			capacity: corev1.ResourceList{
				corev1.ResourceCPU:                             resource.MustParse("8000m"),
				corev1.ResourceMemory:                          resource.MustParse("32Gi"),
				corev1.ResourceName(kubernetes.NvidiaGPULabel): resource.MustParse("0"),
				corev1.ResourceName(kubernetes.AmdGPULabel):    resource.MustParse("0"),
				"nvidia.com/mig-1g.5gb":                        resource.MustParse("4"),
			},
			available: corev1.ResourceList{
				corev1.ResourceCPU:                             resource.MustParse("4000m"),
				corev1.ResourceMemory:                          resource.MustParse("16Gi"),
				corev1.ResourceName(kubernetes.NvidiaGPULabel): resource.MustParse("0"),
				corev1.ResourceName(kubernetes.AmdGPULabel):    resource.MustParse("0"),
				"nvidia.com/mig-1g.5gb":                        resource.MustParse("2"),
			},
			expectedPercents: map[corev1.ResourceName]int{
				corev1.ResourceCPU:                             50,
				corev1.ResourceMemory:                          50,
				corev1.ResourceName(kubernetes.NvidiaGPULabel): 100,
				corev1.ResourceName(kubernetes.AmdGPULabel):    100,
				"nvidia.com/mig-1g.5gb":                        50,
			},
		},
		{
			name: "MIG resource zero capacity returns 100 percent",
			capacity: corev1.ResourceList{
				corev1.ResourceCPU:                             resource.MustParse("8000m"),
				corev1.ResourceMemory:                          resource.MustParse("32Gi"),
				corev1.ResourceName(kubernetes.NvidiaGPULabel): resource.MustParse("0"),
				corev1.ResourceName(kubernetes.AmdGPULabel):    resource.MustParse("0"),
				"nvidia.com/mig-1g.5gb":                        resource.MustParse("0"),
			},
			available: corev1.ResourceList{
				corev1.ResourceCPU:                             resource.MustParse("8000m"),
				corev1.ResourceMemory:                          resource.MustParse("32Gi"),
				corev1.ResourceName(kubernetes.NvidiaGPULabel): resource.MustParse("0"),
				corev1.ResourceName(kubernetes.AmdGPULabel):    resource.MustParse("0"),
				"nvidia.com/mig-1g.5gb":                        resource.MustParse("0"),
			},
			expectedPercents: map[corev1.ResourceName]int{
				corev1.ResourceCPU:                             100,
				corev1.ResourceMemory:                          100,
				corev1.ResourceName(kubernetes.NvidiaGPULabel): 100,
				corev1.ResourceName(kubernetes.AmdGPULabel):    100,
				"nvidia.com/mig-1g.5gb":                        100,
			},
		},
		{
			name: "multiple MIG types each with correct percentage",
			capacity: corev1.ResourceList{
				corev1.ResourceCPU:                             resource.MustParse("16000m"),
				corev1.ResourceMemory:                          resource.MustParse("64Gi"),
				corev1.ResourceName(kubernetes.NvidiaGPULabel): resource.MustParse("0"),
				corev1.ResourceName(kubernetes.AmdGPULabel):    resource.MustParse("0"),
				"nvidia.com/mig-1g.5gb":                        resource.MustParse("4"),
				"nvidia.com/mig-2g.10gb":                       resource.MustParse("2"),
			},
			available: corev1.ResourceList{
				corev1.ResourceCPU:                             resource.MustParse("16000m"),
				corev1.ResourceMemory:                          resource.MustParse("64Gi"),
				corev1.ResourceName(kubernetes.NvidiaGPULabel): resource.MustParse("0"),
				corev1.ResourceName(kubernetes.AmdGPULabel):    resource.MustParse("0"),
				"nvidia.com/mig-1g.5gb":                        resource.MustParse("3"),
				"nvidia.com/mig-2g.10gb":                       resource.MustParse("1"),
			},
			expectedPercents: map[corev1.ResourceName]int{
				corev1.ResourceCPU:                             100,
				corev1.ResourceMemory:                          100,
				corev1.ResourceName(kubernetes.NvidiaGPULabel): 100,
				corev1.ResourceName(kubernetes.AmdGPULabel):    100,
				"nvidia.com/mig-1g.5gb":                        75,
				"nvidia.com/mig-2g.10gb":                       50,
			},
		},
		{
			name: "MIG fully consumed returns 0 percent",
			capacity: corev1.ResourceList{
				corev1.ResourceCPU:                             resource.MustParse("8000m"),
				corev1.ResourceMemory:                          resource.MustParse("32Gi"),
				corev1.ResourceName(kubernetes.NvidiaGPULabel): resource.MustParse("0"),
				corev1.ResourceName(kubernetes.AmdGPULabel):    resource.MustParse("0"),
				"nvidia.com/mig-1g.5gb":                        resource.MustParse("4"),
			},
			available: corev1.ResourceList{
				corev1.ResourceCPU:                             resource.MustParse("4000m"),
				corev1.ResourceMemory:                          resource.MustParse("16Gi"),
				corev1.ResourceName(kubernetes.NvidiaGPULabel): resource.MustParse("0"),
				corev1.ResourceName(kubernetes.AmdGPULabel):    resource.MustParse("0"),
				"nvidia.com/mig-1g.5gb":                        resource.MustParse("0"),
			},
			expectedPercents: map[corev1.ResourceName]int{
				corev1.ResourceCPU:                             50,
				corev1.ResourceMemory:                          50,
				corev1.ResourceName(kubernetes.NvidiaGPULabel): 100,
				corev1.ResourceName(kubernetes.AmdGPULabel):    100,
				"nvidia.com/mig-1g.5gb":                        0,
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			result := GetPercentAvailableResources(tc.available, tc.capacity)
			assert.Len(t, result, len(tc.expectedPercents), "percent map key count mismatch")
			for name, expected := range tc.expectedPercents {
				assert.Equal(t, expected, result[name], "percent for %s", name)
			}
		})
	}
}

func TestGetNvidiaDRAGPUResources_SubtractsDevicesAllocatedThroughAnyClass(t *testing.T) {
	gpu := func(name string) resourcev1.Device {
		return resourcev1.Device{Name: name, Attributes: map[resourcev1.QualifiedName]resourcev1.DeviceAttribute{
			"type": {StringValue: ptr.To(NvidiaDRAGPUDeviceType)},
		}}
	}
	slice := &resourcev1.ResourceSlice{
		ObjectMeta: metav1.ObjectMeta{Name: "n1-gpus"},
		Spec: resourcev1.ResourceSliceSpec{
			Driver:   NvidiaDRAGPUDriver,
			NodeName: ptr.To("n1"),
			Pool:     resourcev1.ResourcePool{Name: "n1", Generation: 1, ResourceSliceCount: 1},
			Devices:  []resourcev1.Device{gpu("gpu-0"), gpu("gpu-1"), gpu("gpu-2")},
		},
	}
	claim := func(name, devClass, device string) *resourcev1.ResourceClaim {
		return &resourcev1.ResourceClaim{
			ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: name},
			Spec: resourcev1.ResourceClaimSpec{Devices: resourcev1.DeviceClaim{Requests: []resourcev1.DeviceRequest{
				exactDeviceRequest("req", devClass),
			}}},
			Status: resourcev1.ResourceClaimStatus{Allocation: &resourcev1.AllocationResult{
				Devices: resourcev1.DeviceAllocationResult{Results: []resourcev1.DeviceRequestAllocationResult{{
					Request: "req", Driver: NvidiaDRAGPUDriver, Pool: "n1", Device: device,
				}}},
			}},
		}
	}
	adminClaim := claim("admin", "custom-gpu.example.com", "gpu-2")
	adminClaim.Status.Allocation.Devices.Results[0].AdminAccess = ptr.To(true)
	client := fake.NewClientset(slice,
		claim("standard", NvidiaDRAGPUDeviceClass, "gpu-0"),
		claim("custom", "custom-gpu.example.com", "gpu-1"),
		adminClaim)

	available, capacity := GetNvidiaDRAGPUResources(context.Background(), client)

	assert.Len(t, capacity["n1"][NvidiaDRAGPUDeviceClass].Devices, 3)
	// gpu-2 is allocated only for admin access, so it remains available.
	assert.Equal(t, []resourcev1.Device{gpu("gpu-2")}, available["n1"][NvidiaDRAGPUDeviceClass].Devices)
}

func TestGetNvidiaDRAGPUResources_MergesNodeSlices(t *testing.T) {
	device := func(name, devType string) resourcev1.Device {
		return resourcev1.Device{Name: name, Attributes: map[resourcev1.QualifiedName]resourcev1.DeviceAttribute{
			"type": {StringValue: ptr.To(devType)},
		}}
	}
	slice := func(name string, devices ...resourcev1.Device) *resourcev1.ResourceSlice {
		return &resourcev1.ResourceSlice{
			ObjectMeta: metav1.ObjectMeta{Name: name},
			Spec: resourcev1.ResourceSliceSpec{
				Driver:   NvidiaDRAGPUDriver,
				NodeName: ptr.To("n1"),
				Pool:     resourcev1.ResourcePool{Name: "n1", Generation: 1, ResourceSliceCount: 2},
				Devices:  devices,
			},
		}
	}
	client := fake.NewClientset(
		// One slice mixes a full GPU, a MIG device and an untracked device type; another adds a GPU.
		slice("n1-a", device("gpu-0", NvidiaDRAGPUDeviceType), device("mig-0", NvidiaDRAMIGDeviceType),
			device("vfio-0", "vfio")),
		slice("n1-b", device("gpu-1", NvidiaDRAGPUDeviceType)),
	)

	available, capacity := GetNvidiaDRAGPUResources(context.Background(), client)

	deviceNames := func(spec resourcev1.ResourceSliceSpec) []string {
		names := make([]string, 0, len(spec.Devices))
		for _, d := range spec.Devices {
			names = append(names, d.Name)
		}
		return names
	}
	for _, dra := range []map[string]map[string]resourcev1.ResourceSliceSpec{available, capacity} {
		assert.Len(t, dra["n1"], 2)
		assert.ElementsMatch(t, []string{"gpu-0", "gpu-1"}, deviceNames(dra["n1"][NvidiaDRAGPUDeviceClass]))
		assert.Equal(t, []string{"mig-0"}, deviceNames(dra["n1"][NvidiaDRAMIGDeviceClass]))
	}
}

func TestGetNvidiaDRAGPUResources_IgnoresOutdatedPoolGenerations(t *testing.T) {
	slice := func(name string, generation int64, devices ...string) *resourcev1.ResourceSlice {
		devs := make([]resourcev1.Device, 0, len(devices))
		for _, d := range devices {
			devs = append(devs, resourcev1.Device{Name: d, Attributes: map[resourcev1.QualifiedName]resourcev1.DeviceAttribute{
				"type": {StringValue: ptr.To(NvidiaDRAGPUDeviceType)},
			}})
		}
		return &resourcev1.ResourceSlice{
			ObjectMeta: metav1.ObjectMeta{Name: name},
			Spec: resourcev1.ResourceSliceSpec{
				Driver:   NvidiaDRAGPUDriver,
				NodeName: ptr.To("n1"),
				Pool:     resourcev1.ResourcePool{Name: "n1", Generation: generation, ResourceSliceCount: 1},
				Devices:  devs,
			},
		}
	}
	// The driver republished the pool at generation 2; the generation 1 slice hasn't been deleted yet.
	client := fake.NewClientset(slice("n1-old", 1, "gpu-0", "gpu-1"), slice("n1-new", 2, "gpu-0", "gpu-1"))

	available, capacity := GetNvidiaDRAGPUResources(context.Background(), client)

	assert.Len(t, capacity["n1"][NvidiaDRAGPUDeviceClass].Devices, 2)
	assert.Len(t, available["n1"][NvidiaDRAGPUDeviceClass].Devices, 2)

	// The driver is republishing the pool at generation 3 across two slices, only one of which exists yet.
	// Like the DRA allocator, Nova uses the devices published so far in the newest generation.
	incomplete := slice("n1-newer-a", 3, "gpu-0")
	incomplete.Spec.Pool.ResourceSliceCount = 2
	client = fake.NewClientset(slice("n1-new", 2, "gpu-0", "gpu-1"), incomplete)

	available, capacity = GetNvidiaDRAGPUResources(context.Background(), client)

	assert.Len(t, capacity["n1"][NvidiaDRAGPUDeviceClass].Devices, 1)
	assert.Len(t, available["n1"][NvidiaDRAGPUDeviceClass].Devices, 1)
}
