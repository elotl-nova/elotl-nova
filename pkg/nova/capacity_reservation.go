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
	"maps"
	"slices"
	"sync"
	"time"

	resourcev1 "k8s.io/api/resource/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/klog/v2"

	"github.com/elotl-nova/elotl-nova/pkg/apis/cluster/v1alpha1"
	policyv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/policy/v1alpha1"
)

// DefaultCapacityReservationTTL is how long capacity-based group placement reserves a newly placed group's
// resources on its target cluster(s); 0s disables reservations.  It covers the window from a capacity-based
// placement decision until the target cluster's agent reports AvailableResources reflecting the placed pods: agent
// sync of the objects, workload controllers creating the pods, kube-scheduler binding them, and the agent's next
// full reconcile (fullReconcileInterval), plus margin.
//
// This is the default of the scheduler's --capacity-reservation-ttl option and of the scheduler Helm chart's
// scheduler.capacityReservationTTL value; both are documented in
// docs/concepts/placement-behavior/grouping-and-co-location.md.  Keep them in sync.
const DefaultCapacityReservationTTL = 90 * time.Second

// CapacityReservations tracks capacity the control plane has committed to schedule groups on target clusters
// that the clusters' reported AvailableResources may not yet reflect.  Agents only count pods bound to nodes,
// and only report on each full reconcile, so without reservations, groups placed in quick succession all see
// the same stale availability and can over-commit a cluster.  Reservations are released when they expire,
// when their group is re-placed, or when their group is deleted.
//
// A nil *CapacityReservations is valid and reserves nothing.
type CapacityReservations struct {
	mu      sync.Mutex
	ttl     time.Duration
	now     func() time.Time
	byGroup map[string][]capacityReservation
}

type capacityReservation struct {
	cluster string
	podReqs []*PodRequest
	expires time.Time
}

// NewCapacityReservations returns a reservation tracker whose reservations expire after ttl, or nil
// (reservations disabled) if ttl <= 0.  DefaultCapacityReservationTTL is the ttl the scheduler uses by default.
func NewCapacityReservations(ttl time.Duration) *CapacityReservations {
	if ttl <= 0 {
		return nil
	}
	return &CapacityReservations{
		ttl:     ttl,
		now:     time.Now,
		byGroup: make(map[string][]capacityReservation),
	}
}

func capacityReservationKey(group *policyv1alpha1.ScheduleGroup) string {
	return types.NamespacedName{Namespace: group.GetNamespace(), Name: group.GetName()}.String()
}

// Replace drops the reservations held by group on clusters other than keepClusters and reserves
// podReqsByCluster for it, in addition to those kept.
func (r *CapacityReservations) Replace(
	group string, keepClusters []string, podReqsByCluster map[string][]*PodRequest,
) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	kept := slices.DeleteFunc(r.byGroup[group], func(res capacityReservation) bool {
		return !slices.Contains(keepClusters, res.cluster)
	})
	if len(kept) == 0 {
		delete(r.byGroup, group)
	} else {
		r.byGroup[group] = kept
	}
	for cluster, podReqs := range podReqsByCluster {
		r.addLocked(group, cluster, podReqs)
	}
}

// Add reserves podReqs on cluster for group, in addition to any reservations the group already holds.
func (r *CapacityReservations) Add(group, cluster string, podReqs []*PodRequest) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.addLocked(group, cluster, podReqs)
}

func (r *CapacityReservations) addLocked(group, cluster string, podReqs []*PodRequest) {
	reserved := make([]*PodRequest, 0, len(podReqs))
	for _, podReq := range podReqs {
		if podReq != nil && podReq.Replicas > 0 {
			reserved = append(reserved, podReq)
		}
	}
	if len(reserved) == 0 {
		return
	}
	klog.V(2).Infof("reserving capacity for %d pod requests of schedule group %s on cluster %s for %s",
		len(reserved), group, cluster, r.ttl)
	r.byGroup[group] = append(r.byGroup[group], capacityReservation{
		cluster: cluster,
		podReqs: DeepCopyPodReqs(reserved),
		expires: r.now().Add(r.ttl),
	})
}

// ReleaseMoved drops, from group's unexpired reservations on cluster, the replicas reserved for its pod requests
// being fit again, refitting, beyond those staying on cluster, by pod request name: those of the group's members
// being moved off cluster.
func (r *CapacityReservations) ReleaseMoved(group, cluster string, refitting, staying map[string]int32) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	reserved := make(map[string]int32)
	for _, res := range r.byGroup[group] {
		if res.cluster == cluster && now.Before(res.expires) {
			for _, podReq := range res.podReqs {
				reserved[podReq.Name] += podReq.Replicas
			}
		}
	}
	moved := make(map[string]int32)
	for name, replicas := range reserved {
		refit := min(replicas, refitting[name])
		if drop := refit - min(refit, staying[name]); drop > 0 {
			moved[name] = drop
		}
	}
	if len(moved) == 0 {
		return
	}
	klog.V(2).Infof("releasing capacity reservations of schedule group %s on cluster %s for members moved off it",
		group, cluster)
	kept := r.byGroup[group][:0]
	for _, res := range r.byGroup[group] {
		if res.cluster == cluster && now.Before(res.expires) {
			if res.podReqs = dropReplicas(res.podReqs, moved); len(res.podReqs) == 0 {
				continue
			}
		}
		kept = append(kept, res)
	}
	if len(kept) == 0 {
		delete(r.byGroup, group)
	} else {
		r.byGroup[group] = kept
	}
}

// dropReplicas returns podReqs less the replicas in drop, by pod request name, omitting those left with none, and
// deducts those dropped from drop.  It modifies podReqs.
func dropReplicas(podReqs []*PodRequest, drop map[string]int32) []*PodRequest {
	kept := podReqs[:0]
	for _, podReq := range podReqs {
		if less := min(podReq.Replicas, drop[podReq.Name]); less > 0 {
			drop[podReq.Name] -= less
			podReq.Replicas -= less
		}
		if podReq.Replicas > 0 {
			kept = append(kept, podReq)
		}
	}
	return kept
}

// Release drops all reservations held by group.
func (r *CapacityReservations) Release(group string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.byGroup[group]; ok {
		klog.V(2).Infof("releasing capacity reservations of schedule group %s", group)
		delete(r.byGroup, group)
	}
}

// reservedUntil returns the latest expiry of group's unexpired reservations on cluster, or the zero time if
// it holds none there.
func (r *CapacityReservations) reservedUntil(group, cluster string) time.Time {
	var until time.Time
	if r == nil {
		return until
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	for _, res := range r.byGroup[group] {
		if res.cluster == cluster && now.Before(res.expires) && res.expires.After(until) {
			until = res.expires
		}
	}
	return until
}

// timeUntil returns the duration from now until t, per the reservations' clock.
func (r *CapacityReservations) timeUntil(t time.Time) time.Duration {
	return t.Sub(r.now())
}

// reservedPodReqs returns copies of the unexpired pod requests reserved on cluster by groups other than
// excludeGroup, pruning expired reservations.
func (r *CapacityReservations) reservedPodReqs(cluster, excludeGroup string) []*PodRequest {
	return r.reserved(cluster, func(group string, podReq *PodRequest) int32 {
		if group == excludeGroup {
			return 0
		}
		return podReq.Replicas
	})
}

// reservedPodReqsRefitting returns copies of the unexpired pod requests reserved on cluster by all groups, pruning
// expired reservations, except that group's own are less refitting, the replicas of group's pod requests being fit
// again, by pod request name, since fitting them again counts them.
func (r *CapacityReservations) reservedPodReqsRefitting(
	cluster, group string, refitting map[string]int32,
) []*PodRequest {
	remaining := maps.Clone(refitting)
	return r.reserved(cluster, func(resGroup string, podReq *PodRequest) int32 {
		if resGroup != group {
			return podReq.Replicas
		}
		less := min(podReq.Replicas, remaining[podReq.Name])
		if less > 0 {
			remaining[podReq.Name] -= less
		}
		return podReq.Replicas - less
	})
}

// reserved returns copies of the unexpired pod requests reserved on cluster, pruning expired reservations, with
// the replicas given by replicas for each, omitting those left with none.
func (r *CapacityReservations) reserved(
	cluster string, replicas func(group string, podReq *PodRequest) int32,
) []*PodRequest {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	var result []*PodRequest
	for group, reservations := range r.byGroup {
		unexpired := reservations[:0]
		for _, res := range reservations {
			if now.Before(res.expires) {
				unexpired = append(unexpired, res)
			}
		}
		if len(unexpired) == 0 {
			delete(r.byGroup, group)
			continue
		}
		r.byGroup[group] = unexpired
		for _, res := range unexpired {
			if res.cluster != cluster {
				continue
			}
			for _, podReq := range DeepCopyPodReqs(res.podReqs) {
				if podReq.Replicas = replicas(group, podReq); podReq.Replicas > 0 {
					result = append(result, podReq)
				}
			}
		}
	}
	return result
}

// availableNodesLessReservations returns cluster's reported available node resources, less the capacity
// reserved on it for schedule groups other than excludeGroup.  The cluster's status is not modified.
func availableNodesLessReservations(
	cluster *v1alpha1.Cluster,
	reservations *CapacityReservations,
	excludeGroup string,
) []*NodeResource {
	return availableNodesLess(cluster, reservations.reservedPodReqs(cluster.GetName(), excludeGroup))
}

// availableNodesLess returns cluster's reported available node resources, less reserved.  Reserved pod requests
// are packed onto the nodes with the same logic used for placement.  The cluster's status is not modified.
func availableNodesLess(cluster *v1alpha1.Cluster, reserved []*PodRequest) []*NodeResource {
	nodes := Transform(cluster.Status.AvailableResources, cluster.Status.NodeTaints, cluster.Status.NodeLabels,
		cloneNodeSlicesSpecs(cluster.Status.AvailableResourceSlicesSpecs), cluster.Status.CapacityResourceSlicesSpecs)
	if len(reserved) == 0 {
		return nodes
	}
	reserved = reservedForPacking(reserved)
	// Pod affinity is not enforced among the reserved pods: it could keep some from being packed, e.g., when
	// replicas pod affinity colocates no longer all fit on one node, leaving their resources counted as available.
	allFit, _ := fitPodsOntoNodes(reserved, nodes, true, false)
	klog.V(3).Infof("subtracted %d reserved pod requests from available resources of cluster %s (all fit: %t)",
		len(reserved), cluster.GetName(), allFit)
	// The packing only estimates which nodes the reserved pods will run on, so do not enforce pod
	// anti-affinity against them; doing so could exclude nodes the pods do not actually occupy.
	for _, node := range nodes {
		node.placedPods = nil
	}
	return nodes
}

// reservedForPacking returns reserved podReqs, with those with DRA claims replaced by copies whose claims are
// marked placed (PodClaims.Placed), since devices their pods hold may already be reported in use, and lack what
// Nova can't check -- claims that couldn't be fetched (PodClaims.Unresolved), or requests for device classes it
// doesn't know. Otherwise, such pods can't be fit, so packing them would leave all of their resources
// unreserved; the uncheckable claims' devices are unknown, so they are the only part not reserved.
func reservedForPacking(podReqs []*PodRequest) []*PodRequest {
	result := podReqs
	cloned := false
	for i, podReq := range podReqs {
		if podReq.Claims == nil {
			continue
		}
		claims := checkableClaims(*podReq.Claims)
		claims.Placed = true
		if !cloned {
			result, cloned = slices.Clone(podReqs), true
		}
		copied := *podReq
		copied.Claims = &claims
		result[i] = &copied
	}
	return result
}

// checkableClaims returns claims without what Nova can't check (see reservedForPacking). claims' templates
// and claims are copied, not modified, where requests are removed.
func checkableClaims(claims PodClaims) PodClaims {
	claims.Unresolved = 0
	templates := slices.Clone(claims.ResClaimTemplates)
	for i := range templates {
		if requests, ok := checkableDeviceRequests(templates[i].Spec.Spec.Devices.Requests); ok {
			templates[i] = *templates[i].DeepCopy()
			templates[i].Spec.Spec.Devices.Requests = requests
		}
	}
	resClaims := slices.Clone(claims.ResClaims)
	for i := range resClaims {
		if requests, ok := checkableDeviceRequests(resClaims[i].Spec.Devices.Requests); ok {
			resClaims[i] = *resClaims[i].DeepCopy()
			resClaims[i].Spec.Devices.Requests = requests
		}
	}
	claims.ResClaimTemplates, claims.ResClaims = templates, resClaims
	return claims
}

// checkableDeviceRequests returns requests without those for device classes Nova doesn't know (FirstAvailable
// requests without such subrequests, or dropped if none remain), and whether any were removed.
func checkableDeviceRequests(requests []resourcev1.DeviceRequest) ([]resourcev1.DeviceRequest, bool) {
	var result []resourcev1.DeviceRequest
	changed := false
	for _, request := range requests {
		if !slices.ContainsFunc(deviceRequestClasses(request), isUnknownDeviceClass) {
			result = append(result, request)
			continue
		}
		changed = true
		if request.Exactly != nil {
			continue
		}
		subrequests := slices.DeleteFunc(slices.Clone(request.FirstAvailable), func(sub resourcev1.DeviceSubRequest) bool {
			return isUnknownDeviceClass(sub.DeviceClassName)
		})
		if len(subrequests) > 0 {
			request.FirstAvailable = subrequests
			result = append(result, request)
		}
	}
	return result, changed
}

// cloneNodeSlicesSpecs copies the outer and per-node slices maps (maps.Clone alone would share the
// inner maps), since FitPodsOntoNodes/subtractSlices reassigns entries in the per-node maps when
// consuming devices. ResourceSliceSpec values are not deep-copied; subtractSlices replaces Devices
// with a new slice rather than modifying it in place.
func cloneNodeSlicesSpecs(
	slicesSpecs map[string]map[string]resourcev1.ResourceSliceSpec,
) map[string]map[string]resourcev1.ResourceSliceSpec {
	if slicesSpecs == nil {
		return nil
	}
	cloned := make(map[string]map[string]resourcev1.ResourceSliceSpec, len(slicesSpecs))
	for node, specs := range slicesSpecs {
		cloned[node] = maps.Clone(specs)
	}
	return cloned
}
