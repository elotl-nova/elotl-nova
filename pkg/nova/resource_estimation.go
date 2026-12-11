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
	"cmp"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"

	"k8s.io/klog/v2"

	"github.com/blang/semver/v4"
	"github.com/elotl-nova/elotl-nova/pkg/kubernetes"
	"github.com/google/cel-go/cel"
	"github.com/google/cel-go/common/types"
	"github.com/google/cel-go/common/types/ref"
	corev1 "k8s.io/api/core/v1"
	resourcev1 "k8s.io/api/resource/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	k8scel "k8s.io/apiserver/pkg/cel"
	k8scl "k8s.io/apiserver/pkg/cel/library"
	"k8s.io/component-helpers/scheduling/corev1/nodeaffinity"
	"k8s.io/utils/lru"
	"k8s.io/utils/ptr"
)

type PodClaims struct {
	ResClaimTemplates []resourcev1.ResourceClaimTemplate // for exclusive GPU use
	ResClaims         []resourcev1.ResourceClaim         // for shared GPU use
	// Unresolved counts the claims and claim templates that couldn't be fetched, which are left empty in
	// ResClaims/ResClaimTemplates. Since Nova can't check what they request, pods with any can't be placed.
	// (If every device class is ignored (IgnoreAllDRADeviceClasses), they aren't counted, so are treated as empty.)
	Unresolved int
	// Placed marks the claims of pods already placed (e.g. reserved), which may already be allocated, so the
	// devices they hold may be among those in use.
	Placed bool
}

type PodRequest struct {
	Name     string // unique to the PodSpec; format is ownertype:ownername:ownernamespace
	PodSpec  *corev1.PodSpec
	Labels   map[string]string // the pods' labels, as known from their template; used to evaluate pod (anti-)affinity
	Replicas int32
	Claims   *PodClaims
}

type NodeResource struct {
	name         string
	cpu          int64
	mem          int64
	gpuNvidia    int64
	gpuAmd       int64
	migResources map[string]int64 // keyed by full resource name, e.g. "nvidia.com/mig-1g.5gb"
	taints       []corev1.Taint
	labels       map[string]string
	slicesSpecs  map[string]resourcev1.ResourceSliceSpec
	// capacitySlicesSpecs is the node's full device capacity per device class, including devices already
	// allocated; read-only. Nil if unknown.
	capacitySlicesSpecs map[string]resourcev1.ResourceSliceSpec
	placedPods          []*podReqAffinity // pod requests placed on the node while fitting, for pod (anti-)affinity
}

type ConsumedResources struct {
	gpuNvidia int64
	gpuAmd    int64
	cpu       int64
	mem       int64
	mig       map[string]int64
	slices    map[string]resourcev1.ResourceSliceSpec
	resClaims map[string]struct{}
}

func Transform(
	nodesResources map[string]corev1.ResourceList,
	nodeTaints map[string][]corev1.Taint,
	nodeLabels map[string]map[string]string,
	nodeAvailableResourceSlicesSpecs map[string]map[string]resourcev1.ResourceSliceSpec,
	nodeCapacityResourceSlicesSpecs map[string]map[string]resourcev1.ResourceSliceSpec,
) []*NodeResource {
	result := make([]*NodeResource, 0, len(nodesResources))
	for name, rs := range nodesResources {
		nodeRs := &NodeResource{
			name:         name,
			migResources: make(map[string]int64, 4), // typical MIG devices per GPU
		}
		if taints, ok := nodeTaints[name]; ok {
			nodeRs.taints = taints
		}
		if labels, ok := nodeLabels[name]; ok {
			nodeRs.labels = labels
		}
		if slicesSpecs, ok := nodeAvailableResourceSlicesSpecs[name]; ok {
			nodeRs.slicesSpecs = slicesSpecs
		}
		if capacitySlicesSpecs, ok := nodeCapacityResourceSlicesSpecs[name]; ok {
			nodeRs.capacitySlicesSpecs = capacitySlicesSpecs
		}
		if gpuNvidia, ok := rs[kubernetes.NvidiaGPULabel]; ok {
			nodeRs.gpuNvidia = gpuNvidia.Value()
		}
		if gpuAmd, ok := rs[kubernetes.AmdGPULabel]; ok {
			nodeRs.gpuAmd = gpuAmd.Value()
		}
		if cpu, ok := rs[corev1.ResourceCPU]; ok {
			nodeRs.cpu = cpu.MilliValue()
		}
		if mem, ok := rs[corev1.ResourceMemory]; ok {
			nodeRs.mem = mem.Value()
		}
		for resourceName, quantity := range rs {
			if kubernetes.IsMIGResource(string(resourceName)) {
				nodeRs.migResources[string(resourceName)] = quantity.Value()
			}
		}
		result = append(result, nodeRs)
	}
	return result
}

// totalMIGRequested returns the sum of all MIG resource units requested in limits.
func totalMIGRequested(limits corev1.ResourceList) int64 {
	var total int64
	for resourceName, quantity := range limits {
		if kubernetes.IsMIGResource(string(resourceName)) {
			total += quantity.Value()
		}
	}
	return total
}

// totalMIGAvailable returns the sum of all MIG resource units available on a node.
func totalMIGAvailable(node *NodeResource) int64 {
	var total int64
	for _, qty := range node.migResources {
		total += qty
	}
	return total
}

// getPodRequestNamespace returns podReq's namespace, from the last field of its
// ownertype:ownername:ownernamespace name, or "" if the name does not have that structure.
func getPodRequestNamespace(podReq *PodRequest) string {
	parts := strings.Split(podReq.Name, ":")
	if len(parts) != 3 {
		klog.Errorf("podRequest has unexpected name structure: %s", podReq.Name)
		return ""
	}
	return parts[2]
}

// defaultPodReqSliceCapacity is the initial capacity for copying pod request slices.
// This reduces memory allocations during scheduling decisions.
const defaultPodReqSliceCapacity = 32

func DeepCopyPodReqs(podReqs []*PodRequest) []*PodRequest {
	// Pre-allocate capacity to reduce allocations during copying
	// Use max of len and default capacity to ensure capacity >= length
	initialCap := len(podReqs)
	if initialCap < defaultPodReqSliceCapacity {
		initialCap = defaultPodReqSliceCapacity
	}
	copyPodReqs := make([]*PodRequest, len(podReqs), initialCap)
	for i, podReq := range podReqs {
		if podReq != nil {
			temp := *podReq
			copyPodReqs[i] = &temp
		}
	}
	return copyPodReqs
}

// Returns true if podReqs will fit on nodes, else false.  Updates the items pointed to by podReqs and nodes,
// when fitting podReqs onto nodes.  If !checkAllPodReqs, stops checking podReqs for fit once it finds any
// podReq that does not fully fit; else, checks all podReqs and returns placedPodReqs set podReqs that fit.
func FitPodsOntoNodes(
	podReqs []*PodRequest,
	nodes []*NodeResource,
	checkAllPodReqs bool,
) (bool, map[string]*PodRequest) {
	return fitPodsOntoNodes(podReqs, nodes, checkAllPodReqs, true)
}

// podRequestLess orders pod requests for fitting:
// 0. ray head pods first
// 1. then, pods with DRA Resource Claims
// 2. then, pods with GPU
// 3. then, pods with big CPU req
// 4. then, pods with big mem req
// Each key decides the order whenever the two pods differ on it, so later keys only break ties.
func podRequestLess(a, b *PodRequest) bool {
	aRay := strings.HasPrefix(a.Name, RayHeadPod)
	bRay := strings.HasPrefix(b.Name, RayHeadPod)
	if aRay != bRay {
		return aRay
	}

	// DRA Resource Claims
	if (a.Claims != nil) != (b.Claims != nil) {
		return a.Claims != nil
	}
	if a.Claims != nil {
		return len(a.Claims.ResClaimTemplates)+len(a.Claims.ResClaims) >
			len(b.Claims.ResClaimTemplates)+len(b.Claims.ResClaims)
	}

	aReqs, aLimits := PodRequestsAndLimits(a.PodSpec)
	bReqs, bLimits := PodRequestsAndLimits(b.PodSpec)
	aGpuNvidia := aLimits[kubernetes.NvidiaGPULabel]
	bGpuNvidia := bLimits[kubernetes.NvidiaGPULabel]
	aGpuAmd := aLimits[kubernetes.AmdGPULabel]
	bGpuAmd := bLimits[kubernetes.AmdGPULabel]

	return cmp.Or(
		cmp.Compare(bGpuNvidia.Value(), aGpuNvidia.Value()),
		cmp.Compare(bGpuAmd.Value(), aGpuAmd.Value()),
		// Pods requesting MIG slices are prioritized like GPU pods.
		cmp.Compare(totalMIGRequested(bLimits), totalMIGRequested(aLimits)),
		cmp.Compare(bReqs.Cpu().Value(), aReqs.Cpu().Value()),
		cmp.Compare(bReqs.Memory().Value(), aReqs.Memory().Value()),
	) < 0
}

// nodeResourceLess orders nodes for fitting:
// 1. nodes with DRA resource slices
// 2. then, nodes with GPU (including MIG)
// 3. then, nodes with big CPU
// 4. then, nodes with big mem
// Each key decides the order whenever the two nodes differ on it, so later keys only break ties.
func nodeResourceLess(a, b *NodeResource) bool {
	return cmp.Or(
		// DRA Resource Slices
		cmp.Compare(len(b.slicesSpecs[NvidiaDRAGPUDeviceClass].Devices),
			len(a.slicesSpecs[NvidiaDRAGPUDeviceClass].Devices)),
		cmp.Compare(len(b.slicesSpecs[NvidiaDRAMIGDeviceClass].Devices),
			len(a.slicesSpecs[NvidiaDRAMIGDeviceClass].Devices)),
		cmp.Compare(b.gpuNvidia, a.gpuNvidia),
		cmp.Compare(b.gpuAmd, a.gpuAmd),
		cmp.Compare(totalMIGAvailable(b), totalMIGAvailable(a)),
		cmp.Compare(b.cpu, a.cpu),
		cmp.Compare(b.mem, a.mem),
	) < 0
}

// fitPodsOntoNodes is FitPodsOntoNodes, enforcing required hostname pod affinity only if enforcePodAffinity.
//
//nolint:cyclop
func fitPodsOntoNodes(
	podReqs []*PodRequest,
	nodes []*NodeResource,
	checkAllPodReqs bool,
	enforcePodAffinity bool,
) (bool, map[string]*PodRequest) {

	sort.SliceStable(podReqs, func(i, j int) bool { return podRequestLess(podReqs[i], podReqs[j]) })
	sort.SliceStable(nodes, func(i, j int) bool { return nodeResourceLess(nodes[i], nodes[j]) })

	allPodReqsFit := true
	placedPodReqs := make(map[string]*PodRequest, len(podReqs))
	handledResClaims := make(map[string]struct{}, len(podReqs))
	fit := make([]*podReqAffinity, len(podReqs))
	for i, podReq := range podReqs {
		fit[i] = parsePodReqAffinity(podReq)
	}
	for _, podAffinity := range fit {
		if enforcePodAffinity {
			podAffinity.restrictAffinityToFit(fit)
		} else {
			podAffinity.affinityTerms = nil
		}
	}
	for _, podAffinity := range orderForAffinity(fit) {
		podReq := podAffinity.podReq
		klog.V(4).Infof("checking podReq %s, with replicas %v and podSpec %+v",
			podReq.Name, podReq.Replicas, podReq.PodSpec)

		if podRequestRequiresGPUClique(podReq) {
			if !placeCliquePodReq(podReq, podAffinity, nodes, handledResClaims, checkAllPodReqs, placedPodReqs) {
				allPodReqsFit = false
				klog.V(4).Infof("pod %s replicas %v does not fit: no single %s group has %v distinct available nodes",
					podReq.Name, podReq.Replicas, GPUCliqueTopologyKey, podReq.Replicas)
				if !checkAllPodReqs {
					return allPodReqsFit, placedPodReqs
				}
			}
			continue
		}

		// Replicas with affinity to one another, and to no pod already placed, are fit all on one node.
		colocate, ok := podAffinity.affinityPlacement(nodes)
		if !ok {
			allPodReqsFit = false
			klog.V(4).Infof("pod %s replicas %v does not fit: no node holds pods matching its pod affinity",
				podReq.Name, podReq.Replicas)
			if !checkAllPodReqs {
				return allPodReqsFit, placedPodReqs
			}
			continue
		}
		nodeAffinity := kubernetes.RequiredNodeAffinity(podReq.PodSpec)
		// Replicas that repel one another via pod anti-affinity are fit at most one per node.
		fitReq := podReq
		if podAffinity.selfAntiAffine() {
			oneReplica := *podReq
			oneReplica.Replicas = 1
			fitReq = &oneReplica
		}
		for _, node := range nodes {
			if node.cpu == 0 && node.mem == 0 {
				klog.V(4).Infof("unknown node %s resources, skipping", node.name)
				continue
			}
			if podReq.Replicas == 0 {
				klog.V(4).Infof("all podReq %s replicas (%v) allocated", podReq.Name, podReq.Replicas)
				break
			}

			if !podRequestCanUseNode(podReq, nodeAffinity, node) {
				klog.V(4).Infof("pod %s DOES NOT tolerate taints on node %s OR has node selector/affinity mismatch",
					podReq.Name, node.name)
				continue
			}
			if antiAffinityConflict(podAffinity, node) {
				klog.V(4).Infof("pod %s has a pod anti-affinity conflict with pods placed on node %s",
					podReq.Name, node.name)
				continue
			}
			if !colocate && !podAffinity.affinitySatisfiedOn(node) {
				klog.V(4).Infof("pod %s pod affinity is not satisfied by pods placed on node %s",
					podReq.Name, node.name)
				continue
			}

			replicas, consumedResources := canNodeHostPods(fitReq, node, handledResClaims)
			if replicas == 0 {
				klog.V(4).Infof("node %s cannot host any more replicas of pod %s", node.name, podReq.Name)
				continue
			}
			if colocate && replicas < podReq.Replicas {
				klog.V(4).Infof("node %s cannot host all %v replicas of pod %s, which pod affinity colocates",
					node.name, podReq.Replicas, podReq.Name)
				continue
			}
			if checkAllPodReqs {
				if _, ok := placedPodReqs[podReq.Name]; ok {
					placedPodReqs[podReq.Name].Replicas += replicas
				} else {
					placedPodReq := *podReq
					placedPodReq.Replicas = replicas
					placedPodReqs[placedPodReq.Name] = &placedPodReq
				}
			}

			// subtract resources from node and replicas from podReq
			node.gpuNvidia -= consumedResources.gpuNvidia
			node.gpuAmd -= consumedResources.gpuAmd
			node.cpu -= consumedResources.cpu
			node.mem -= consumedResources.mem
			for res, qty := range consumedResources.mig {
				node.migResources[res] -= qty
			}
			subtractSlices(node.slicesSpecs, consumedResources.slices)
			maps.Copy(handledResClaims, consumedResources.resClaims)
			node.placedPods = append(node.placedPods, podAffinity)
			podReq.Replicas -= replicas

			klog.V(4).Infof("%v replicas of pod %s can run on node %s, remaining replicas: %v",
				replicas, podReq.Name, node.name, podReq.Replicas)
			klog.V(4).Infof(
				"remaining resources on node %s: nvidia gpu: %v amd gpu: %v cpu: %v mem: %v mig: %v slicesSpecs: %v",
				node.name, node.gpuNvidia, node.gpuAmd, node.cpu, node.mem, node.migResources, node.slicesSpecs)
		}

		if podReq.Replicas > 0 {
			allPodReqsFit = false
			klog.V(4).Infof("pod %s replicas %v does not fit", podReq.Name, podReq.Replicas)
			if !checkAllPodReqs {
				return allPodReqsFit, placedPodReqs
			}
		}
	}
	return allPodReqsFit, placedPodReqs
}

func subtractSlices(availableSlicesSpecs, requestedSlicesSpecs map[string]resourcev1.ResourceSliceSpec) {
	for requestedDeviceClass, requestedSliceSpec := range requestedSlicesSpecs {
		for _, requestedDevice := range requestedSliceSpec.Devices {
			sliceSpec := availableSlicesSpecs[requestedDeviceClass]
			var updatedDeviceList []resourcev1.Device
			for _, availableDevice := range sliceSpec.Devices {
				if availableDevice.Name != requestedDevice.Name {
					updatedDeviceList = append(updatedDeviceList, availableDevice)
				}
			}
			sliceSpec.Devices = updatedDeviceList
			availableSlicesSpecs[requestedDeviceClass] = sliceSpec
		}
	}
}

// podRequestCanUseNode reports whether podReq's pods may be scheduled on node at all, independent of
// capacity: the pods must tolerate the node's taints and match its nodeSelector and required node affinity.
// nodeAffinity is podReq's parsed required node affinity, from kubernetes.RequiredNodeAffinity.
func podRequestCanUseNode(podReq *PodRequest, nodeAffinity *nodeaffinity.LazyErrorNodeSelector, node *NodeResource) bool {
	return kubernetes.PodToleratesNodeTaints(podReq.PodSpec, node.taints) &&
		kubernetes.PodSelectsNodeLabels(podReq.PodSpec, node.labels) &&
		kubernetes.NodeMatchesAffinity(nodeAffinity, node.name, node.labels)
}

// GPUCliqueTopologyKey is the pod-affinity topology key NVIDIA's ComputeDomain workloads use to
// require co-location on nodes that share one Multi-Node NVLink (MNNVL) partition; see
// https://developer.nvidia.com/blog/enabling-multi-node-nvlink-on-kubernetes-for-gb200-and-beyond/.
// Nodes sharing the same nvidia.com/gpu.clique label value are labeled so by the NVIDIA GPU
// Operator, based on the node's physical NVLink partition.
const GPUCliqueTopologyKey = "nvidia.com/gpu.clique"

// podRequestRequiresGPUClique reports whether podReq must be placed one-pod-per-node across nodes
// sharing a single nvidia.com/gpu.clique value, as declared via a required pod affinity term on
// that topology key -- the mechanism NVIDIA's ComputeDomain workloads use for multi-node NVLink
// co-location. Detecting via the affinity term, rather than by correlating to a ComputeDomain
// object, keeps this independent of ComputeDomain's own (foreign, evolving) schema.
func podRequestRequiresGPUClique(podReq *PodRequest) bool {
	affinity := podReq.PodSpec.Affinity
	if affinity == nil || affinity.PodAffinity == nil {
		return false
	}
	for _, term := range affinity.PodAffinity.RequiredDuringSchedulingIgnoredDuringExecution {
		if term.TopologyKey == GPUCliqueTopologyKey {
			return true
		}
	}
	return false
}

// groupNodesByClique buckets the nodes eligible for podReq (matching its taints/node-selector/node-affinity,
// same as the standard placement path) by their nvidia.com/gpu.clique label value. Nodes with no
// clique label are excluded, since Nova cannot guarantee they share an NVLink partition with any
// other node. Groups are returned largest-first (ties broken by clique label value, for deterministic
// placement), for the best chance of satisfying podReq.
func groupNodesByClique(podReq *PodRequest, nodes []*NodeResource) [][]*NodeResource {
	groupsByValue := make(map[string][]*NodeResource)
	nodeAffinity := kubernetes.RequiredNodeAffinity(podReq.PodSpec)
	for _, node := range nodes {
		cliqueValue, ok := node.labels[GPUCliqueTopologyKey]
		if !ok || cliqueValue == "" {
			continue
		}
		if !podRequestCanUseNode(podReq, nodeAffinity, node) {
			continue
		}
		groupsByValue[cliqueValue] = append(groupsByValue[cliqueValue], node)
	}

	cliqueValues := make([]string, 0, len(groupsByValue))
	for cliqueValue := range groupsByValue {
		cliqueValues = append(cliqueValues, cliqueValue)
	}
	// Largest group first; ties broken by clique label value so placement is deterministic.
	sort.Slice(cliqueValues, func(i, j int) bool {
		gi, gj := groupsByValue[cliqueValues[i]], groupsByValue[cliqueValues[j]]
		if len(gi) != len(gj) {
			return len(gi) > len(gj)
		}
		return cliqueValues[i] < cliqueValues[j]
	})
	groups := make([][]*NodeResource, 0, len(cliqueValues))
	for _, cliqueValue := range cliqueValues {
		groups = append(groups, groupsByValue[cliqueValue])
	}
	return groups
}

// cliqueNodePlacement is one node chosen to host a single replica of a clique-affine podReq,
// together with the resources that replica would consume there.
type cliqueNodePlacement struct {
	node     *NodeResource
	consumed ConsumedResources
}

// tryConsumeOnePodPerNode attempts to find replicasNeeded distinct nodes within group, each able
// to host exactly one replica of podReq -- enforcing ComputeDomain's "only one pod per node" rule
// by construction -- and free of pod anti-affinity conflicts (see antiAffinityConflict), without
// mutating any node until every one of them is found, so a group that ultimately falls short leaves
// node state untouched for the next group or podReq to consider. On success, it commits the
// consumption to the chosen nodes, records podReq as placed on them, and returns true.
func tryConsumeOnePodPerNode(
	podReq *PodRequest, podAffinity *podReqAffinity, group []*NodeResource, replicasNeeded int32,
	handledResClaims map[string]struct{},
) bool {
	singleReplica := *podReq
	singleReplica.Replicas = 1

	// Shared ResourceClaims are allocated once, not per node, so track those claimed by nodes chosen
	// so far in a staging copy -- as the standard path does after each node -- without touching
	// handledResClaims until the whole group is known to fit.
	stagedResClaims := maps.Clone(handledResClaims)
	if stagedResClaims == nil {
		stagedResClaims = make(map[string]struct{})
	}
	chosen := make([]cliqueNodePlacement, 0, replicasNeeded)
	for _, node := range group {
		if int32(len(chosen)) == replicasNeeded {
			break
		}
		if node.cpu == 0 && node.mem == 0 {
			continue
		}
		if antiAffinityConflict(podAffinity, node) {
			continue
		}
		canHost, consumed := canNodeHostPods(&singleReplica, node, stagedResClaims)
		if canHost >= 1 {
			chosen = append(chosen, cliqueNodePlacement{node: node, consumed: consumed})
			maps.Copy(stagedResClaims, consumed.resClaims)
		}
	}
	if int32(len(chosen)) < replicasNeeded {
		return false
	}

	for _, placement := range chosen[:replicasNeeded] {
		node, consumed := placement.node, placement.consumed
		node.gpuNvidia -= consumed.gpuNvidia
		node.gpuAmd -= consumed.gpuAmd
		node.cpu -= consumed.cpu
		node.mem -= consumed.mem
		for res, qty := range consumed.mig {
			node.migResources[res] -= qty
		}
		subtractSlices(node.slicesSpecs, consumed.slices)
		maps.Copy(handledResClaims, consumed.resClaims)
		node.placedPods = append(node.placedPods, podAffinity)
	}
	return true
}

// placeCliquePodReq attempts to place all of podReq's replicas, one pod per node, on nodes that
// share a single nvidia.com/gpu.clique value -- the multi-node NVLink co-location a ComputeDomain
// workload's pod affinity requires. Placement is all-or-nothing: splitting a clique-affine
// workload's replicas across cliques (or clusters) would break the NVLink guarantee its pod
// affinity is asking for, so either one clique group hosts every replica or podReq does not fit
// here at all -- correct even under checkAllPodReqs (multi-cluster spread), since distinct
// clusters can never share one physical NVLink partition. On success, podReq.Replicas is zeroed
// and, if checkAllPodReqs, podReq is recorded in placedPodReqs.
//
// Nova's capacity model has no persistent per-node record of which ComputeDomain previously
// claimed a node across separate schedule groups/reconciles, so the complementary "at most one
// ComputeDomain per node" rule is not enforced here; it is left best-effort, consistent with
// Nova's handling of other DRA constraints it cannot fully verify ahead of time (see
// canDeviceRequestsHandleConstraints).
func placeCliquePodReq(
	podReq *PodRequest, podAffinity *podReqAffinity, nodes []*NodeResource, handledResClaims map[string]struct{},
	checkAllPodReqs bool, placedPodReqs map[string]*PodRequest,
) bool {
	if podReq.Replicas <= 0 {
		return true
	}
	for _, group := range groupNodesByClique(podReq, nodes) {
		if int32(len(group)) < podReq.Replicas {
			continue
		}
		if tryConsumeOnePodPerNode(podReq, podAffinity, group, podReq.Replicas, handledResClaims) {
			if checkAllPodReqs {
				placedPodReq := *podReq
				placedPodReqs[placedPodReq.Name] = &placedPodReq
			}
			podReq.Replicas = 0
			return true
		}
	}
	return false
}

type quantityAdapter struct {
	ref.TypeAdapter
}

func (a *quantityAdapter) NativeToValue(value any) ref.Val {
	// Check if the value is a Quantity (or a pointer to one)
	switch v := value.(type) {
	case resource.Quantity:
		return k8scel.Quantity{Quantity: &v}
	case *resource.Quantity:
		return k8scel.Quantity{Quantity: v}
	}
	// Fall back to default behavior for all other types (strings, ints, etc.)
	return a.TypeAdapter.NativeToValue(value)
}

func getK8sSemver(version *string) k8scel.Semver {
	versionStr := ""
	if version != nil {
		versionStr = *version
	}
	versionSemver, _ := semver.Parse(versionStr)
	return k8scel.Semver{Version: versionSemver}
}

// deviceSelectorEnv is the CEL environment device selector expressions are compiled in; it is built once.
var deviceSelectorEnv = sync.OnceValues(func() (*cel.Env, error) {
	return cel.NewEnv(
		cel.CustomTypeAdapter(&quantityAdapter{TypeAdapter: types.DefaultTypeAdapter}),
		k8scl.Quantity(),
		k8scl.SemverLib(),
		cel.Variable("device", cel.AnyType),
	)
})

// compiledDeviceSelector is a device selector expression's compiled program, or why it couldn't be compiled.
type compiledDeviceSelector struct {
	program cel.Program
	err     error
}

// compiledDeviceSelectors caches compiledDeviceSelectors by expression, since the same selectors are
// evaluated on the capacity-estimation hot path, once per node per placement attempt. CEL programs are
// safe for concurrent use, and the cache is too.
var compiledDeviceSelectors = lru.New(maxDRACacheEntries)

// compileDeviceSelector returns the compiled program for a device selector expression, compiling it on
// first use.
func compileDeviceSelector(expression string) (cel.Program, error) {
	if cached, ok := compiledDeviceSelectors.Get(expression); ok {
		compiled := cached.(compiledDeviceSelector)
		return compiled.program, compiled.err
	}
	var compiled compiledDeviceSelector
	env, err := deviceSelectorEnv()
	if err != nil {
		// Not cached: the environment's error is returned by deviceSelectorEnv itself on every call.
		return nil, fmt.Errorf("setup error: %w", err)
	}
	if ast, iss := env.Compile(expression); iss.Err() != nil {
		compiled.err = fmt.Errorf("expression compile error: %w", iss.Err())
	} else if compiled.program, err = env.Program(ast); err != nil {
		compiled.err = fmt.Errorf("expression program error: %w", err)
	}
	// Concurrent callers may each compile the same expression; any of their results can be cached.
	compiledDeviceSelectors.Add(expression, compiled)
	return compiled.program, compiled.err
}

func GetDevicesMatchingSelector(
	driver string, devices []resourcev1.Device, selectors []resourcev1.DeviceSelector,
) []resourcev1.Device {
	if len(selectors) == 0 {
		return devices
	}
	unselectedDeviceNames := make(map[string]struct{}, len(devices))
	for _, selector := range selectors {
		expression := selector.CEL.Expression
		prg, err := compileDeviceSelector(expression)
		if err != nil {
			warnDRARateLimited("selector/"+expression, "Ignoring selectors for device filtering due to %s", err)
			return devices
		}
		for _, device := range devices {
			if _, exists := unselectedDeviceNames[device.Name]; exists {
				continue
			}
			input := map[string]interface{}{
				"device": map[string]interface{}{
					"attributes": map[string]interface{}{
						driver: map[string]interface{}{
							"addressingMode":                  device.Attributes["addressingMode"].StringValue,
							"architecture":                    device.Attributes["architecture"].StringValue,
							"brand":                           device.Attributes["brand"].StringValue,
							"cudaComputeCapability":           getK8sSemver(device.Attributes["cudaComputeCapability"].VersionValue),
							"cudaDriverVersion":               getK8sSemver(device.Attributes["cudaDriverVersion"].VersionValue),
							"driverVersion":                   getK8sSemver(device.Attributes["driverVersion"].VersionValue),
							"parentUUID":                      device.Attributes["parentUUID"].StringValue,
							"productName":                     device.Attributes["productName"].StringValue,
							"profile":                         device.Attributes["profile"].StringValue,
							"resource.kubernetes.io/pciBusID": device.Attributes["resource.kubernetes.io/pciBusID"].StringValue,
							"type":                            device.Attributes["type"].StringValue,
							"uuid":                            device.Attributes["uuid"].StringValue,
						},
					},
					"capacity": map[string]interface{}{
						driver: map[string]interface{}{
							"copyEngines":     device.Capacity["copyEngines"].Value,
							"decoders":        device.Capacity["decoders"].Value,
							"encoders":        device.Capacity["encoders"].Value,
							"jpegEngines":     device.Capacity["jpegEngines"].Value,
							"memory":          device.Capacity["memory"].Value,
							"multiprocessors": device.Capacity["multiprocessors"].Value,
							"ofaEngines":      device.Capacity["ofaEngines"].Value,
						},
					},
				},
			}
			klog.V(4).Infof("Applying expression %s to device input %+v", expression, input)
			out, _, err := prg.Eval(input)
			if err != nil {
				warnDRARateLimited("selector/"+expression,
					"Ignoring selectors for device filtering due to expression eval error: %s", err)
				return devices
			}
			if out.Value() == false {
				unselectedDeviceNames[device.Name] = struct{}{}
				klog.V(4).Infof("Unselecting device %s due to selector expression %s", device.Name, expression)
			}
		}
	}
	selectedDevices := make([]resourcev1.Device, 0)
	for _, device := range devices {
		if _, exists := unselectedDeviceNames[device.Name]; exists {
			continue
		}
		selectedDevices = append(selectedDevices, device)
	}

	return selectedDevices
}

func canSlicesHandleRequestSpecifications(
	availableSlices, slicesConsumed map[string]resourcev1.ResourceSliceSpec,
	count int64,
	devClass string,
	selectors []resourcev1.DeviceSelector,
) bool {
	availSlicesGPUDevClass, ok := availableSlices[devClass]
	if !ok || int64(len(availSlicesGPUDevClass.Devices)) < count {
		return false
	}
	selectedDevices := GetDevicesMatchingSelector(availSlicesGPUDevClass.Driver,
		availSlicesGPUDevClass.Devices, selectors)
	if int64(len(selectedDevices)) < count {
		return false
	}
	consumedSlicesGPUDevClass := slicesConsumed[devClass]
	consumedSlicesGPUDevClass.Devices = append(consumedSlicesGPUDevClass.Devices, selectedDevices[:count]...)
	slicesConsumed[devClass] = consumedSlicesGPUDevClass
	subtractSlices(availableSlices, slicesConsumed)
	return true
}

// draRequestOutcome is the result of checking one DRA (sub)request against available slices.
type draRequestOutcome int

const (
	draRequestSatisfied    draRequestOutcome = iota // capacity checked and available; devices consumed
	draRequestUnsatisfied                           // capacity checked and unavailable
	draRequestIgnored                               // accepted without checking capacity
	draRequestUnknownClass                          // device class unknown to Nova; treated as unavailable
)

// canSlicesHandleAllRequest determines if an AllocationMode=All request -- for every devClass device
// matching selectors -- can be satisfied by availSlices, and if so, consumes those devices. Like the DRA
// allocator, it requires at least one matching device, and fails if any matching device in the node's
// capacity (capacitySlices, if known) is already allocated or consumed. Since each replica takes all of
// them, at most one replica fits.
//
// A claim that may already be allocated (mayBeAllocated) -- a shared ResourceClaim, or a claim of a pod
// already placed (PodClaims.Placed) -- may hold the matching devices itself, which Nova can't tell (see
// canNodeHostClaims). So it only needs a matching device on the node, available or in
// use, and takes those available.
func canSlicesHandleAllRequest(
	availSlices, slicesConsumed, capacitySlices map[string]resourcev1.ResourceSliceSpec,
	devClass string,
	replicas int32,
	selectors []resourcev1.DeviceSelector,
	mayBeAllocated bool,
) bool {
	if replicas > 1 {
		return false
	}
	if replicas <= 0 {
		return true // nothing to allocate, like an ExactCount request for 0 replicas
	}
	availForClass := availSlices[devClass]
	selectedDevices := GetDevicesMatchingSelector(availForClass.Driver, availForClass.Devices, selectors)
	capForClass, capacityKnown := capacitySlices[devClass]
	switch {
	case mayBeAllocated && capacityKnown:
		if len(GetDevicesMatchingSelector(capForClass.Driver, capForClass.Devices, selectors)) == 0 {
			return false
		}
	case len(selectedDevices) == 0:
		return false
	case capacityKnown:
		// Devices in capacity but not available are in use; fail if any of them matches. Selectors are only
		// evaluated on those, which are usually few or none.
		inUse := excludeDevicesByName(capForClass.Devices, availForClass.Devices)
		if len(inUse) > 0 && len(GetDevicesMatchingSelector(capForClass.Driver, inUse, selectors)) > 0 {
			return false
		}
	}
	consumed := slicesConsumed[devClass]
	consumed.Devices = append(consumed.Devices, selectedDevices...)
	slicesConsumed[devClass] = consumed
	subtractSlices(availSlices, slicesConsumed)
	return true
}

// checkDeviceRequest checks one DRA request or FirstAvailable subrequest, for count devices of devClass
// (per replica) allocated per allocationMode, against availSlices, consuming the devices it takes into
// slicesConsumed. An adminAccess request is checked by checkAdminAccessRequest instead.
func checkDeviceRequest(
	availSlices, slicesConsumed, capacitySlices map[string]resourcev1.ResourceSliceSpec,
	devClass string,
	allocationMode resourcev1.DeviceAllocationMode,
	count int64,
	replicas int32,
	selectors []resourcev1.DeviceSelector,
	adminAccess, mayBeAllocated bool,
) draRequestOutcome {
	if !isSupportedDeviceClass(devClass) {
		if isIgnoredDeviceClass(devClass) {
			klog.V(4).Infof("ignoring request for device class %s, which is configured to be ignored", devClass)
			return draRequestIgnored
		}
		return draRequestUnknownClass
	}
	if adminAccess {
		return checkAdminAccessRequest(availSlices, capacitySlices, devClass, allocationMode, count, selectors)
	}

	var satisfied bool
	switch allocationMode {
	case resourcev1.DeviceAllocationModeExactCount:
		satisfied = canSlicesHandleRequestSpecifications(
			availSlices, slicesConsumed, count*int64(replicas), devClass, selectors)
	case resourcev1.DeviceAllocationModeAll:
		satisfied = canSlicesHandleAllRequest(
			availSlices, slicesConsumed, capacitySlices, devClass, replicas, selectors, mayBeAllocated)
	default:
		// Nova can't check capacity for this allocation mode, but it needs at least one device of the class.
		if len(availSlices[devClass].Devices) == 0 {
			return draRequestUnsatisfied
		}
		warnDRARateLimited(devClass+"/"+string(allocationMode),
			"ignoring requests for device class %s with allocation mode %q unsupported by Nova", devClass, allocationMode)
		return draRequestIgnored
	}
	if !satisfied {
		return draRequestUnsatisfied
	}
	return draRequestSatisfied
}

// checkAdminAccessRequest checks an adminAccess request for devClass devices. Admin access doesn't take
// devices exclusively -- it can be granted devices already allocated to other claims, and other claims can be
// allocated devices it holds -- so it only needs enough matching devices on the node, in use or not, and
// consumes none. That is count of them for ExactCount (shared by all replicas), and at least one otherwise.
func checkAdminAccessRequest(
	availSlices, capacitySlices map[string]resourcev1.ResourceSliceSpec,
	devClass string,
	allocationMode resourcev1.DeviceAllocationMode,
	count int64,
	selectors []resourcev1.DeviceSelector,
) draRequestOutcome {
	devices, ok := capacitySlices[devClass]
	if !ok {
		devices = availSlices[devClass]
	}
	needed := int64(1)
	if allocationMode == resourcev1.DeviceAllocationModeExactCount {
		needed = count
	}
	if int64(len(GetDevicesMatchingSelector(devices.Driver, devices.Devices, selectors))) < needed {
		return draRequestUnsatisfied
	}
	return draRequestSatisfied
}

// Determine if the DRA request w/specified replicas count can be satisfied by availSlices, and if so,
// update slicesConsumed to reflect the slices from availSlices to be consumed by the request and count.
// Requests for device classes Nova does not know are treated as unsatisfiable, unless configured to be
// ignored (see SetIgnoredDRADeviceClasses). Ignored requests, and requests for a known device class
// using an allocation mode Nova does not support, are treated as satisfied, so Nova may choose a cluster
// which cannot satisfy them; in that case, Nova reschedule is triggered.
func canSlicesHandleRequest(
	availSlices, slicesConsumed, capacitySlices map[string]resourcev1.ResourceSliceSpec,
	request resourcev1.DeviceRequest,
	replicas int32,
	mayBeAllocated bool,
) bool {
	if request.Exactly != nil {
		switch checkDeviceRequest(
			availSlices, slicesConsumed, capacitySlices, request.Exactly.DeviceClassName, request.Exactly.AllocationMode,
			request.Exactly.Count, replicas, request.Exactly.Selectors, ptr.Deref(request.Exactly.AdminAccess, false),
			mayBeAllocated) {
		case draRequestUnsatisfied:
			return false
		case draRequestUnknownClass:
			warnUnknownDeviceClass(request.Exactly.DeviceClassName)
			return false
		}
	} else if len(request.FirstAvailable) > 0 {
		// Like the DRA allocator, take the first subrequest that can be satisfied. An ignored subrequest
		// is assumed to be satisfiable, so later subrequests are not considered and consume no devices.
		var unknownClasses []string
		anyUnsatisfied := false
		for _, subrequest := range request.FirstAvailable {
			switch checkDeviceRequest(
				availSlices, slicesConsumed, capacitySlices, subrequest.DeviceClassName, subrequest.AllocationMode,
				subrequest.Count, replicas, subrequest.Selectors, false, mayBeAllocated) {
			case draRequestSatisfied, draRequestIgnored:
				return true
			case draRequestUnsatisfied:
				anyUnsatisfied = true
			case draRequestUnknownClass:
				unknownClasses = append(unknownClasses, subrequest.DeviceClassName)
			}
		}
		// The unknown classes make the request unplaceable only if it has no subrequest Nova can check; otherwise
		// it may be satisfied elsewhere, so they aren't to blame.
		if !anyUnsatisfied {
			for _, devClass := range unknownClasses {
				warnUnknownDeviceClass(devClass)
			}
		}
		return false
	}
	return true
}

// getDeviceAttributeValue returns a canonical string representation of device's value for the given
// (possibly domain-qualified) attribute name, and whether device has that attribute set. Unqualified
// attribute names in a Device's Attributes map are implicitly in the ResourceSlice driver's own domain
// (see resourcev1.QualifiedName docs), so a fully-qualified name is also looked up by its bare
// identifier when the qualified form isn't found.
func getDeviceAttributeValue(device resourcev1.Device, attrName resourcev1.FullyQualifiedName) (string, bool) {
	name := string(attrName)
	attr, ok := device.Attributes[resourcev1.QualifiedName(name)]
	if !ok {
		if idx := strings.LastIndex(name, "/"); idx >= 0 {
			attr, ok = device.Attributes[resourcev1.QualifiedName(name[idx+1:])]
		}
	}
	if !ok {
		return "", false
	}
	switch {
	case attr.StringValue != nil:
		return "s:" + *attr.StringValue, true
	case attr.IntValue != nil:
		return "i:" + strconv.FormatInt(*attr.IntValue, 10), true
	case attr.BoolValue != nil:
		return "b:" + strconv.FormatBool(*attr.BoolValue), true
	case attr.VersionValue != nil:
		return "v:" + *attr.VersionValue, true
	}
	return "", false
}

func filterDevicesByAttributeValue(
	devices []resourcev1.Device, attrName resourcev1.FullyQualifiedName, value string,
) []resourcev1.Device {
	filtered := make([]resourcev1.Device, 0, len(devices))
	for _, device := range devices {
		if v, ok := getDeviceAttributeValue(device, attrName); ok && v == value {
			filtered = append(filtered, device)
		}
	}
	return filtered
}

func excludeDevicesByName(devices, exclude []resourcev1.Device) []resourcev1.Device {
	if len(exclude) == 0 {
		return devices
	}
	excludedNames := make(map[string]struct{}, len(exclude))
	for _, device := range exclude {
		excludedNames[device.Name] = struct{}{}
	}
	filtered := make([]resourcev1.Device, 0, len(devices))
	for _, device := range devices {
		if _, ok := excludedNames[device.Name]; !ok {
			filtered = append(filtered, device)
		}
	}
	return filtered
}

// constraintGroup is a single MatchAttribute DeviceConstraint resolved to the plain ExactCount/Exactly
// requests it applies to.
type constraintGroup struct {
	matchAttribute resourcev1.FullyQualifiedName
	requests       []resourcev1.DeviceRequest
}

// requestConstraintComponent is a maximal set of requests tied together by one or more MatchAttribute
// constraints that reference overlapping requests (directly or transitively), together with those
// constraints. It corresponds to one connected component of the requests-share-a-constraint graph. See
// groupConstraintGroupsIntoComponents.
type requestConstraintComponent struct {
	requests []resourcev1.DeviceRequest
	groups   []constraintGroup
}

// groupConstraintGroupsIntoComponents merges constraintGroups that share any request (directly, or
// transitively through a chain of shared requests) into components. This is required for correctness:
// two or more MatchAttribute constraints on the same (or overlapping) requests -- e.g. requiring a set
// of GPUs to share both an NVLink domain and a driver version -- must be satisfied by a single, common
// choice of devices, not by resolving each constraint independently against whatever devices the
// previous constraint happened to leave available (which would starve later constraints and/or consume
// more physical devices than the claim actually needs). Component and per-component request order
// follows first appearance in groups, for deterministic output.
func groupConstraintGroupsIntoComponents(groups []constraintGroup) []requestConstraintComponent {
	parent := make(map[string]string)
	var find func(string) string
	find = func(name string) string {
		p, ok := parent[name]
		if !ok {
			parent[name] = name
			return name
		}
		if p != name {
			p = find(p)
			parent[name] = p
		}
		return p
	}
	union := func(a, b string) {
		ra, rb := find(a), find(b)
		if ra != rb {
			parent[ra] = rb
		}
	}

	for _, group := range groups {
		find(group.requests[0].Name)
		for _, request := range group.requests[1:] {
			union(group.requests[0].Name, request.Name)
		}
	}

	componentByRoot := make(map[string]*requestConstraintComponent, len(groups))
	var order []string
	seenRequest := make(map[string]struct{}, len(groups))
	for _, group := range groups {
		root := find(group.requests[0].Name)
		component, ok := componentByRoot[root]
		if !ok {
			component = &requestConstraintComponent{}
			componentByRoot[root] = component
			order = append(order, root)
		}
		for _, request := range group.requests {
			if _, dup := seenRequest[request.Name]; !dup {
				component.requests = append(component.requests, request)
				seenRequest[request.Name] = struct{}{}
			}
		}
		component.groups = append(component.groups, group)
	}

	result := make([]requestConstraintComponent, 0, len(order))
	for _, root := range order {
		result = append(result, *componentByRoot[root])
	}
	return result
}

// deviceCandidates is the devices eligible for one DeviceRequest -- i.e. matching its selectors --
// before any MatchAttribute filtering, plus its device class and replica-adjusted count.
type deviceCandidates struct {
	devClass string
	count    int64
	devices  []resourcev1.Device
}

// buildDeviceCandidates resolves, for each of requests, the devices in availSlices matching its
// selectors. Returns ok=false if any request's device class has no available slice.
func buildDeviceCandidates(
	availSlices map[string]resourcev1.ResourceSliceSpec, requests []resourcev1.DeviceRequest, replicas int32,
) (map[string]deviceCandidates, bool) {
	candidates := make(map[string]deviceCandidates, len(requests))
	for _, request := range requests {
		availForClass, ok := availSlices[request.Exactly.DeviceClassName]
		if !ok {
			return nil, false
		}
		selected := GetDevicesMatchingSelector(availForClass.Driver, availForClass.Devices, request.Exactly.Selectors)
		candidates[request.Name] = deviceCandidates{
			devClass: request.Exactly.DeviceClassName,
			count:    request.Exactly.Count * int64(replicas),
			devices:  selected,
		}
	}
	return candidates, true
}

// groupCommonValues returns, in deterministic order, the values of group.matchAttribute shared by at
// least one candidate device of every request in group.
func groupCommonValues(candidates map[string]deviceCandidates, group constraintGroup) []string {
	var commonValues map[string]struct{}
	for _, request := range group.requests {
		values := make(map[string]struct{}, len(candidates[request.Name].devices))
		for _, device := range candidates[request.Name].devices {
			if v, ok := getDeviceAttributeValue(device, group.matchAttribute); ok {
				values[v] = struct{}{}
			}
		}
		if commonValues == nil {
			commonValues = values
		} else {
			for v := range commonValues {
				if _, ok := values[v]; !ok {
					delete(commonValues, v)
				}
			}
		}
	}
	sortedValues := make([]string, 0, len(commonValues))
	for v := range commonValues {
		sortedValues = append(sortedValues, v)
	}
	sort.Strings(sortedValues)
	return sortedValues
}

func groupIncludesRequest(group constraintGroup, name string) bool {
	for _, request := range group.requests {
		if request.Name == name {
			return true
		}
	}
	return false
}

// commitComponentAssignment checks whether assignment (one matchAttribute value per component.groups,
// same order) can be realized -- i.e. whether, for every request in component.requests, enough distinct
// devices match every group that references it at its assigned value -- and if so consumes the chosen
// devices from availSlices/slicesConsumed and returns true.
func commitComponentAssignment(
	availSlices, slicesConsumed map[string]resourcev1.ResourceSliceSpec,
	component requestConstraintComponent, candidates map[string]deviceCandidates, assignment []string,
) bool {
	tentativelyConsumed := make(map[string][]resourcev1.Device, len(component.requests))
	for _, request := range component.requests {
		cand := candidates[request.Name]
		eligible := cand.devices
		for i, group := range component.groups {
			if groupIncludesRequest(group, request.Name) {
				eligible = filterDevicesByAttributeValue(eligible, group.matchAttribute, assignment[i])
			}
		}
		eligible = excludeDevicesByName(eligible, tentativelyConsumed[cand.devClass])
		if int64(len(eligible)) < cand.count {
			return false
		}
		tentativelyConsumed[cand.devClass] = append(tentativelyConsumed[cand.devClass], eligible[:cand.count]...)
	}

	for devClass, devices := range tentativelyConsumed {
		consumed := slicesConsumed[devClass]
		consumed.Devices = append(consumed.Devices, devices...)
		slicesConsumed[devClass] = consumed
	}
	subtractSlices(availSlices, slicesConsumed)
	return true
}

// tryComponentAssignment recursively tries every combination of values (one per component.groups[i],
// drawn from valueOptions[i]) until commitComponentAssignment succeeds for one, or every combination
// has been exhausted. No devices are consumed for a combination that turns out not to be realizable, so
// failed attempts never affect later ones.
func tryComponentAssignment(
	availSlices, slicesConsumed map[string]resourcev1.ResourceSliceSpec,
	component requestConstraintComponent, candidates map[string]deviceCandidates,
	valueOptions [][]string, assignment []string, groupIdx int,
) bool {
	if groupIdx == len(component.groups) {
		return commitComponentAssignment(availSlices, slicesConsumed, component, candidates, assignment)
	}
	for _, value := range valueOptions[groupIdx] {
		assignment[groupIdx] = value
		if tryComponentAssignment(
			availSlices, slicesConsumed, component, candidates, valueOptions, assignment, groupIdx+1,
		) {
			return true
		}
	}
	return false
}

// canComponentSatisfyMatchAttributes determines if component -- a set of requests tied together by one
// or more overlapping MatchAttribute constraints (see groupConstraintGroupsIntoComponents) -- can be
// satisfied by availSlices, honoring every constraint in the component jointly against a single choice
// of devices. If satisfiable, consumes the chosen devices from availSlices/slicesConsumed and returns
// true.
func canComponentSatisfyMatchAttributes(
	availSlices, slicesConsumed map[string]resourcev1.ResourceSliceSpec,
	component requestConstraintComponent, replicas int32,
) bool {
	candidates, ok := buildDeviceCandidates(availSlices, component.requests, replicas)
	if !ok {
		return false
	}

	valueOptions := make([][]string, len(component.groups))
	for i, group := range component.groups {
		values := groupCommonValues(candidates, group)
		if len(values) == 0 {
			return false
		}
		valueOptions[i] = values
	}

	assignment := make([]string, len(component.groups))
	return tryComponentAssignment(availSlices, slicesConsumed, component, candidates, valueOptions, assignment, 0)
}

// resolveMatchAttributeConstraintGroup returns the requests referenced by constraint (all requests in
// the claim, if constraint.Requests is empty), or ok=false if the group includes a request Nova cannot
// enforce a MatchAttribute constraint against (anything but a plain ExactCount/Exactly request for a
// device class Nova supports).
func resolveMatchAttributeConstraintGroup(
	requests []resourcev1.DeviceRequest, constraint resourcev1.DeviceConstraint,
) ([]resourcev1.DeviceRequest, bool) {
	requestsByName := make(map[string]resourcev1.DeviceRequest, len(requests))
	for _, request := range requests {
		requestsByName[request.Name] = request
	}

	names := constraint.Requests
	if len(names) == 0 {
		names = make([]string, 0, len(requests))
		for _, request := range requests {
			names = append(names, request.Name)
		}
	}

	group := make([]resourcev1.DeviceRequest, 0, len(names))
	seen := make(map[string]struct{}, len(names))
	for _, name := range names {
		// References to subrequests use "<main request>/<subrequest>"; Nova only enforces
		// MatchAttribute constraints against plain Exactly requests, so any subrequest reference
		// (i.e. a FirstAvailable request) makes the whole constraint unsupported.
		if strings.Contains(name, "/") {
			return nil, false
		}
		if _, dup := seen[name]; dup {
			continue
		}
		seen[name] = struct{}{}
		request, ok := requestsByName[name]
		if !ok || request.Exactly == nil || request.Exactly.AllocationMode != resourcev1.DeviceAllocationModeExactCount ||
			ptr.Deref(request.Exactly.AdminAccess, false) ||
			!isSupportedDeviceClass(request.Exactly.DeviceClassName) {
			return nil, false
		}
		group = append(group, request)
	}
	return group, true
}

// canDeviceRequestsHandleConstraints determines if requests (with any DeviceConstraints from the same
// resource claim or claim template) can be satisfied by availSlices, honoring MatchAttribute
// constraints so that e.g. a set of GPUs requested together can be required to share an NVLink/NVSwitch
// topology attribute. Multiple MatchAttribute constraints referencing overlapping requests (e.g. the
// same GPUs required to share both an NVLink domain and a driver version) are resolved jointly, via
// groupConstraintGroupsIntoComponents/canComponentSatisfyMatchAttributes, rather than independently one
// constraint at a time -- resolving them independently would let an earlier constraint's chosen devices
// reduce the pool a later, overlapping constraint draws from, causing false negatives or
// over-consumption of devices the claim doesn't actually need. Constraints Nova cannot enforce (anything
// but MatchAttribute, or referencing a request Nova doesn't otherwise support) are logged and skipped,
// matching Nova's existing best-effort handling of DRA features it doesn't fully support.
func canDeviceRequestsHandleConstraints(
	availSlices, slicesConsumed, capacitySlices map[string]resourcev1.ResourceSliceSpec,
	requests []resourcev1.DeviceRequest,
	constraints []resourcev1.DeviceConstraint,
	replicas int32,
	mayBeAllocated bool,
) bool {
	var groups []constraintGroup
	for _, constraint := range constraints {
		if constraint.MatchAttribute == nil {
			warnDRARateLimited("constraint/not-match-attribute",
				"ignoring device constraint unsupported by Nova (only matchAttribute constraints are supported): %+v",
				constraint)
			continue
		}
		group, ok := resolveMatchAttributeConstraintGroup(requests, constraint)
		if !ok {
			warnDRARateLimited("constraint/unsupported-request",
				"ignoring device constraint referencing a request unsupported by Nova: %+v", constraint)
			continue
		}
		if len(group) == 0 {
			warnDRARateLimited("constraint/no-requests", "ignoring device constraint referencing no requests: %+v", constraint)
			continue
		}
		groups = append(groups, constraintGroup{matchAttribute: *constraint.MatchAttribute, requests: group})
	}

	constraintHandled := make(map[string]struct{}, len(requests))
	for _, component := range groupConstraintGroupsIntoComponents(groups) {
		if !canComponentSatisfyMatchAttributes(availSlices, slicesConsumed, component, replicas) {
			klog.V(4).Infof("cannot handle constraints component %v", component)
			return false
		}
		klog.V(4).Infof("can handle constraints component %v", component)
		for _, request := range component.requests {
			constraintHandled[request.Name] = struct{}{}
		}
	}

	for _, request := range requests {
		if _, ok := constraintHandled[request.Name]; ok {
			continue
		}
		if !canSlicesHandleRequest(availSlices, slicesConsumed, capacitySlices, request, replicas, mayBeAllocated) {
			klog.V(4).Infof("cannot handle request %v replicas %d", request, replicas)
			return false
		}
	}
	klog.V(4).Infof("can handle requests %v and constraints %v replicas %d", requests, constraints, replicas)
	return true
}

// podClaimsNeedDevices reports whether any of podClaims' requests needs devices a node must publish in
// ResourceSlices, i.e. can only be satisfied with a device class Nova checks capacity for. This includes shared
// ResourceClaims already accounted for on another node: a pod using one must run where its devices were
// allocated, so it can't run on a node without slices. Requests for unknown device classes don't count here:
// canNodeHostClaims fails them anyway, warning why.
func podClaimsNeedDevices(podClaims *PodClaims) bool {
	for _, template := range podClaims.ResClaimTemplates {
		if deviceRequestsNeedDevices(template.Spec.Spec.Devices.Requests) {
			return true
		}
	}
	for _, claim := range podClaims.ResClaims {
		if deviceRequestsNeedDevices(claim.Spec.Devices.Requests) {
			return true
		}
	}
	return false
}

// deviceRequestClasses returns the device classes request may be satisfied with: its Exactly request's, or
// each of its FirstAvailable subrequests'.
func deviceRequestClasses(request resourcev1.DeviceRequest) []string {
	if request.Exactly != nil {
		return []string{request.Exactly.DeviceClassName}
	}
	classes := make([]string, 0, len(request.FirstAvailable))
	for _, subrequest := range request.FirstAvailable {
		classes = append(classes, subrequest.DeviceClassName)
	}
	return classes
}

func deviceRequestsNeedDevices(requests []resourcev1.DeviceRequest) bool {
	for _, request := range requests {
		// A request can be satisfied without devices if it can be with any of its classes.
		classes := deviceRequestClasses(request)
		if len(classes) > 0 && !slices.ContainsFunc(classes, func(c string) bool { return !isSupportedDeviceClass(c) }) {
			return true
		}
	}
	return false
}

func canNodeHostClaims(
	availableSlices, capacitySlices map[string]resourcev1.ResourceSliceSpec,
	podClaims *PodClaims,
	replicas int32,
	handledResClaims map[string]struct{},
) (bool, map[string]resourcev1.ResourceSliceSpec, map[string]struct{}) {
	if podClaims == nil {
		return true, nil, nil
	}
	if podClaims.Unresolved > 0 {
		return false, nil, nil
	}

	// Initialize slicesConsumed to match availableSlices, but with zero-length device lists.
	// Clone availableSlices to allow checking for multiple claim requests
	slicesConsumed := make(map[string]resourcev1.ResourceSliceSpec, len(availableSlices))
	availSlicesClone := make(map[string]resourcev1.ResourceSliceSpec, len(availableSlices))
	for sliceDevClass, sliceResourceSliceSpec := range availableSlices {
		emptySliceResourceSliceSpec := sliceResourceSliceSpec.DeepCopy()
		emptySliceResourceSliceSpec.Devices = emptySliceResourceSliceSpec.Devices[:0]
		slicesConsumed[sliceDevClass] = *emptySliceResourceSliceSpec
		availSlicesClone[sliceDevClass] = *sliceResourceSliceSpec.DeepCopy()
	}

	// Update slicesConsumed with devices that match the pod's resource claim templates
	for _, resClaimTemplate := range podClaims.ResClaimTemplates {
		if !canDeviceRequestsHandleConstraints(availSlicesClone, slicesConsumed, capacitySlices,
			resClaimTemplate.Spec.Spec.Devices.Requests, resClaimTemplate.Spec.Spec.Devices.Constraints, replicas,
			podClaims.Placed) {
			return false, nil, nil
		}
	}

	// Limitation: Nova doesn't know whether a shared ResourceClaim is already allocated on the cluster being
	// checked, e.g. when checking whether new members of a placed group fit on its current cluster. An ExactCount
	// request is evaluated as if its devices were yet to be allocated, so there it needs devices beyond those it
	// already holds. An AllocationMode=All request only needs a matching device on the node, in use or not, since
	// the devices in use may be its own (see canSlicesHandleAllRequest). Doing better would need claims'
	// allocation status (and on which cluster) on the control plane; on any other cluster, they would need
	// allocating anew.
	newHandledResClaims := make(map[string]struct{}, len(podClaims.ResClaims))
	for _, resClaim := range podClaims.ResClaims {

		resClaimID := resClaim.Namespace + ":" + resClaim.Name
		if _, ok := handledResClaims[resClaimID]; ok {
			continue
		}
		if _, ok := newHandledResClaims[resClaimID]; ok {
			continue
		}

		if len(resClaim.Spec.Devices.Requests) == 0 {
			continue
		}

		// Set replicas to 1, since resourceClaims are shared across pods
		if !canDeviceRequestsHandleConstraints(availSlicesClone, slicesConsumed, capacitySlices,
			resClaim.Spec.Devices.Requests, resClaim.Spec.Devices.Constraints, 1, true) {
			return false, nil, nil
		}
		newHandledResClaims[resClaimID] = struct{}{}
	}

	return true, slicesConsumed, newHandledResClaims
}

// Returns count of replicas that can be hosted on node and the resources consumed by those replicas.
//
//nolint:cyclop
func canNodeHostPods(
	podReq *PodRequest, resource *NodeResource, handledResClaims map[string]struct{},
) (canHostReplicas int32, consumedResources ConsumedResources) {
	podReqName := podReq.Name
	spec := podReq.PodSpec
	replicas := podReq.Replicas

	// Checking slices against claims from one pod replica
	enoughSlices := true
	if podReq.Claims != nil {
		// A node with no slices can still host pods whose claims are all ignored (e.g. ComputeDomain channels).
		if len(resource.slicesSpecs) == 0 && podClaimsNeedDevices(podReq.Claims) {
			klog.V(4).Infof("no pod %s replicas fit on node %s: no slices for claims", podReqName, resource.name)
			return 0, consumedResources
		}
		enoughSlices, _, _ = canNodeHostClaims(resource.slicesSpecs, resource.capacitySlicesSpecs, podReq.Claims, 1, handledResClaims)
	}

	reqs, limits := PodRequestsAndLimits(spec)
	// check GPU
	enoughGpuNvidia := true
	enoughGpuAmd := true
	reqGpuNvidia := int64(0)
	if gpuNvidiaLimit, ok := limits[kubernetes.NvidiaGPULabel]; ok && gpuNvidiaLimit.Value() > 0 {
		if resource.gpuNvidia == 0 {
			klog.V(4).Infof("no pod %s replicas fit on node %s: no NVIDIA gpus", podReqName, resource.name)
			return 0, consumedResources
		}
		reqGpuNvidia = gpuNvidiaLimit.Value()
		enoughGpuNvidia = reqGpuNvidia <= resource.gpuNvidia
	}
	reqGpuAmd := int64(0)
	if gpuAmdLimit, ok := limits[kubernetes.AmdGPULabel]; ok && gpuAmdLimit.Value() > 0 {
		if resource.gpuAmd == 0 {
			klog.V(4).Infof("no pod %s replicas fit on node %s: no AMD gpus", podReqName, resource.name)
			return 0, consumedResources
		}
		reqGpuAmd = gpuAmdLimit.Value()
		enoughGpuAmd = reqGpuAmd <= resource.gpuAmd
	}

	// check MIG resources (nvidia.com/mig-*)
	reqMIG := make(map[string]int64, len(limits))
	for resourceName, quantity := range limits {
		if !kubernetes.IsMIGResource(string(resourceName)) || quantity.Value() == 0 {
			continue
		}
		available := resource.migResources[string(resourceName)]
		if available == 0 {
			klog.V(4).Infof("no pod %s replicas fit on node %s: no MIG resource %s", podReqName, resource.name, resourceName)
			return 0, consumedResources
		}
		reqMIG[string(resourceName)] = quantity.Value()
	}

	reqCpu := reqs[corev1.ResourceCPU].DeepCopy()
	reqMem := reqs[corev1.ResourceMemory].DeepCopy()
	enoughCpu := reqCpu.MilliValue() <= resource.cpu
	enoughMemory := reqMem.Value() <= resource.mem
	enoughMIG := true
	for res, req := range reqMIG {
		if req > resource.migResources[res] {
			enoughMIG = false
			break
		}
	}
	if !enoughCpu || !enoughMemory || !enoughGpuNvidia || !enoughGpuAmd || !enoughMIG || !enoughSlices {
		klog.V(4).Infof(
			"no pod %s replicas fit on node %s: enoughCpu=%v (%v<=%v), enoughMemory=%v (%v<=%v), enoughGpuNvidia=%v, enoughGpuAmd=%v, enoughMIG=%v, enoughSlices=%v",
			podReqName, resource.name,
			enoughCpu, reqCpu.MilliValue(), resource.cpu,
			enoughMemory, reqMem.Value(), resource.mem,
			enoughGpuNvidia, enoughGpuAmd, enoughMIG, enoughSlices)
		return 0, consumedResources
	} else {
		canHostReplicas = 1.
	}

	for canHostReplicas <= replicas {
		enoughCpu := reqCpu.MilliValue()*int64(canHostReplicas) <= resource.cpu
		enoughMemory := reqMem.Value()*int64(canHostReplicas) <= resource.mem
		enoughGpuNvidia := reqGpuNvidia*int64(canHostReplicas) <= resource.gpuNvidia
		enoughGpuAmd := reqGpuAmd*int64(canHostReplicas) <= resource.gpuAmd
		enoughMIG := true
		for res, req := range reqMIG {
			if req*int64(canHostReplicas) > resource.migResources[res] {
				enoughMIG = false
				break
			}
		}
		enoughSlices, _, _ = canNodeHostClaims(resource.slicesSpecs, resource.capacitySlicesSpecs, podReq.Claims, canHostReplicas, handledResClaims)
		if enoughCpu && enoughMemory && enoughGpuNvidia && enoughGpuAmd && enoughMIG && enoughSlices {
			canHostReplicas++
		} else {
			canHostReplicas--
			break
		}
	}

	finalReplicas := replicas
	if canHostReplicas <= replicas {
		finalReplicas = canHostReplicas
	}
	consumedResources.cpu = int64(finalReplicas) * reqCpu.MilliValue()
	consumedResources.mem = int64(finalReplicas) * reqMem.Value()
	consumedResources.gpuNvidia = int64(finalReplicas) * reqGpuNvidia
	consumedResources.gpuAmd = int64(finalReplicas) * reqGpuAmd
	consumedResources.mig = make(map[string]int64, len(reqMIG))
	for res, req := range reqMIG {
		consumedResources.mig[res] = int64(finalReplicas) * req
	}
	_, consumedResources.slices, consumedResources.resClaims = canNodeHostClaims(resource.slicesSpecs, resource.capacitySlicesSpecs, podReq.Claims, finalReplicas, handledResClaims)
	return finalReplicas, consumedResources
}
