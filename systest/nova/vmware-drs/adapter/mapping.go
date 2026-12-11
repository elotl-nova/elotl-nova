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
	"fmt"
	"hash/fnv"
	"math"
	"regexp"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
)

const (
	labelPrefix = "vmware.elotl.co/"

	// On shadow Nodes (ESXi hosts).
	LabelESXiHost   = labelPrefix + "esxi-host"   // "true"; VM requests select on this
	LabelDRSCluster = labelPrefix + "drs-cluster" // sanitized DRS cluster name
	// On shadow Nodes and placeholder Pods.
	LabelManagedBy = labelPrefix + "managed-by"
	managedByValue = "vmware-drs-sync"
	// On placeholder Pods (running VMs).
	LabelVMName = labelPrefix + "vm-name" // sanitized VM name
	// Original (unsanitized) vCenter names.
	AnnotationHostName = labelPrefix + "host-name"
	AnnotationVMName   = labelPrefix + "vm-name"
	// NVIDIA vGPUs, as the resource Nova's capacity check counts for NVIDIA GPUs.
	ResourceVGPU corev1.ResourceName = "nvidia.com/gpu"

	// Hash of the VM fields a placeholder Pod was built from; a change means delete and recreate the Pod.
	AnnotationVMSpecHash = labelPrefix + "vm-spec-hash"

	// KWOK marks nodes it should simulate a kubelet for with this annotation, and the taint keeps real
	// pods (DaemonSets, the Nova agent, ...) off the fake nodes.
	kwokNodeAnnotation = "kwok.x-k8s.io/node"
	kwokTaintKey       = "kwok.x-k8s.io/node"
	kwokValue          = "fake"
)

// CapacityModel converts vSphere host/VM sizes into the Kubernetes resource units Nova compares.
type CapacityModel struct {
	// VCPUsPerCore is the vCPU:pCPU overcommit ratio: host cpu allocatable = cores * VCPUsPerCore, and a VM
	// requests one cpu per vCPU.
	VCPUsPerCore float64
	// HostMemoryReservePercent is held back from each host (HA failover capacity, ESXi overhead).
	HostMemoryReservePercent float64
}

var invalidDNSChars = regexp.MustCompile(`[^a-z0-9.-]+`)

// dnsName turns a vCenter object name ("DC0_C0_H0", "esx01.Example.com", "web server #3") into a valid
// DNS-1123 subdomain for use as a Node or Pod name.
func dnsName(name string) string {
	s := invalidDNSChars.ReplaceAllString(strings.ToLower(name), "-")
	s = strings.Trim(s, "-.")
	if len(s) > validation.DNS1123SubdomainMaxLength {
		s = strings.Trim(s[:validation.DNS1123SubdomainMaxLength], "-.")
	}
	if s == "" {
		s = "x"
	}
	return s
}

// labelValue turns a name into a valid label value (<=63 chars, alphanumeric at both ends).
func labelValue(name string) string {
	s := dnsName(name)
	if len(s) > validation.LabelValueMaxLength {
		s = s[:validation.LabelValueMaxLength]
	}
	return strings.Trim(s, "-.")
}

func shortHash(s string) string {
	h := fnv.New32a()
	_, _ = h.Write([]byte(s))
	return fmt.Sprintf("%08x", h.Sum32())
}

// placeholderPodName is unique per VM name even when sanitizing makes two names collide.
func placeholderPodName(vmName string) string {
	base := dnsName("vm-" + vmName)
	const maxBase = validation.DNS1123SubdomainMaxLength - 9 // "-" + 8 hex chars
	if len(base) > maxBase {
		base = strings.Trim(base[:maxBase], "-.")
	}
	return base + "-" + shortHash(vmName)
}

func hostNodeName(hostName string) string { return dnsName(hostName) }

// hostNode builds the shadow Node for an ESXi host. A host in maintenance mode or disconnected is cordoned,
// which makes the Nova agent leave it out of Cluster.status entirely.
func hostNode(h Host, clusterName string, cm CapacityModel) *corev1.Node {
	name := hostNodeName(h.Name)
	labels := map[string]string{
		"type":                   "kwok",
		"kubernetes.io/hostname": name,
		"kubernetes.io/os":       "linux",
		LabelESXiHost:            "true",
		LabelDRSCluster:          labelValue(clusterName),
		LabelManagedBy:           managedByValue,
	}
	for k, v := range h.CustomLabels {
		key := labelPrefix + k
		if len(validation.IsQualifiedName(key)) == 0 && len(validation.IsValidLabelValue(v)) == 0 {
			labels[key] = v
		}
	}
	allocatable := hostAllocatable(h, cm)
	return &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{
			Name:   name,
			Labels: labels,
			Annotations: map[string]string{
				kwokNodeAnnotation: kwokValue,
				AnnotationHostName: h.Name,
			},
		},
		Spec: corev1.NodeSpec{
			Unschedulable: h.InMaintenance || !h.Connected,
			Taints: []corev1.Taint{{
				Key:    kwokTaintKey,
				Value:  kwokValue,
				Effect: corev1.TaintEffectNoSchedule,
			}},
		},
		Status: corev1.NodeStatus{
			Capacity:    allocatable.DeepCopy(),
			Allocatable: allocatable,
		},
	}
}

func hostAllocatable(h Host, cm CapacityModel) corev1.ResourceList {
	cpuMilli := int64(math.Floor(float64(h.Cores) * cm.VCPUsPerCore * 1000))
	mem := int64(float64(h.MemoryBytes) * (1 - cm.HostMemoryReservePercent/100))
	rl := corev1.ResourceList{
		corev1.ResourceCPU:    *resource.NewMilliQuantity(cpuMilli, resource.DecimalSI),
		corev1.ResourceMemory: *resource.NewQuantity(mem, resource.BinarySI),
		corev1.ResourcePods:   *resource.NewQuantity(1000, resource.DecimalSI),
	}
	if h.VGPUs > 0 {
		rl[ResourceVGPU] = *resource.NewQuantity(h.VGPUs, resource.DecimalSI)
	}
	return rl
}

func vmSpecHash(vm VM) string {
	s := fmt.Sprintf("%s/%d/%d", hostNodeName(vm.HostName), vm.CPUs, vm.MemoryMB)
	if vm.VGPUs > 0 {
		s += fmt.Sprintf("/%d", vm.VGPUs)
	}
	return shortHash(s)
}

// vmPod builds the placeholder Pod that makes a running VM consume capacity on its host's Node. It is bound
// directly with nodeName (no kube-scheduler) and tolerates everything, so it is never evicted.
func vmPod(vm VM, namespace string) *corev1.Pod {
	noToken := false
	res := corev1.ResourceRequirements{
		Requests: corev1.ResourceList{
			corev1.ResourceCPU:    *resource.NewQuantity(int64(vm.CPUs), resource.DecimalSI),
			corev1.ResourceMemory: *resource.NewQuantity(int64(vm.MemoryMB)*1024*1024, resource.BinarySI),
		},
	}
	if vm.VGPUs > 0 {
		// Extended resources need a limit (equal to the request); Nova counts GPUs by limit.
		gpus := *resource.NewQuantity(vm.VGPUs, resource.DecimalSI)
		res.Requests[ResourceVGPU] = gpus
		res.Limits = corev1.ResourceList{ResourceVGPU: gpus}
	}
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      placeholderPodName(vm.Name),
			Namespace: namespace,
			Labels: map[string]string{
				LabelManagedBy: managedByValue,
				LabelVMName:    labelValue(vm.Name),
			},
			Annotations: map[string]string{
				AnnotationVMName:     vm.Name,
				AnnotationVMSpecHash: vmSpecHash(vm),
			},
		},
		Spec: corev1.PodSpec{
			NodeName:                     hostNodeName(vm.HostName),
			Tolerations:                  []corev1.Toleration{{Operator: corev1.TolerationOpExists}},
			AutomountServiceAccountToken: &noToken,
			Containers: []corev1.Container{{
				Name:      "vm",
				Image:     "registry.k8s.io/pause:3.9",
				Resources: res,
			}},
		},
	}
}

// vmSizeFromPod converts a VM request Pod's summed container requests into a VM size: vCPUs rounded up to
// whole CPUs, memory rounded up to MiB.
func vmSizeFromPod(spec *corev1.PodSpec) (cpus int32, memoryMB int64) {
	var cpuMilli, memBytes int64
	for i := range spec.Containers {
		req := spec.Containers[i].Resources.Requests
		if q, ok := req[corev1.ResourceCPU]; ok {
			cpuMilli += q.MilliValue()
		}
		if q, ok := req[corev1.ResourceMemory]; ok {
			memBytes += q.Value()
		}
	}
	cpus = int32((cpuMilli + 999) / 1000)
	if cpus < 1 {
		cpus = 1
	}
	const mib = 1024 * 1024
	memoryMB = (memBytes + mib - 1) / mib
	if memoryMB < 4 {
		memoryMB = 4
	}
	return cpus, memoryMB
}

// vGPUsFromPod is the number of vGPUs a VM request Pod asks for: its summed container nvidia.com/gpu limits
// (Kubernetes requires a limit for extended resources, and Nova counts GPUs by limit).
func vGPUsFromPod(spec *corev1.PodSpec) int64 {
	var n int64
	for i := range spec.Containers {
		if q, ok := spec.Containers[i].Resources.Limits[ResourceVGPU]; ok {
			n += q.Value()
		}
	}
	return n
}

// describeResources formats cpu, memory and (if present) vGPUs for log lines.
func describeResources(rl corev1.ResourceList) string {
	s := fmt.Sprintf("cpu=%s memory=%s", rl.Cpu(), rl.Memory())
	if q, ok := rl[ResourceVGPU]; ok {
		s += fmt.Sprintf(" %s=%s", ResourceVGPU, q.String())
	}
	return s
}
