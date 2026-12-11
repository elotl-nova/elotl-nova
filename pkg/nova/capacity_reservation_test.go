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
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	rayv1 "github.com/ray-project/kuberay/ray-operator/apis/ray/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	resourcev1 "k8s.io/api/resource/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/elotl-nova/elotl-nova/pkg/apis/cluster/v1alpha1"
	policyv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/policy/v1alpha1"
	"github.com/elotl-nova/elotl-nova/pkg/kubernetes"
	"k8s.io/utils/ptr"
)

func gpuPodRequest(name string, replicas int32, gpus string) *PodRequest {
	return &PodRequest{
		Name:     name,
		Replicas: replicas,
		PodSpec: &corev1.PodSpec{
			Containers: []corev1.Container{{
				Name: "c",
				Resources: corev1.ResourceRequirements{
					Requests: corev1.ResourceList{
						corev1.ResourceCPU:    resource.MustParse("1"),
						corev1.ResourceMemory: resource.MustParse("1Gi"),
					},
					Limits: corev1.ResourceList{kubernetes.NvidiaGPULabel: resource.MustParse(gpus)},
				},
			}},
		},
	}
}

func newTestCapacityReservations(ttl time.Duration, now *time.Time) *CapacityReservations {
	r := NewCapacityReservations(ttl)
	r.now = func() time.Time { return *now }
	return r
}

func TestCapacityReservations(t *testing.T) {
	now := time.Unix(1000, 0)
	podA := gpuPodRequest("Deployment:a:ns", 1, "1")
	podB := gpuPodRequest("Deployment:b:ns", 2, "1")

	t.Run("disabled when ttl is not positive", func(t *testing.T) {
		r := NewCapacityReservations(0)
		assert.Nil(t, r)
		// nil reservations are a valid no-op
		r.Replace("g", nil, map[string][]*PodRequest{"c1": {podA}})
		r.Add("g", "c1", []*PodRequest{podA})
		r.Release("g")
		assert.Empty(t, r.reservedPodReqs("c1", ""))
	})

	t.Run("reserves per cluster and excludes own group", func(t *testing.T) {
		r := newTestCapacityReservations(time.Minute, &now)
		r.Replace("g1", nil, map[string][]*PodRequest{"c1": {podA}, "c2": {podB}})
		r.Add("g2", "c1", []*PodRequest{podB})

		assert.Len(t, r.reservedPodReqs("c1", ""), 2)
		assert.Len(t, r.reservedPodReqs("c2", ""), 1)
		assert.Empty(t, r.reservedPodReqs("c3", ""))
		c1ExclG1 := r.reservedPodReqs("c1", "g1")
		require.Len(t, c1ExclG1, 1)
		assert.Equal(t, podB.Name, c1ExclG1[0].Name)
	})

	t.Run("refitting excludes own reserved replicas being fit again", func(t *testing.T) {
		r := newTestCapacityReservations(time.Minute, &now)
		r.Add("g1", "c1", []*PodRequest{podA, podB})
		r.Add("g1", "c1", []*PodRequest{gpuPodRequest(podB.Name, 1, "1")})
		r.Add("g2", "c1", []*PodRequest{podA})

		replicas := map[string]int32{}
		for _, podReq := range r.reservedPodReqsRefitting("c1", "g1", map[string]int32{podA.Name: 1, podB.Name: 2}) {
			replicas[podReq.Name] += podReq.Replicas
		}
		// g1's podA and 2 of its 3 podB replicas are fit again; g2's podA is another group's.
		assert.Equal(t, map[string]int32{podA.Name: 1, podB.Name: 1}, replicas)
		assert.Equal(t, int32(2), podB.Replicas)
		assert.Len(t, r.reservedPodReqsRefitting("c1", "g1", nil), 4)
	})

	t.Run("release moved drops reserved replicas fit again but not staying", func(t *testing.T) {
		r := newTestCapacityReservations(time.Minute, &now)
		r.Add("g1", "c1", []*PodRequest{podA, podB})
		r.Add("g1", "c1", []*PodRequest{gpuPodRequest(podB.Name, 1, "1")})
		r.Add("g1", "c2", []*PodRequest{podA})
		r.Add("g2", "c1", []*PodRequest{podA})

		// podA is fit again and moved; 2 of podB's 3 reserved replicas are fit again and 1 of them stays.
		r.ReleaseMoved("g1", "c1", map[string]int32{podA.Name: 1, podB.Name: 2}, map[string]int32{podB.Name: 1})
		replicas := map[string]int32{}
		for _, podReq := range r.reservedPodReqs("c1", "g2") {
			replicas[podReq.Name] += podReq.Replicas
		}
		assert.Equal(t, map[string]int32{podB.Name: 2}, replicas)
		assert.Len(t, r.reservedPodReqs("c2", ""), 1, "other clusters' reservations kept")
		assert.Len(t, r.reservedPodReqs("c1", "g1"), 1, "other groups' reservations kept")
		assert.Equal(t, int32(2), podB.Replicas)

		r.ReleaseMoved("g1", "c1", map[string]int32{podB.Name: 2}, nil)
		assert.Empty(t, r.reservedPodReqs("c1", "g2"))
		r.ReleaseMoved("g1", "c2", map[string]int32{podA.Name: 1}, nil)
		assert.NotContains(t, r.byGroup, "g1")
	})

	t.Run("returns copies", func(t *testing.T) {
		r := newTestCapacityReservations(time.Minute, &now)
		r.Add("g1", "c1", []*PodRequest{podB})
		r.reservedPodReqs("c1", "")[0].Replicas = 0
		assert.Equal(t, int32(2), r.reservedPodReqs("c1", "")[0].Replicas)
		assert.Equal(t, int32(2), podB.Replicas)
	})

	t.Run("skips empty requests", func(t *testing.T) {
		r := newTestCapacityReservations(time.Minute, &now)
		r.Add("g1", "c1", []*PodRequest{nil, gpuPodRequest("Deployment:z:ns", 0, "1")})
		assert.Empty(t, r.byGroup)
	})

	t.Run("replace drops prior reservations", func(t *testing.T) {
		r := newTestCapacityReservations(time.Minute, &now)
		r.Replace("g1", nil, map[string][]*PodRequest{"c1": {podA}})
		r.Replace("g1", nil, map[string][]*PodRequest{"c2": {podA}})
		assert.Empty(t, r.reservedPodReqs("c1", ""))
		assert.Len(t, r.reservedPodReqs("c2", ""), 1)
	})

	t.Run("replace keeps reservations on keep clusters", func(t *testing.T) {
		r := newTestCapacityReservations(time.Minute, &now)
		r.Replace("g1", nil, map[string][]*PodRequest{"c1": {podA}, "c2": {podA}})
		r.Add("g2", "c2", []*PodRequest{podB})
		r.Replace("g1", []string{"c1"}, map[string][]*PodRequest{"c1": {podB}, "c3": {podB}})
		assert.Len(t, r.reservedPodReqs("c1", ""), 2, "kept reservation plus new one")
		c2 := r.reservedPodReqs("c2", "")
		require.Len(t, c2, 1, "dropped on c2, other group's kept")
		assert.Equal(t, podB.Name, c2[0].Name)
		assert.Len(t, r.reservedPodReqs("c3", ""), 1)
	})

	t.Run("replace with nothing kept or added drops group", func(t *testing.T) {
		r := newTestCapacityReservations(time.Minute, &now)
		r.Replace("g1", nil, map[string][]*PodRequest{"c1": {podA}})
		r.Replace("g1", []string{"c2"}, nil)
		assert.NotContains(t, r.byGroup, "g1")
	})

	t.Run("release drops reservations", func(t *testing.T) {
		r := newTestCapacityReservations(time.Minute, &now)
		r.Replace("g1", nil, map[string][]*PodRequest{"c1": {podA}})
		r.Release("g1")
		r.Release("unknown")
		assert.Empty(t, r.reservedPodReqs("c1", ""))
	})

	t.Run("expires reservations independently", func(t *testing.T) {
		clock := now
		r := newTestCapacityReservations(time.Minute, &clock)
		r.Add("g1", "c1", []*PodRequest{podA})
		clock = clock.Add(30 * time.Second)
		r.Add("g1", "c1", []*PodRequest{podB})
		assert.Len(t, r.reservedPodReqs("c1", ""), 2)

		clock = clock.Add(30 * time.Second)
		reserved := r.reservedPodReqs("c1", "")
		require.Len(t, reserved, 1)
		assert.Equal(t, podB.Name, reserved[0].Name)

		clock = clock.Add(30 * time.Second)
		assert.Empty(t, r.reservedPodReqs("c1", ""))
		assert.Empty(t, r.byGroup)
	})
}

func TestCapacityReservationsDefaultTTL(t *testing.T) {
	// The default is user-facing: it is the scheduler's --capacity-reservation-ttl flag default, the chart's
	// scheduler.capacityReservationTTL default, and what
	// docs/concepts/placement-behavior/grouping-and-co-location.md documents.
	require.Equal(t, 90*time.Second, DefaultCapacityReservationTTL)

	clock := time.Unix(1000, 0)
	r := newTestCapacityReservations(DefaultCapacityReservationTTL, &clock)
	require.NotNil(t, r, "the default TTL enables reservations")

	r.Add("g1", "c1", []*PodRequest{gpuPodRequest("Deployment:a:ns", 1, "1")})
	assert.Len(t, r.reservedPodReqs("c1", ""), 1)

	clock = clock.Add(DefaultCapacityReservationTTL - time.Second)
	assert.Len(t, r.reservedPodReqs("c1", ""), 1, "reserved for the whole default TTL")

	clock = clock.Add(time.Second)
	assert.Empty(t, r.reservedPodReqs("c1", ""), "expired at the default TTL")
	assert.Empty(t, r.byGroup)
}

func TestAvailableNodesLessReservations(t *testing.T) {
	now := time.Unix(1000, 0)
	cluster := &v1alpha1.Cluster{
		ObjectMeta: v1.ObjectMeta{Name: "c1"},
		Status: v1alpha1.ClusterStatus{
			AvailableResources: map[string]corev1.ResourceList{
				"node-1": {
					corev1.ResourceCPU:        resource.MustParse("8"),
					corev1.ResourceMemory:     resource.MustParse("32Gi"),
					kubernetes.NvidiaGPULabel: resource.MustParse("4"),
				},
			},
		},
	}
	r := newTestCapacityReservations(time.Minute, &now)
	r.Add("g1", "c1", []*PodRequest{gpuPodRequest("Deployment:a:ns", 3, "1")})

	nodes := availableNodesLessReservations(cluster, r, "")
	require.Len(t, nodes, 1)
	assert.Equal(t, int64(1), nodes[0].gpuNvidia)
	assert.Equal(t, int64(5000), nodes[0].cpu)

	nodes = availableNodesLessReservations(cluster, r, "g1")
	assert.Equal(t, int64(4), nodes[0].gpuNvidia)

	nodes = availableNodesLessReservations(cluster, nil, "")
	assert.Equal(t, int64(4), nodes[0].gpuNvidia)

	// the cluster's reported status is left untouched
	gpus := cluster.Status.AvailableResources["node-1"][kubernetes.NvidiaGPULabel]
	assert.Equal(t, int64(4), gpus.Value())
}

// TestAvailableNodesLessReservationsIgnoresPodAffinity checks that reserved replicas pod affinity would
// colocate are subtracted even when they no longer all fit on one node.
func TestAvailableNodesLessReservationsIgnoresPodAffinity(t *testing.T) {
	available := map[string]corev1.ResourceList{}
	for _, name := range []string{"node-1", "node-2"} {
		available[name] = corev1.ResourceList{
			corev1.ResourceCPU: resource.MustParse("2"), corev1.ResourceMemory: resource.MustParse("64Gi"),
		}
	}
	cluster := &v1alpha1.Cluster{
		ObjectMeta: v1.ObjectMeta{Name: "c1"},
		Status:     v1alpha1.ClusterStatus{AvailableResources: available},
	}
	web := map[string]string{"app": "web"}
	reserved := []*PodRequest{affinityPodReq("Deployment:web:ns", web, 4, "1", hostnameTerm(web))}

	nodes := availableNodesLess(cluster, reserved)
	require.Len(t, nodes, 2)
	for _, node := range nodes {
		assert.Equal(t, int64(0), node.cpu, node.name)
	}
}

// TestAvailableNodesLessReservationsWithUnresolvedClaims checks that a reserved pod whose DRA claim couldn't be
// fetched still has its other resources subtracted, rather than failing to fit and being skipped.
func TestAvailableNodesLessReservationsWithUnresolvedClaims(t *testing.T) {
	cluster := &v1alpha1.Cluster{
		ObjectMeta: v1.ObjectMeta{Name: "c1"},
		Status: v1alpha1.ClusterStatus{AvailableResources: map[string]corev1.ResourceList{
			"node-1": {corev1.ResourceCPU: resource.MustParse("8"), corev1.ResourceMemory: resource.MustParse("32Gi")},
		}},
	}
	podReq := gpuPodRequest("Deployment:a:ns", 2, "0")
	podReq.Claims = &PodClaims{ResClaimTemplates: []resourcev1.ResourceClaimTemplate{{}}, Unresolved: 1}
	reserved := []*PodRequest{podReq}

	nodes := availableNodesLess(cluster, reserved)

	require.Len(t, nodes, 1)
	assert.Equal(t, int64(6000), nodes[0].cpu)
	assert.Equal(t, 1, reserved[0].Claims.Unresolved, "the reserved pod request is left unchanged")
}

// TestAvailableNodesLessReservationsWithUnknownDeviceClass checks that a reserved pod requesting a device class
// Nova doesn't know still has its other resources, including GPUs it requests by DRA, subtracted.
func TestAvailableNodesLessReservationsWithUnknownDeviceClass(t *testing.T) {
	cluster := &v1alpha1.Cluster{
		ObjectMeta: v1.ObjectMeta{Name: "c1"},
		Status: v1alpha1.ClusterStatus{
			AvailableResources: map[string]corev1.ResourceList{
				"node-1": {corev1.ResourceCPU: resource.MustParse("8"), corev1.ResourceMemory: resource.MustParse("32Gi")},
			},
			AvailableResourceSlicesSpecs: map[string]map[string]resourcev1.ResourceSliceSpec{
				"node-1": gpuDeviceSlice("node-1", "gpu-0", "gpu-1"),
			},
		},
	}
	requests := append(oneGPUDeviceRequest(), resourcev1.DeviceRequest{Name: "custom",
		Exactly: &resourcev1.ExactDeviceRequest{DeviceClassName: "custom.example.com", AllocationMode: "ExactCount", Count: 1}})
	requests[0].Name = "gpu"
	podReq := gpuPodRequest("Deployment:a:ns", 1, "0")
	podReq.Claims = &PodClaims{ResClaimTemplates: []resourcev1.ResourceClaimTemplate{{Spec: resourcev1.ResourceClaimTemplateSpec{
		Spec: resourcev1.ResourceClaimSpec{Devices: resourcev1.DeviceClaim{Requests: requests}},
	}}}}

	nodes := availableNodesLess(cluster, []*PodRequest{podReq})

	require.Len(t, nodes, 1)
	assert.Equal(t, int64(7000), nodes[0].cpu)
	assert.Len(t, nodes[0].slicesSpecs[NvidiaDRAGPUDeviceClass].Devices, 1, "the GPU request is still reserved")
	assert.Len(t, podReq.Claims.ResClaimTemplates[0].Spec.Spec.Devices.Requests, 2,
		"the reserved pod request is left unchanged")
}

// TestCapacityReservationsPreventOvercommitOnBurst reproduces groups being placed in quick succession
// against the same (stale) cluster-reported availability: each cluster has room for only one group.
func TestCapacityReservationsPreventOvercommitOnBurst(t *testing.T) {
	newCluster := func(name string) *v1alpha1.Cluster {
		return &v1alpha1.Cluster{
			ObjectMeta: v1.ObjectMeta{
				Name:   name,
				Labels: map[string]string{"kubernetes.io/metadata.name": name},
			},
			Status: v1alpha1.ClusterStatus{
				Conditions: []v1alpha1.ClusterCondition{
					{Type: v1alpha1.ClusterReady, Status: v1.ConditionTrue, Reason: "ClusterReady"},
				},
				LastUpdateTime: v1.Now(),
				AvailableResources: map[string]corev1.ResourceList{
					"node-1": {
						corev1.ResourceCPU:        resource.MustParse("8"),
						corev1.ResourceMemory:     resource.MustParse("32Gi"),
						kubernetes.NvidiaGPULabel: resource.MustParse("2"),
					},
				},
			},
		}
	}
	policy := &policyv1alpha1.SchedulePolicy{
		ObjectMeta: v1.ObjectMeta{Name: "test-policy"},
		Spec: policyv1alpha1.SchedulePolicySpec{
			ClusterSelector: v1.LabelSelector{
				MatchExpressions: []v1.LabelSelectorRequirement{{
					Key:      "kubernetes.io/metadata.name",
					Operator: v1.LabelSelectorOpIn,
					Values:   []string{"cluster-1", "cluster-2"},
				}},
			},
			GroupBy: &policyv1alpha1.GroupBy{LabelKey: ForceGroupByKey},
		},
	}
	newGroupObjects := func(name string) (*appsv1.Deployment, *policyv1alpha1.ScheduleGroup) {
		replicas := int32(1)
		deployment := &appsv1.Deployment{
			ObjectMeta: v1.ObjectMeta{Namespace: "test-ns", Name: name},
			Spec: appsv1.DeploymentSpec{
				Replicas: &replicas,
				Selector: &v1.LabelSelector{MatchLabels: map[string]string{"app": name}},
				Template: corev1.PodTemplateSpec{
					ObjectMeta: v1.ObjectMeta{Labels: map[string]string{"app": name}},
					Spec: corev1.PodSpec{
						Containers: []corev1.Container{{
							Name:  "gpu-container",
							Image: "test-image",
							Resources: corev1.ResourceRequirements{
								Limits: corev1.ResourceList{kubernetes.NvidiaGPULabel: resource.MustParse("2")},
								Requests: corev1.ResourceList{
									corev1.ResourceCPU:    resource.MustParse("1"),
									corev1.ResourceMemory: resource.MustParse("4Gi"),
								},
							},
						}},
					},
				},
			},
		}
		group := &policyv1alpha1.ScheduleGroup{
			ObjectMeta: v1.ObjectMeta{
				Name:   "group-" + name,
				Labels: map[string]string{SchedulePolicyLabelKey: "test-policy"},
			},
			Policy:           policyv1alpha1.NamespacedName{Name: "test-policy"},
			LastStatusUpdate: v1.NewTime(time.Now().Add(-1 * time.Minute)),
			ObjectRefs: []policyv1alpha1.ObjectRef{{
				GroupVersionKind: v1.GroupVersionKind{Group: "apps", Version: "v1", Kind: "Deployment"},
				NamespacedName:   policyv1alpha1.NamespacedName{Namespace: "test-ns", Name: name},
			}},
		}
		return deployment, group
	}

	names := []string{"a", "b", "c"}
	tests := []struct {
		name          string
		reservations  bool
		noCheck       map[string]bool          // schedule the named group on cluster-1 without a capacity check
		advanceBefore map[string]time.Duration // clock advance before scheduling the named group
		expect        map[string]string        // group name -> expected target cluster ("" = cannot fit)
	}{
		{
			name:   "without reservations, burst over-commits one cluster",
			expect: map[string]string{"a": "cluster-1", "b": "cluster-1", "c": "cluster-1"},
		},
		{
			name:         "with reservations, burst spreads and then reports no fit",
			reservations: true,
			expect:       map[string]string{"a": "cluster-1", "b": "cluster-2", "c": ""},
		},
		{
			name:          "with reservations, expired reservations no longer hold capacity",
			reservations:  true,
			advanceBefore: map[string]time.Duration{"c": 2 * DefaultCapacityReservationTTL},
			expect:        map[string]string{"a": "cluster-1", "b": "cluster-2", "c": "cluster-1"},
		},
		{
			name:         "with reservations, a group placed without a capacity check holds capacity",
			reservations: true,
			noCheck:      map[string]bool{"a": true},
			expect:       map[string]string{"a": "cluster-1", "b": "cluster-2", "c": ""},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			cluster1, cluster2 := newCluster("cluster-1"), newCluster("cluster-2")
			objs := make([]runtime.Object, 0, 3+2*len(names))
			objs = append(objs, cluster1, cluster2, policy)
			groups := make(map[string]*policyv1alpha1.ScheduleGroup, len(names))
			for _, name := range names {
				deployment, group := newGroupObjects(name)
				groups[name] = group
				objs = append(objs, deployment, group)
			}
			controller, _ := newTestScheduleGroupController(t, objs...)
			clock := time.Now()
			if tc.reservations {
				controller.CapacityReservations = newTestCapacityReservations(DefaultCapacityReservationTTL, &clock)
			}

			for _, name := range names {
				clock = clock.Add(tc.advanceBefore[name])
				// Every group sees the same cluster-reported availability, as when agents have not yet reported.
				clusterList := &v1alpha1.ClusterList{Items: []v1alpha1.Cluster{*cluster1.DeepCopy(), *cluster2.DeepCopy()}}
				var err error
				if tc.noCheck[name] {
					err = controller.scheduleGroupToTheCluster(ctx, policy, groups[name], "cluster-1")
				} else {
					err = controller.scheduleGroupToTheClusterWithAvailableResources(ctx, policy, groups[name], clusterList)
				}

				fresh := &policyv1alpha1.ScheduleGroup{}
				require.NoError(t, controller.Client.Get(ctx, types.NamespacedName{Name: groups[name].GetName()}, fresh))
				expected := tc.expect[name]
				if expected == "" {
					var cannotFit *CannotFitError
					assert.True(t, errors.As(err, &cannotFit), "group %s: expected CannotFitError, got %v", name, err)
					assert.False(t, fresh.Scheduled, "group %s should not be scheduled", name)
					continue
				}
				require.NoError(t, err, "group %s", name)
				assert.Equal(t, expected, fresh.GetLabels()[TargetClusterLabelKey],
					fmt.Sprintf("group %s target cluster", name))
			}
		})
	}
}

func TestMapScheduleGroupToClusterAndReserve(t *testing.T) {
	newDeployment := func(name, targetCluster string) *appsv1.Deployment {
		replicas := int32(1)
		deployment := &appsv1.Deployment{
			ObjectMeta: v1.ObjectMeta{Namespace: "test-ns", Name: name},
			Spec: appsv1.DeploymentSpec{
				Replicas: &replicas,
				Template: corev1.PodTemplateSpec{Spec: *gpuPodRequest(name, 1, "1").PodSpec},
			},
		}
		if targetCluster != "" {
			deployment.Labels = map[string]string{TargetClusterLabelKey: targetCluster}
		}
		return deployment
	}
	policy := &policyv1alpha1.SchedulePolicy{ObjectMeta: v1.ObjectMeta{Name: "test-policy"}}
	priorPodReq := gpuPodRequest("prior", 1, "1")
	reservedNames := func(r *CapacityReservations, cluster string) []string {
		reserved := r.reservedPodReqs(cluster, "")
		names := make([]string, 0, len(reserved))
		for _, podReq := range reserved {
			names = append(names, podReq.Name)
		}
		return names
	}

	tests := []struct {
		name          string
		oldCluster    string // cluster the existing member (and group) is on, "" if none
		targetCluster string
		expect        map[string][]string // cluster -> reserved pod request names
	}{
		{
			name:          "in-place update adds only new members to existing reservations",
			oldCluster:    "cluster-1",
			targetCluster: "cluster-1",
			expect:        map[string][]string{"cluster-1": {"prior", "Deployment:new:test-ns"}},
		},
		{
			name:          "move replaces reservations with all members",
			oldCluster:    "cluster-1",
			targetCluster: "cluster-2",
			expect: map[string][]string{
				"cluster-1": nil,
				"cluster-2": {"Deployment:existing:test-ns", "Deployment:new:test-ns"},
			},
		},
		{
			name:          "initial placement reserves all members",
			targetCluster: "cluster-1",
			expect:        map[string][]string{"cluster-1": {"Deployment:existing:test-ns", "Deployment:new:test-ns"}},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			group := &policyv1alpha1.ScheduleGroup{
				ObjectMeta: v1.ObjectMeta{Name: "group", Labels: map[string]string{TargetClusterLabelKey: tc.oldCluster}},
				ObjectRefs: []policyv1alpha1.ObjectRef{
					{
						GroupVersionKind: v1.GroupVersionKind{Group: "apps", Version: "v1", Kind: "Deployment"},
						NamespacedName:   policyv1alpha1.NamespacedName{Namespace: "test-ns", Name: "new"},
					},
					{
						GroupVersionKind: v1.GroupVersionKind{Group: "apps", Version: "v1", Kind: "Deployment"},
						NamespacedName:   policyv1alpha1.NamespacedName{Namespace: "test-ns", Name: "existing"},
					},
				},
			}
			controller, _ := newTestScheduleGroupController(t, policy, group,
				newDeployment("existing", tc.oldCluster), newDeployment("new", ""))
			clock := time.Now()
			controller.CapacityReservations = newTestCapacityReservations(DefaultCapacityReservationTTL, &clock)
			if tc.oldCluster != "" {
				controller.CapacityReservations.Add(capacityReservationKey(group), tc.oldCluster, []*PodRequest{priorPodReq})
			}
			_, _, objsToSchedule, _ := controller.getObjectsToSchedule(ctx, group, EmptyClusterName, false, false)
			ctx = context.WithValue(ctx, SchedulingLogCtxKey(group.GetName()), "")

			require.NoError(t, controller.mapScheduleGroupToClusterAndReserve(
				ctx, policy, group, objsToSchedule, tc.targetCluster, nil))
			for cluster, expected := range tc.expect {
				assert.ElementsMatch(t, expected, reservedNames(controller.CapacityReservations, cluster), cluster)
			}
		})
	}
}

// TestCapacityReservationsPreventOvercommitOnGroupExtension reproduces a group being placed and then extended
// in place before the target cluster's agent reports the group's existing members: cluster-1 has room for the
// group's existing member but not also for the members added by the update.
func TestCapacityReservationsPreventOvercommitOnGroupExtension(t *testing.T) {
	newCluster := func(name, gpus string) *v1alpha1.Cluster {
		return &v1alpha1.Cluster{
			ObjectMeta: v1.ObjectMeta{
				Name:   name,
				Labels: map[string]string{"kubernetes.io/metadata.name": name},
			},
			Status: v1alpha1.ClusterStatus{
				Conditions: []v1alpha1.ClusterCondition{
					{Type: v1alpha1.ClusterReady, Status: v1.ConditionTrue, Reason: "ClusterReady"},
				},
				LastUpdateTime: v1.Now(),
				AvailableResources: map[string]corev1.ResourceList{
					"node-1": {
						corev1.ResourceCPU:        resource.MustParse("16"),
						corev1.ResourceMemory:     resource.MustParse("64Gi"),
						kubernetes.NvidiaGPULabel: resource.MustParse(gpus),
					},
				},
			},
		}
	}
	policy := &policyv1alpha1.SchedulePolicy{
		ObjectMeta: v1.ObjectMeta{Name: "test-policy"},
		Spec: policyv1alpha1.SchedulePolicySpec{
			ClusterSelector: v1.LabelSelector{
				MatchExpressions: []v1.LabelSelectorRequirement{{
					Key:      "kubernetes.io/metadata.name",
					Operator: v1.LabelSelectorOpIn,
					Values:   []string{"cluster-1", "cluster-2"},
				}},
			},
			GroupBy: &policyv1alpha1.GroupBy{LabelKey: ForceGroupByKey},
		},
	}
	newDeployment := func(name string, gpus string) *appsv1.Deployment {
		replicas := int32(1)
		return &appsv1.Deployment{
			ObjectMeta: v1.ObjectMeta{Namespace: "test-ns", Name: name},
			Spec: appsv1.DeploymentSpec{
				Replicas: &replicas,
				Selector: &v1.LabelSelector{MatchLabels: map[string]string{"app": name}},
				Template: corev1.PodTemplateSpec{
					ObjectMeta: v1.ObjectMeta{Labels: map[string]string{"app": name}},
					Spec:       *gpuPodRequest(name, 1, gpus).PodSpec,
				},
			},
		}
	}
	objectRef := func(name string) policyv1alpha1.ObjectRef {
		return policyv1alpha1.ObjectRef{
			GroupVersionKind: v1.GroupVersionKind{Group: "apps", Version: "v1", Kind: "Deployment"},
			NamespacedName:   policyv1alpha1.NamespacedName{Namespace: "test-ns", Name: name},
		}
	}
	reservedGPUs := func(r *CapacityReservations, cluster string) (gpus int64, names []string) {
		for _, podReq := range r.reservedPodReqs(cluster, "") {
			limit := podReq.PodSpec.Containers[0].Resources.Limits[kubernetes.NvidiaGPULabel]
			gpus += limit.Value() * int64(podReq.Replicas)
			names = append(names, podReq.Name)
		}
		return gpus, names
	}

	tests := []struct {
		name         string
		reservations bool
		multiCluster bool
		cluster2GPUs string
		cGPUs        string
		// cluster-1's reported GPUs once its agent reports the existing member; "" if it has not by the update
		reportedGPUs  string
		expectPending bool   // the update waits for the group's reservations to expire
		expectTarget  string // target after the update, or after the retry if expectPending
		checkReserved bool
		aStays        bool // a stays on cluster-1 in a multi-cluster extension
	}{
		{
			name:         "without reservations, extension over-commits the current cluster",
			cluster2GPUs: "8",
			cGPUs:        "1",
			expectTarget: "cluster-1",
		},
		{
			name:          "with reservations, extension waits for existing members to be reported, then moves the group",
			reservations:  true,
			cluster2GPUs:  "8",
			cGPUs:         "1",
			expectPending: true,
			expectTarget:  "cluster-2",
			checkReserved: true,
		},
		{
			name:          "with reservations, reported existing members are not counted twice",
			reservations:  true,
			cluster2GPUs:  "8",
			cGPUs:         "1",
			reportedGPUs:  "3", // cluster-1 has 6 GPUs, 3 used by the existing member
			expectPending: true,
			expectTarget:  "cluster-1",
		},
		{
			name:          "with reservations, multi-cluster extension keeps reservations of existing members staying",
			reservations:  true,
			multiCluster:  true,
			cluster2GPUs:  "6", // room for b and c but not the whole group
			cGPUs:         "5", // b and c do not fit on cluster-1, even were a reported
			expectTarget:  SpreadOntoMultiple,
			checkReserved: true,
			aStays:        true,
		},
		{
			name:          "with reservations, multi-cluster extension drops reservations of existing members moved",
			reservations:  true,
			multiCluster:  true,
			cluster2GPUs:  "7", // room for a and b but not the whole group
			cGPUs:         "4", // c is fit first, onto cluster-1, displacing a
			expectTarget:  SpreadOntoMultiple,
			checkReserved: true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			cluster1, cluster2 := newCluster("cluster-1", "4"), newCluster("cluster-2", tc.cluster2GPUs)
			if tc.reportedGPUs != "" {
				cluster1 = newCluster("cluster-1", "6")
			}
			group := &policyv1alpha1.ScheduleGroup{
				ObjectMeta: v1.ObjectMeta{
					Name:   "group",
					Labels: map[string]string{SchedulePolicyLabelKey: "test-policy"},
				},
				Policy:           policyv1alpha1.NamespacedName{Name: "test-policy"},
				LastStatusUpdate: v1.NewTime(time.Now().Add(-1 * time.Minute)),
				ObjectRefs:       []policyv1alpha1.ObjectRef{objectRef("a")},
			}
			controller, _ := newTestScheduleGroupController(t, cluster1, cluster2, policy, group,
				newDeployment("a", "3"), newDeployment("b", "1"), newDeployment("c", tc.cGPUs))
			controller.MultiClusterCapacity = tc.multiCluster
			clock := time.Now()
			if tc.reservations {
				controller.CapacityReservations = newTestCapacityReservations(DefaultCapacityReservationTTL, &clock)
			}

			// Place the group's existing member on cluster-1.
			require.NoError(t, controller.scheduleGroupToTheCluster(ctx, policy, group, "cluster-1"))
			if tc.reportedGPUs != "" {
				cluster1.Status.AvailableResources["node-1"][kubernetes.NvidiaGPULabel] = resource.MustParse(tc.reportedGPUs)
			}

			// Halfway through the reservation, extend the group, while the existing member is still reserved.
			clock = clock.Add(DefaultCapacityReservationTTL / 2)
			fresh := &policyv1alpha1.ScheduleGroup{}
			require.NoError(t, controller.Client.Get(ctx, types.NamespacedName{Name: group.GetName()}, fresh))
			require.Equal(t, "cluster-1", fresh.GetLabels()[TargetClusterLabelKey])
			fresh.ObjectRefs = append(fresh.ObjectRefs, objectRef("b"), objectRef("c"))
			fresh.Labels[GroupUpdateRescheduleKey] = "true"
			fresh.Scheduled = false
			require.NoError(t, controller.Client.Update(ctx, fresh))
			clusterList := &v1alpha1.ClusterList{Items: []v1alpha1.Cluster{*cluster1.DeepCopy(), *cluster2.DeepCopy()}}
			err := controller.scheduleGroupToTheClusterWithAvailableResources(ctx, policy, fresh, clusterList)
			if tc.expectPending {
				var pending *ReservationsPendingError
				require.True(t, errors.As(err, &pending), "expected ReservationsPendingError, got %v", err)
				assert.Greater(t, pending.retryAfter, time.Duration(0))
				require.NoError(t, controller.Client.Get(ctx, types.NamespacedName{Name: group.GetName()}, fresh))
				assert.False(t, fresh.Scheduled, "deferred update should leave the group unscheduled")
				assert.Equal(t, "cluster-1", fresh.GetLabels()[TargetClusterLabelKey])

				// Retry once the reservations expire, by which time cluster-1's agent reports the existing member.
				clock = clock.Add(pending.retryAfter)
				if tc.reportedGPUs == "" {
					cluster1.Status.AvailableResources["node-1"][kubernetes.NvidiaGPULabel] = resource.MustParse("1")
				}
				clusterList = &v1alpha1.ClusterList{Items: []v1alpha1.Cluster{*cluster1.DeepCopy(), *cluster2.DeepCopy()}}
				err = controller.scheduleGroupToTheClusterWithAvailableResources(ctx, policy, fresh, clusterList)
			}
			require.NoError(t, err)

			require.NoError(t, controller.Client.Get(ctx, types.NamespacedName{Name: group.GetName()}, fresh))
			assert.Equal(t, tc.expectTarget, fresh.GetLabels()[TargetClusterLabelKey])
			if !tc.checkReserved {
				return
			}
			for _, cluster := range []*v1alpha1.Cluster{cluster1, cluster2} {
				gpus, names := reservedGPUs(controller.CapacityReservations, cluster.GetName())
				available := cluster.Status.AvailableResources["node-1"][kubernetes.NvidiaGPULabel]
				assert.LessOrEqual(t, gpus, available.Value(), "%s reserved %v", cluster.GetName(), names)
			}
			if tc.multiCluster {
				_, names := reservedGPUs(controller.CapacityReservations, "cluster-1")
				if tc.aStays {
					assert.Contains(t, names, "Deployment:a:test-ns", "existing member's reservation retained")
				} else {
					assert.NotContains(t, names, "Deployment:a:test-ns", "moved member's reservation dropped")
				}
			}
		})
	}
}

// TestMapScheduleGroupToClusterAndReservePartialFailure checks that when mapping a group fails partway, the members
// mapped before the failure are reserved, and that the retry reserves the rest without reserving any member twice.
func TestMapScheduleGroupToClusterAndReservePartialFailure(t *testing.T) {
	newDeployment := func(name string) *appsv1.Deployment {
		replicas := int32(1)
		return &appsv1.Deployment{
			ObjectMeta: v1.ObjectMeta{Namespace: "test-ns", Name: name},
			Spec: appsv1.DeploymentSpec{
				Replicas: &replicas,
				Template: corev1.PodTemplateSpec{Spec: *gpuPodRequest(name, 1, "1").PodSpec},
			},
		}
	}
	objectRef := func(name string) policyv1alpha1.ObjectRef {
		return policyv1alpha1.ObjectRef{
			GroupVersionKind: v1.GroupVersionKind{Group: "apps", Version: "v1", Kind: "Deployment"},
			NamespacedName:   policyv1alpha1.NamespacedName{Namespace: "test-ns", Name: name},
		}
	}
	policy := &policyv1alpha1.SchedulePolicy{ObjectMeta: v1.ObjectMeta{Name: "test-policy"}}
	group := &policyv1alpha1.ScheduleGroup{
		ObjectMeta: v1.ObjectMeta{Name: "group"},
		ObjectRefs: []policyv1alpha1.ObjectRef{objectRef("a"), objectRef("b")},
	}
	controller, _ := newTestScheduleGroupController(t, policy, group, newDeployment("a"), newDeployment("b"))
	// Fail creating the second object's schedule, once.
	scheduleCreates := 0
	failingClient := interceptor.NewClient(controller.Client.(client.WithWatch), interceptor.Funcs{
		Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			if _, ok := obj.(*corev1.ConfigMap); ok {
				scheduleCreates++
				if scheduleCreates == 2 {
					return errors.New("injected schedule create failure")
				}
			}
			return c.Create(ctx, obj, opts...)
		},
	})
	controller.Client = failingClient
	controller.ScheduleReconciler.Client = failingClient
	clock := time.Now()
	controller.CapacityReservations = newTestCapacityReservations(DefaultCapacityReservationTTL, &clock)
	reservedNames := func() []string {
		reserved := controller.CapacityReservations.reservedPodReqs("cluster-1", "")
		names := make([]string, 0, len(reserved))
		for _, podReq := range reserved {
			names = append(names, podReq.Name)
		}
		return names
	}
	schedule := func() error {
		fresh := &policyv1alpha1.ScheduleGroup{}
		require.NoError(t, controller.Client.Get(context.Background(), types.NamespacedName{Name: "group"}, fresh))
		_, _, objsToSchedule, _ := controller.getObjectsToSchedule(context.Background(), fresh, EmptyClusterName, false, false)
		ctx := context.WithValue(context.Background(), SchedulingLogCtxKey(fresh.GetName()), "")
		return controller.mapScheduleGroupToClusterAndReserve(ctx, policy, fresh, objsToSchedule, "cluster-1", nil)
	}

	var reconcileErr *ScheduleReconcileErr
	require.True(t, errors.As(schedule(), &reconcileErr))
	mapped := reservedNames()
	require.Len(t, mapped, 1, "the member mapped before the failure is reserved")

	require.NoError(t, schedule())
	assert.ElementsMatch(t, []string{"Deployment:a:test-ns", "Deployment:b:test-ns"}, reservedNames())
}

// TestMapScheduleGroupToClustersAndReservePartialFailure checks that when spreading a group across clusters fails
// partway, the members mapped before the failure are reserved and the group's prior reservations are kept, and
// that the retry replaces them with the whole placement.
func TestMapScheduleGroupToClustersAndReservePartialFailure(t *testing.T) {
	newDeployment := func(name string) *appsv1.Deployment {
		replicas := int32(1)
		return &appsv1.Deployment{
			ObjectMeta: v1.ObjectMeta{
				Namespace: "test-ns",
				Name:      name,
				Labels:    map[string]string{TargetClusterLabelKey: "cluster-0"},
			},
			Spec: appsv1.DeploymentSpec{
				Replicas: &replicas,
				Template: corev1.PodTemplateSpec{Spec: *gpuPodRequest(name, 1, "1").PodSpec},
			},
		}
	}
	objectRef := func(name string) policyv1alpha1.ObjectRef {
		return policyv1alpha1.ObjectRef{
			GroupVersionKind: v1.GroupVersionKind{Group: "apps", Version: "v1", Kind: "Deployment"},
			NamespacedName:   policyv1alpha1.NamespacedName{Namespace: "test-ns", Name: name},
		}
	}
	policy := &policyv1alpha1.SchedulePolicy{ObjectMeta: v1.ObjectMeta{Name: "test-policy"}}
	group := &policyv1alpha1.ScheduleGroup{
		ObjectMeta: v1.ObjectMeta{Name: "group", Labels: map[string]string{TargetClusterLabelKey: "cluster-0"}},
		ObjectRefs: []policyv1alpha1.ObjectRef{objectRef("a"), objectRef("b")},
	}
	controller, _ := newTestScheduleGroupController(t, policy, group, newDeployment("a"), newDeployment("b"))
	// Fail looking up the second object's schedule on its old cluster, once, so that its removal fails.
	scheduleGets := 0
	failingClient := interceptor.NewClient(controller.Client.(client.WithWatch), interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object,
			opts ...client.GetOption) error {
			if _, ok := obj.(*corev1.ConfigMap); ok {
				scheduleGets++
				if scheduleGets == 2 {
					return errors.New("injected schedule get failure")
				}
			}
			return c.Get(ctx, key, obj, opts...)
		},
	})
	controller.Client = failingClient
	controller.ScheduleReconciler.Client = failingClient
	clock := time.Now()
	controller.CapacityReservations = newTestCapacityReservations(DefaultCapacityReservationTTL, &clock)
	reservationKey := capacityReservationKey(group)
	controller.CapacityReservations.Add(reservationKey, "cluster-0", []*PodRequest{gpuPodRequest("prior", 1, "1")})
	reservedNames := func(cluster string) []string {
		reserved := controller.CapacityReservations.reservedPodReqs(cluster, "")
		names := make([]string, 0, len(reserved))
		for _, podReq := range reserved {
			names = append(names, podReq.Name)
		}
		return names
	}
	placed := map[string]string{"a": "cluster-1", "b": "cluster-2"}
	var firstMapped string
	schedule := func() error {
		fresh := &policyv1alpha1.ScheduleGroup{}
		require.NoError(t, controller.Client.Get(context.Background(), types.NamespacedName{Name: "group"}, fresh))
		ctx := context.WithValue(context.Background(), SchedulingLogCtxKey(fresh.GetName()), "")
		_, _, objsToSchedule, _ := controller.getObjectsToSchedule(ctx, fresh, EmptyClusterName, false, false)
		require.Len(t, objsToSchedule, 2)
		firstMapped = objsToSchedule[0].GetName()
		clusterPlacedPodReqs := map[string]map[string]*PodRequest{}
		newlyPlacedPodReqs := map[string][]*PodRequest{}
		for _, obj := range objsToSchedule {
			cluster := placed[obj.GetName()]
			for _, podReq := range mustPodReqsOfObjects(t, controller, ctx, obj, cluster) {
				if clusterPlacedPodReqs[cluster] == nil {
					clusterPlacedPodReqs[cluster] = map[string]*PodRequest{}
				}
				clusterPlacedPodReqs[cluster][podReq.Name] = podReq
				newlyPlacedPodReqs[cluster] = append(newlyPlacedPodReqs[cluster], podReq)
			}
		}
		return controller.mapScheduleGroupToClustersAndReserve(ctx, fresh, objsToSchedule, clusterPlacedPodReqs,
			[]string{"cluster-1", "cluster-2"}, newlyPlacedPodReqs, nil)
	}

	var reconcileErr *ScheduleReconcileErr
	require.True(t, errors.As(schedule(), &reconcileErr))
	assert.ElementsMatch(t, []string{"prior"}, reservedNames("cluster-0"), "prior reservations kept")
	for name, cluster := range placed {
		if name == firstMapped {
			assert.ElementsMatch(t, []string{"Deployment:" + name + ":test-ns"}, reservedNames(cluster),
				"mapped member reserved")
		} else {
			assert.Empty(t, reservedNames(cluster), "unmapped member not reserved")
		}
	}

	require.NoError(t, schedule())
	assert.Empty(t, reservedNames("cluster-0"))
	assert.ElementsMatch(t, []string{"Deployment:a:test-ns"}, reservedNames("cluster-1"))
	assert.ElementsMatch(t, []string{"Deployment:b:test-ns"}, reservedNames("cluster-2"))
}

// TestReservationsOnReplacingSpreadGroup checks that re-placing a group spread across clusters, whether spreading it
// again or collapsing it onto one of its clusters, reserves only the replicas beyond those it already has on each
// cluster, keeps its reservations on the clusters it stays on, less those for replicas it moves off them, and drops
// its others.
func TestReservationsOnReplacingSpreadGroup(t *testing.T) {
	const podReqName = "Deployment:a:test-ns"
	policy := &policyv1alpha1.SchedulePolicy{ObjectMeta: v1.ObjectMeta{Name: "test-policy"}}
	tests := []struct {
		name   string
		spread map[string]int32 // re-placement's replicas per cluster, nil to collapse onto cluster-1
		// replicas of a the group still has reserved on cluster-1 from its placement
		reservedA int32
		expect    map[string]map[string]int32
	}{
		{
			name:   "spread again",
			spread: map[string]int32{"cluster-1": 4, "cluster-3": 1},
			expect: map[string]map[string]int32{
				"cluster-1": {"prior-1": 1, podReqName: 1},
				"cluster-2": {},
				"cluster-3": {podReqName: 1},
			},
		},
		{
			name:      "spread again moving reserved replicas off a cluster",
			spread:    map[string]int32{"cluster-1": 1, "cluster-3": 4},
			reservedA: 3,
			expect: map[string]map[string]int32{
				"cluster-1": {"prior-1": 1, podReqName: 1},
				"cluster-2": {},
				"cluster-3": {podReqName: 4},
			},
		},
		{
			name: "collapse onto one of its clusters",
			expect: map[string]map[string]int32{
				"cluster-1": {"prior-1": 1, podReqName: 2},
				"cluster-2": {},
				"cluster-3": {},
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			replicas := int32(5)
			deployment := &appsv1.Deployment{
				ObjectMeta: v1.ObjectMeta{
					Namespace:   "test-ns",
					Name:        "a",
					Annotations: map[string]string{SpreadAcrossAnnotation: "cluster-1=3,cluster-2=2::Divide"},
				},
				Spec: appsv1.DeploymentSpec{
					Replicas: &replicas,
					Template: corev1.PodTemplateSpec{Spec: *gpuPodRequest("a", 1, "1").PodSpec},
				},
			}
			group := &policyv1alpha1.ScheduleGroup{
				ObjectMeta: v1.ObjectMeta{Name: "group", Labels: map[string]string{TargetClusterLabelKey: SpreadOntoMultiple}},
				ObjectRefs: []policyv1alpha1.ObjectRef{{
					GroupVersionKind: v1.GroupVersionKind{Group: "apps", Version: "v1", Kind: "Deployment"},
					NamespacedName:   policyv1alpha1.NamespacedName{Namespace: "test-ns", Name: "a"},
				}},
			}
			controller, _ := newTestScheduleGroupController(t, policy, group, deployment)
			clock := time.Now()
			controller.CapacityReservations = newTestCapacityReservations(DefaultCapacityReservationTTL, &clock)
			reservationKey := capacityReservationKey(group)
			for _, cluster := range []string{"cluster-1", "cluster-2", "cluster-3"} {
				prior := gpuPodRequest("prior-"+strings.TrimPrefix(cluster, "cluster-"), 1, "1")
				controller.CapacityReservations.Add(reservationKey, cluster, []*PodRequest{prior})
			}
			if tc.reservedA > 0 {
				controller.CapacityReservations.Add(reservationKey, "cluster-1",
					[]*PodRequest{gpuPodRequest(podReqName, tc.reservedA, "1")})
			}
			ctx = context.WithValue(ctx, SchedulingLogCtxKey(group.GetName()), "")
			_, _, objsToSchedule, _ := controller.getObjectsToSchedule(ctx, group, SpreadOntoMultiple, false, false)

			if tc.spread == nil {
				require.NoError(t, controller.mapScheduleGroupToClusterAndReserve(
					ctx, policy, group, objsToSchedule, "cluster-1", nil))
			} else {
				clusterPlacedPodReqs := map[string]map[string]*PodRequest{}
				newlyPlacedPodReqs := map[string][]*PodRequest{}
				var targetClusters []string
				for cluster, n := range tc.spread {
					podReq := gpuPodRequest(podReqName, n, "1")
					clusterPlacedPodReqs[cluster] = map[string]*PodRequest{podReqName: podReq}
					newlyPlacedPodReqs[cluster] = []*PodRequest{podReq}
					targetClusters = append(targetClusters, cluster)
				}
				slices.Sort(targetClusters)
				require.NoError(t, controller.mapScheduleGroupToClustersAndReserve(ctx, group, objsToSchedule,
					clusterPlacedPodReqs, targetClusters, newlyPlacedPodReqs, nil))
			}
			for cluster, expected := range tc.expect {
				assert.Equal(t, expected, reservedReplicas(controller.CapacityReservations, cluster), cluster)
			}
		})
	}
}

// TestReservationsOnMarkScheduledFailure checks that when every member of a group is moved but marking the group
// scheduled fails, the group's reservations on the cluster it left are dropped, and that the retry does not reserve
// its members again.
func TestReservationsOnMarkScheduledFailure(t *testing.T) {
	policy := &policyv1alpha1.SchedulePolicy{ObjectMeta: v1.ObjectMeta{Name: "test-policy"}}
	newDeployment := func(name string) *appsv1.Deployment {
		replicas := int32(1)
		return &appsv1.Deployment{
			ObjectMeta: v1.ObjectMeta{
				Namespace: "test-ns",
				Name:      name,
				Labels:    map[string]string{TargetClusterLabelKey: "cluster-0"},
			},
			Spec: appsv1.DeploymentSpec{
				Replicas: &replicas,
				Template: corev1.PodTemplateSpec{Spec: *gpuPodRequest(name, 1, "1").PodSpec},
			},
		}
	}
	objectRef := func(name string) policyv1alpha1.ObjectRef {
		return policyv1alpha1.ObjectRef{
			GroupVersionKind: v1.GroupVersionKind{Group: "apps", Version: "v1", Kind: "Deployment"},
			NamespacedName:   policyv1alpha1.NamespacedName{Namespace: "test-ns", Name: name},
		}
	}
	tests := []struct {
		name   string
		spread bool
		expect map[string]map[string]int32
	}{
		{
			name: "single cluster",
			expect: map[string]map[string]int32{
				"cluster-0": {},
				"cluster-1": {"Deployment:a:test-ns": 1, "Deployment:b:test-ns": 1},
			},
		},
		{
			name:   "multiple clusters",
			spread: true,
			expect: map[string]map[string]int32{
				"cluster-0": {},
				"cluster-1": {"Deployment:a:test-ns": 1},
				"cluster-2": {"Deployment:b:test-ns": 1},
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			group := &policyv1alpha1.ScheduleGroup{
				ObjectMeta: v1.ObjectMeta{Name: "group", Labels: map[string]string{TargetClusterLabelKey: "cluster-0"}},
				ObjectRefs: []policyv1alpha1.ObjectRef{objectRef("a"), objectRef("b")},
			}
			controller, _ := newTestScheduleGroupController(t, policy, group, newDeployment("a"), newDeployment("b"))
			failMarkScheduled := true
			failingClient := interceptor.NewClient(controller.Client.(client.WithWatch), interceptor.Funcs{
				Update: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
					if _, ok := obj.(*policyv1alpha1.ScheduleGroup); ok && failMarkScheduled {
						return errors.New("injected schedule group update failure")
					}
					return c.Update(ctx, obj, opts...)
				},
			})
			controller.Client = failingClient
			controller.ScheduleReconciler.Client = failingClient
			clock := time.Now()
			controller.CapacityReservations = newTestCapacityReservations(DefaultCapacityReservationTTL, &clock)
			controller.CapacityReservations.Add(capacityReservationKey(group), "cluster-0",
				[]*PodRequest{gpuPodRequest("prior", 1, "1")})
			placed := map[string]string{"a": "cluster-1", "b": "cluster-2"}
			schedule := func() error {
				fresh := &policyv1alpha1.ScheduleGroup{}
				require.NoError(t, controller.Client.Get(context.Background(), types.NamespacedName{Name: "group"}, fresh))
				ctx := context.WithValue(context.Background(), SchedulingLogCtxKey(fresh.GetName()), "")
				_, _, objsToSchedule, _ := controller.getObjectsToSchedule(ctx, fresh, EmptyClusterName, false, false)
				if !tc.spread {
					return controller.mapScheduleGroupToClusterAndReserve(ctx, policy, fresh, objsToSchedule, "cluster-1", nil)
				}
				clusterPlacedPodReqs := map[string]map[string]*PodRequest{}
				newlyPlacedPodReqs := map[string][]*PodRequest{}
				for _, obj := range objsToSchedule {
					cluster := placed[obj.GetName()]
					for _, podReq := range mustPodReqsOfObjects(t, controller, ctx, obj, cluster) {
						clusterPlacedPodReqs[cluster] = map[string]*PodRequest{podReq.Name: podReq}
						newlyPlacedPodReqs[cluster] = append(newlyPlacedPodReqs[cluster], podReq)
					}
				}
				return controller.mapScheduleGroupToClustersAndReserve(ctx, fresh, objsToSchedule, clusterPlacedPodReqs,
					[]string{"cluster-1", "cluster-2"}, newlyPlacedPodReqs, nil)
			}

			require.Error(t, schedule())
			for cluster, expected := range tc.expect {
				assert.Equal(t, expected, reservedReplicas(controller.CapacityReservations, cluster), cluster)
			}

			failMarkScheduled = false
			require.NoError(t, schedule())
			for cluster, expected := range tc.expect {
				assert.Equal(t, expected, reservedReplicas(controller.CapacityReservations, cluster), "retry "+cluster)
			}
		})
	}
}

// reservedReplicas returns the replicas reserved on cluster by all groups, by pod request name.
func reservedReplicas(r *CapacityReservations, cluster string) map[string]int32 {
	replicas := map[string]int32{}
	for _, podReq := range r.reservedPodReqs(cluster, "") {
		replicas[podReq.Name] += podReq.Replicas
	}
	return replicas
}

// TestReservationsOnInPlaceUpdateWithSharedWorkerGroupNames checks that an in-place group update reserves a new
// member's pod requests even when an existing member, a RayCluster in the same namespace, has a worker group with the
// same name.
func TestReservationsOnInPlaceUpdateWithSharedWorkerGroupNames(t *testing.T) {
	newRayCluster := func(name, targetCluster string) *rayv1.RayCluster {
		replicas := int32(2)
		podSpec := *gpuPodRequest(name, 1, "1").PodSpec
		rayCluster := &rayv1.RayCluster{
			ObjectMeta: v1.ObjectMeta{Namespace: "test-ns", Name: name},
			Spec: rayv1.RayClusterSpec{
				HeadGroupSpec: rayv1.HeadGroupSpec{Template: corev1.PodTemplateSpec{Spec: podSpec}},
				WorkerGroupSpecs: []rayv1.WorkerGroupSpec{{
					GroupName: "workergroup",
					Replicas:  &replicas,
					Template:  corev1.PodTemplateSpec{Spec: podSpec},
				}},
			},
		}
		if targetCluster != "" {
			rayCluster.Labels = map[string]string{TargetClusterLabelKey: targetCluster}
		}
		return rayCluster
	}
	objectRef := func(name string) policyv1alpha1.ObjectRef {
		return policyv1alpha1.ObjectRef{
			GroupVersionKind: v1.GroupVersionKind{Group: "ray.io", Version: "v1", Kind: RayClusterKind},
			NamespacedName:   policyv1alpha1.NamespacedName{Namespace: "test-ns", Name: name},
		}
	}
	policy := &policyv1alpha1.SchedulePolicy{ObjectMeta: v1.ObjectMeta{Name: "test-policy"}}
	group := &policyv1alpha1.ScheduleGroup{
		ObjectMeta: v1.ObjectMeta{Name: "group", Labels: map[string]string{TargetClusterLabelKey: "cluster-1"}},
		ObjectRefs: []policyv1alpha1.ObjectRef{objectRef("existing"), objectRef("new")},
	}
	controller, _ := newTestScheduleGroupController(t, policy, group,
		newRayCluster("existing", "cluster-1"), newRayCluster("new", ""))
	clock := time.Now()
	controller.CapacityReservations = newTestCapacityReservations(DefaultCapacityReservationTTL, &clock)
	ctx := context.WithValue(context.Background(), SchedulingLogCtxKey(group.GetName()), "")
	_, _, objsToSchedule, _ := controller.getObjectsToSchedule(ctx, group, EmptyClusterName, false, false)

	require.NoError(t, controller.mapScheduleGroupToClusterAndReserve(
		ctx, policy, group, objsToSchedule, "cluster-1", nil))
	assert.Equal(t, map[string]int32{RayHeadPod + ":new:test-ns": 1, rayWorkerPodRequestName("new", "workergroup", "test-ns"): 2},
		reservedReplicas(controller.CapacityReservations, "cluster-1"))
}

// TestReservationsOnMultiClusterGroupExtension checks that extending a group from its current cluster onto other
// clusters reserves only the replicas it newly places, not those of its existing members that stay on the current
// cluster; that it does not count an existing member both by its reservation and by fitting it again, which would
// needlessly move it; and that it drops its reservations on the current cluster if it leaves it.
func TestReservationsOnMultiClusterGroupExtension(t *testing.T) {
	newCluster := func(name, gpus string) *v1alpha1.Cluster {
		return &v1alpha1.Cluster{
			ObjectMeta: v1.ObjectMeta{
				Name:   name,
				Labels: map[string]string{"kubernetes.io/metadata.name": name},
			},
			Status: v1alpha1.ClusterStatus{
				Conditions: []v1alpha1.ClusterCondition{
					{Type: v1alpha1.ClusterReady, Status: v1.ConditionTrue, Reason: "ClusterReady"},
				},
				LastUpdateTime: v1.Now(),
				AvailableResources: map[string]corev1.ResourceList{
					"node-1": {
						corev1.ResourceCPU:        resource.MustParse("16"),
						corev1.ResourceMemory:     resource.MustParse("64Gi"),
						kubernetes.NvidiaGPULabel: resource.MustParse(gpus),
					},
				},
			},
		}
	}
	policy := &policyv1alpha1.SchedulePolicy{
		ObjectMeta: v1.ObjectMeta{Name: "test-policy"},
		Spec: policyv1alpha1.SchedulePolicySpec{
			ClusterSelector: v1.LabelSelector{
				MatchExpressions: []v1.LabelSelectorRequirement{{
					Key:      "kubernetes.io/metadata.name",
					Operator: v1.LabelSelectorOpIn,
					Values:   []string{"cluster-1", "cluster-2", "cluster-3"},
				}},
			},
			GroupBy: &policyv1alpha1.GroupBy{LabelKey: ForceGroupByKey},
		},
	}
	newDeployment := func(name string, replicas int32, gpus string) *appsv1.Deployment {
		return &appsv1.Deployment{
			ObjectMeta: v1.ObjectMeta{Namespace: "test-ns", Name: name},
			Spec: appsv1.DeploymentSpec{
				Replicas: &replicas,
				Selector: &v1.LabelSelector{MatchLabels: map[string]string{"app": name}},
				Template: corev1.PodTemplateSpec{
					ObjectMeta: v1.ObjectMeta{Labels: map[string]string{"app": name}},
					Spec:       *gpuPodRequest(name, 1, gpus).PodSpec,
				},
			},
		}
	}
	objectRef := func(name string) policyv1alpha1.ObjectRef {
		return policyv1alpha1.ObjectRef{
			GroupVersionKind: v1.GroupVersionKind{Group: "apps", Version: "v1", Kind: "Deployment"},
			NamespacedName:   policyv1alpha1.NamespacedName{Namespace: "test-ns", Name: name},
		}
	}

	tests := []struct {
		name string
		// a is the existing member, placed on cluster-1 (4 GPUs); b is added by the update
		aReplicas, aGPUs, bGPUs string
		expired                 bool   // a's reservation has expired by the update
		cluster1                string // GPUs cluster-1 reports at the update
		cluster2, cluster3      string // GPUs
		expectA                 string // cluster a is on after the update
		expect                  map[string]map[string]int32
	}{
		{
			name:      "reported existing member stays on the current cluster",
			aReplicas: "2", aGPUs: "1", bGPUs: "3",
			expired:  true,
			cluster1: "2", cluster2: "3", cluster3: "0",
			expectA: "cluster-1",
			expect: map[string]map[string]int32{
				"cluster-1": {},
				"cluster-2": {"Deployment:b:test-ns": 1},
			},
		},
		{
			name:      "reserved existing member stays on the current cluster",
			aReplicas: "1", aGPUs: "3", bGPUs: "5",
			cluster1: "4", cluster2: "5", cluster3: "3",
			expectA: "cluster-1",
			expect: map[string]map[string]int32{
				"cluster-1": {"Deployment:a:test-ns": 1},
				"cluster-2": {"Deployment:b:test-ns": 1},
				"cluster-3": {},
			},
		},
		{
			name:      "group leaves the current cluster",
			aReplicas: "1", aGPUs: "3", bGPUs: "5",
			cluster1: "0", cluster2: "5", cluster3: "3",
			expectA: "cluster-3",
			expect: map[string]map[string]int32{
				"cluster-1": {},
				"cluster-2": {"Deployment:b:test-ns": 1},
				"cluster-3": {"Deployment:a:test-ns": 1},
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			cluster1 := newCluster("cluster-1", "4")
			cluster2, cluster3 := newCluster("cluster-2", tc.cluster2), newCluster("cluster-3", tc.cluster3)
			group := &policyv1alpha1.ScheduleGroup{
				ObjectMeta: v1.ObjectMeta{
					Name:   "group",
					Labels: map[string]string{SchedulePolicyLabelKey: "test-policy"},
				},
				Policy:           policyv1alpha1.NamespacedName{Name: "test-policy"},
				LastStatusUpdate: v1.NewTime(time.Now().Add(-1 * time.Minute)),
				ObjectRefs:       []policyv1alpha1.ObjectRef{objectRef("a")},
			}
			aReplicas := resource.MustParse(tc.aReplicas)
			controller, _ := newTestScheduleGroupController(t, cluster1, cluster2, cluster3, policy, group,
				newDeployment("a", int32(aReplicas.Value()), tc.aGPUs), newDeployment("b", 1, tc.bGPUs))
			controller.MultiClusterCapacity = true
			clock := time.Now()
			controller.CapacityReservations = newTestCapacityReservations(DefaultCapacityReservationTTL, &clock)

			require.NoError(t, controller.scheduleGroupToTheCluster(ctx, policy, group, "cluster-1"))
			if tc.expired {
				clock = clock.Add(DefaultCapacityReservationTTL + time.Second)
			} else {
				clock = clock.Add(DefaultCapacityReservationTTL / 2)
			}
			cluster1.Status.AvailableResources["node-1"][kubernetes.NvidiaGPULabel] = resource.MustParse(tc.cluster1)

			fresh := &policyv1alpha1.ScheduleGroup{}
			require.NoError(t, controller.Client.Get(ctx, types.NamespacedName{Name: group.GetName()}, fresh))
			require.Equal(t, "cluster-1", fresh.GetLabels()[TargetClusterLabelKey])
			fresh.ObjectRefs = append(fresh.ObjectRefs, objectRef("b"))
			fresh.Labels[GroupUpdateRescheduleKey] = "true"
			fresh.Scheduled = false
			require.NoError(t, controller.Client.Update(ctx, fresh))
			clusterList := &v1alpha1.ClusterList{
				Items: []v1alpha1.Cluster{*cluster1.DeepCopy(), *cluster2.DeepCopy(), *cluster3.DeepCopy()},
			}
			require.NoError(t, controller.scheduleGroupToTheClusterWithAvailableResources(ctx, policy, fresh, clusterList))

			require.NoError(t, controller.Client.Get(ctx, types.NamespacedName{Name: group.GetName()}, fresh))
			require.Equal(t, SpreadOntoMultiple, fresh.GetLabels()[TargetClusterLabelKey])
			a := &unstructured.Unstructured{}
			a.SetGroupVersionKind(appsv1.SchemeGroupVersion.WithKind("Deployment"))
			require.NoError(t, controller.Client.Get(ctx, types.NamespacedName{Namespace: "test-ns", Name: "a"}, a))
			assert.Equal(t, map[string]map[string]int32{tc.expectA: {"Deployment:a:test-ns": int32(aReplicas.Value())}},
				spreadPlacement(ctx, a), "a's placement")
			for cluster, expected := range tc.expect {
				assert.Equal(t, expected, reservedReplicas(controller.CapacityReservations, cluster), cluster)
			}
		})
	}
}

// TestMapScheduleGroupToClustersAndReservePartialFailureSharedWorkerGroupNames checks that when spreading a group
// across clusters fails partway, pod requests of a member not mapped are not reserved, while those of a mapped member
// are, even when the members are RayClusters in the same namespace with worker groups of the same name.
func TestMapScheduleGroupToClustersAndReservePartialFailureSharedWorkerGroupNames(t *testing.T) {
	newRayCluster := func(name string) *rayv1.RayCluster {
		replicas := int32(2)
		podSpec := *gpuPodRequest(name, 1, "1").PodSpec
		return &rayv1.RayCluster{
			ObjectMeta: v1.ObjectMeta{
				Namespace: "test-ns",
				Name:      name,
				Labels:    map[string]string{TargetClusterLabelKey: "cluster-0"},
			},
			Spec: rayv1.RayClusterSpec{
				HeadGroupSpec: rayv1.HeadGroupSpec{Template: corev1.PodTemplateSpec{Spec: podSpec}},
				WorkerGroupSpecs: []rayv1.WorkerGroupSpec{{
					GroupName: "workergroup",
					Replicas:  &replicas,
					Template:  corev1.PodTemplateSpec{Spec: podSpec},
				}},
			},
		}
	}
	objectRef := func(name string) policyv1alpha1.ObjectRef {
		return policyv1alpha1.ObjectRef{
			GroupVersionKind: v1.GroupVersionKind{Group: "ray.io", Version: "v1", Kind: RayClusterKind},
			NamespacedName:   policyv1alpha1.NamespacedName{Namespace: "test-ns", Name: name},
		}
	}
	policy := &policyv1alpha1.SchedulePolicy{ObjectMeta: v1.ObjectMeta{Name: "test-policy"}}
	group := &policyv1alpha1.ScheduleGroup{
		ObjectMeta: v1.ObjectMeta{Name: "group", Labels: map[string]string{TargetClusterLabelKey: "cluster-0"}},
		ObjectRefs: []policyv1alpha1.ObjectRef{objectRef("r1"), objectRef("r2")},
	}
	controller, _ := newTestScheduleGroupController(t, policy, group, newRayCluster("r1"), newRayCluster("r2"))
	// Fail looking up the second object's schedule on its old cluster, so that its removal fails.
	scheduleGets := 0
	failingClient := interceptor.NewClient(controller.Client.(client.WithWatch), interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object,
			opts ...client.GetOption) error {
			if _, ok := obj.(*corev1.ConfigMap); ok {
				scheduleGets++
				if scheduleGets == 2 {
					return errors.New("injected schedule get failure")
				}
			}
			return c.Get(ctx, key, obj, opts...)
		},
	})
	controller.Client = failingClient
	controller.ScheduleReconciler.Client = failingClient
	clock := time.Now()
	controller.CapacityReservations = newTestCapacityReservations(DefaultCapacityReservationTTL, &clock)
	placed := map[string]string{"r1": "cluster-1", "r2": "cluster-2"}

	ctx := context.WithValue(context.Background(), SchedulingLogCtxKey(group.GetName()), "")
	_, _, objsToSchedule, _ := controller.getObjectsToSchedule(ctx, group, EmptyClusterName, false, false)
	require.Len(t, objsToSchedule, 2)
	firstMapped := objsToSchedule[0].GetName()
	clusterPlacedPodReqs := map[string]map[string]*PodRequest{}
	newlyPlacedPodReqs := map[string][]*PodRequest{}
	for _, obj := range objsToSchedule {
		cluster := placed[obj.GetName()]
		clusterPlacedPodReqs[cluster] = map[string]*PodRequest{}
		for _, podReq := range mustPodReqsOfObjects(t, controller, ctx, obj, cluster) {
			clusterPlacedPodReqs[cluster][podReq.Name] = podReq
			newlyPlacedPodReqs[cluster] = append(newlyPlacedPodReqs[cluster], podReq)
		}
	}
	var reconcileErr *ScheduleReconcileErr
	require.True(t, errors.As(controller.mapScheduleGroupToClustersAndReserve(ctx, group, objsToSchedule,
		clusterPlacedPodReqs, []string{"cluster-1", "cluster-2"}, newlyPlacedPodReqs, nil), &reconcileErr))

	for name, cluster := range placed {
		expected := map[string]int32{}
		if name == firstMapped {
			expected[RayHeadPod+":"+name+":test-ns"] = 1
			expected[rayWorkerPodRequestName(name, "workergroup", "test-ns")] = 2
		}
		assert.Equal(t, expected, reservedReplicas(controller.CapacityReservations, cluster), cluster)
	}
}

// TestMultiClusterGroupPlacementOfRayClustersSharingWorkerGroupName checks that spreading a group across clusters
// gives each RayCluster the replicas placed for its own worker group, even when RayClusters in the same namespace
// share a worker group name.
func TestMultiClusterGroupPlacementOfRayClustersSharingWorkerGroupName(t *testing.T) {
	newCluster := func(name string) *v1alpha1.Cluster {
		return &v1alpha1.Cluster{
			ObjectMeta: v1.ObjectMeta{
				Name:   name,
				Labels: map[string]string{"kubernetes.io/metadata.name": name},
			},
			Status: v1alpha1.ClusterStatus{
				Conditions: []v1alpha1.ClusterCondition{
					{Type: v1alpha1.ClusterReady, Status: v1.ConditionTrue, Reason: "ClusterReady"},
				},
				LastUpdateTime: v1.Now(),
				AvailableResources: map[string]corev1.ResourceList{
					"node-1": {
						corev1.ResourceCPU:        resource.MustParse("16"),
						corev1.ResourceMemory:     resource.MustParse("64Gi"),
						kubernetes.NvidiaGPULabel: resource.MustParse("4"),
					},
				},
			},
		}
	}
	newRayCluster := func(name string, workers int32) *rayv1.RayCluster {
		podSpec := *gpuPodRequest(name, 1, "1").PodSpec
		return &rayv1.RayCluster{
			ObjectMeta: v1.ObjectMeta{Namespace: "test-ns", Name: name},
			Spec: rayv1.RayClusterSpec{
				HeadGroupSpec: rayv1.HeadGroupSpec{Template: corev1.PodTemplateSpec{Spec: podSpec}},
				WorkerGroupSpecs: []rayv1.WorkerGroupSpec{{
					GroupName: "workergroup",
					Replicas:  &workers,
					Template:  corev1.PodTemplateSpec{Spec: podSpec},
				}},
			},
		}
	}
	objectRef := func(name string) policyv1alpha1.ObjectRef {
		return policyv1alpha1.ObjectRef{
			GroupVersionKind: v1.GroupVersionKind{Group: "ray.io", Version: "v1", Kind: RayClusterKind},
			NamespacedName:   policyv1alpha1.NamespacedName{Namespace: "test-ns", Name: name},
		}
	}
	policy := &policyv1alpha1.SchedulePolicy{
		ObjectMeta: v1.ObjectMeta{Name: "test-policy"},
		Spec: policyv1alpha1.SchedulePolicySpec{
			ClusterSelector: v1.LabelSelector{
				MatchExpressions: []v1.LabelSelectorRequirement{{
					Key:      "kubernetes.io/metadata.name",
					Operator: v1.LabelSelectorOpIn,
					Values:   []string{"cluster-1", "cluster-2"},
				}},
			},
			GroupBy: &policyv1alpha1.GroupBy{LabelKey: ForceGroupByKey},
		},
	}
	group := &policyv1alpha1.ScheduleGroup{
		ObjectMeta: v1.ObjectMeta{
			Name:   "group",
			Labels: map[string]string{SchedulePolicyLabelKey: "test-policy"},
		},
		Policy:     policyv1alpha1.NamespacedName{Name: "test-policy"},
		ObjectRefs: []policyv1alpha1.ObjectRef{objectRef("alice"), objectRef("bob")},
	}
	// The group needs 8 GPUs, which neither cluster has alone.
	workers := map[string]int32{"alice": 4, "bob": 2}
	cluster1, cluster2 := newCluster("cluster-1"), newCluster("cluster-2")
	controller, _ := newTestScheduleGroupController(t, cluster1, cluster2, policy, group,
		newRayCluster("alice", workers["alice"]), newRayCluster("bob", workers["bob"]))
	controller.MultiClusterCapacity = true
	ctx := context.Background()

	clusterList := &v1alpha1.ClusterList{Items: []v1alpha1.Cluster{*cluster1, *cluster2}}
	require.NoError(t, controller.scheduleGroupToTheClusterWithAvailableResources(ctx, policy, group, clusterList))

	for name, expected := range workers {
		rayCluster := &unstructured.Unstructured{}
		rayCluster.SetGroupVersionKind(rayv1.SchemeGroupVersion.WithKind(RayClusterKind))
		require.NoError(t, controller.Client.Get(ctx, types.NamespacedName{Namespace: "test-ns", Name: name}, rayCluster))
		placement := spreadPlacement(ctx, rayCluster)
		require.NotNil(t, placement, name)
		placed := int32(0)
		for _, podReqReplicas := range placement {
			for podReqName, replicas := range podReqReplicas {
				if strings.HasPrefix(podReqName, RayWorkerPod) {
					placed += replicas
				}
			}
		}
		assert.Equal(t, expected, placed, "worker replicas placed for "+name)
	}
}

// TestSpreadPlacementUpgradesLegacyRayWorkerPodRequestNames checks that the spread annotation of a Ray cluster placed
// by an older version, whose worker group pod request names lack the Ray cluster name, is read with current names.
func TestSpreadPlacementUpgradesLegacyRayWorkerPodRequestNames(t *testing.T) {
	head := RayHeadPod + ":alice:test-ns"
	worker := rayWorkerPodRequestName("alice", "workergroup", "test-ns")
	expected := map[string]map[string]int32{
		"cluster-1": {head: 1, worker: 2},
		"cluster-2": {worker: 2},
	}
	for name, workerInAnnotation := range map[string]string{
		"legacy":  RayWorkerPod + ":workergroup:test-ns",
		"current": worker,
	} {
		t.Run(name, func(t *testing.T) {
			rayCluster := &unstructured.Unstructured{}
			rayCluster.SetGroupVersionKind(rayv1.SchemeGroupVersion.WithKind(RayClusterKind))
			rayCluster.SetNamespace("test-ns")
			rayCluster.SetName("alice")
			rayCluster.SetAnnotations(map[string]string{SpreadAcrossAnnotation: "cluster-1=1@" + head +
				",cluster-1=2@" + workerInAnnotation + ",cluster-2=2@" + workerInAnnotation + "::Divide"})
			assert.Equal(t, expected, spreadPlacement(context.Background(), rayCluster))
		})
	}
}

// TestSpreadPlacementUpgradesLegacyComponentPodRequestNames checks that the spread annotation of a
// DynamoGraphDeployment, JobSet or Milvus placed by an older version, whose component pod request names lack the
// object name, is read with current names.
func TestSpreadPlacementUpgradesLegacyComponentPodRequestNames(t *testing.T) {
	for _, tc := range []struct {
		kind       string
		components [2]string
	}{
		{DynamoGraphDeploymentKind, [2]string{"Frontend", "VllmDecodeWorker"}},
		{JobSetKind, [2]string{"driver", "workers"}},
		{MilvusKind, [2]string{"datanode", "querynode"}},
	} {
		first := componentPodRequestName(tc.kind, "obj-a", tc.components[0], "team-a")
		second := componentPodRequestName(tc.kind, "obj-a", tc.components[1], "team-a")
		expected := map[string]map[string]int32{
			"cluster-1": {first: 1, second: 2},
			"cluster-2": {second: 2},
		}
		for name, inAnnotation := range map[string][2]string{
			"legacy":  {tc.kind + ":" + tc.components[0] + ":team-a", tc.kind + ":" + tc.components[1] + ":team-a"},
			"current": {first, second},
		} {
			t.Run(tc.kind+"/"+name, func(t *testing.T) {
				obj := &unstructured.Unstructured{}
				obj.SetGroupVersionKind(schema.GroupVersionKind{Group: "example.com", Version: "v1", Kind: tc.kind})
				obj.SetNamespace("team-a")
				obj.SetName("obj-a")
				obj.SetAnnotations(map[string]string{SpreadAcrossAnnotation: "cluster-1=1@" + inAnnotation[0] +
					",cluster-1=2@" + inAnnotation[1] + ",cluster-2=2@" + inAnnotation[1] + "::Divide"})
				assert.Equal(t, expected, spreadPlacement(context.Background(), obj))
			})
		}
	}
}

// TestReservationsReleasedOnGroupDelete checks that deleting a schedule group reaches Reconcile, which releases the
// group's reservations, rather than leaving them to hold capacity until they expire.
func TestReservationsReleasedOnGroupDelete(t *testing.T) {
	policy := &policyv1alpha1.SchedulePolicy{ObjectMeta: v1.ObjectMeta{Name: "test-policy"}}
	group := &policyv1alpha1.ScheduleGroup{ObjectMeta: v1.ObjectMeta{Namespace: "test-ns", Name: "group"}}
	controller, _ := newTestScheduleGroupController(t, policy, group)
	clock := time.Now()
	controller.CapacityReservations = newTestCapacityReservations(DefaultCapacityReservationTTL, &clock)
	controller.CapacityReservations.Add(capacityReservationKey(group), "cluster-1",
		[]*PodRequest{gpuPodRequest("Deployment:a:test-ns", 1, "1")})

	require.NoError(t, controller.Client.Delete(context.Background(), group))
	assert.True(t, isGroupPolicyPredicate().Delete(event.DeleteEvent{Object: group}),
		"group deletion should be reconciled")
	result, err := controller.Reconcile(context.Background(),
		reconcile.Request{NamespacedName: types.NamespacedName{Namespace: "test-ns", Name: "group"}})
	require.NoError(t, err)
	assert.Equal(t, reconcile.Result{}, result)
	assert.Empty(t, controller.CapacityReservations.reservedPodReqs("cluster-1", ""))
}

// mustPodReqsOfObjects returns the pod requests of obj placed on cluster, failing t if its DRA claims can't
// be fetched.
func mustPodReqsOfObjects(
	t *testing.T, controller *ScheduleGroupController, ctx context.Context, obj *unstructured.Unstructured, cluster string,
) []*PodRequest {
	t.Helper()
	podReqs, err := controller.podReqsOfObjects(ctx, []*unstructured.Unstructured{obj}, cluster)
	require.NoError(t, err)
	return podReqs
}

// TestClaimsFetchErrorDefersPlacement checks that a transient error fetching a pod's DRA claim template defers
// the group's placement with a ClaimsFetchError, rather than judging fit without the claim, and in particular
// doesn't move the group to an autoscaled cluster.
func TestClaimsFetchErrorDefersPlacement(t *testing.T) {
	cluster := &v1alpha1.Cluster{
		ObjectMeta: v1.ObjectMeta{Name: "cluster-1", Labels: map[string]string{"kubernetes.io/metadata.name": "cluster-1"}},
		Status: v1alpha1.ClusterStatus{
			Conditions:     []v1alpha1.ClusterCondition{{Type: v1alpha1.ClusterReady, Status: v1.ConditionTrue}},
			LastUpdateTime: v1.Now(),
			AvailableResources: map[string]corev1.ResourceList{"node-1": {
				corev1.ResourceCPU: resource.MustParse("16"), corev1.ResourceMemory: resource.MustParse("64Gi"),
			}},
		},
	}
	autoscaled := cluster.DeepCopy()
	autoscaled.Name = "cluster-2"
	autoscaled.Labels = map[string]string{"kubernetes.io/metadata.name": "cluster-2"}
	autoscaled.Status.Autoscaled = true
	clusters := &v1alpha1.ClusterList{Items: []v1alpha1.Cluster{*cluster, *autoscaled}}
	policy := &policyv1alpha1.SchedulePolicy{ObjectMeta: v1.ObjectMeta{Name: "test-policy"}}
	replicas := int32(1)
	podSpec := *gpuPodRequest("a", 1, "0").PodSpec
	podSpec.ResourceClaims = []corev1.PodResourceClaim{{Name: "gpu", ResourceClaimTemplateName: ptr.To("gpu")}}
	deployment := &appsv1.Deployment{
		ObjectMeta: v1.ObjectMeta{Namespace: "test-ns", Name: "a"},
		Spec: appsv1.DeploymentSpec{
			Replicas: &replicas,
			Selector: &v1.LabelSelector{MatchLabels: map[string]string{"app": "a"}},
			Template: corev1.PodTemplateSpec{ObjectMeta: v1.ObjectMeta{Labels: map[string]string{"app": "a"}}, Spec: podSpec},
		},
	}
	group := &policyv1alpha1.ScheduleGroup{
		ObjectMeta: v1.ObjectMeta{Name: "group"},
		Policy:     policyv1alpha1.NamespacedName{Name: "test-policy"},
		ObjectRefs: []policyv1alpha1.ObjectRef{{
			GroupVersionKind: v1.GroupVersionKind{Group: "apps", Version: "v1", Kind: "Deployment"},
			NamespacedName:   policyv1alpha1.NamespacedName{Namespace: "test-ns", Name: "a"},
		}},
	}
	controller, recorder := newTestScheduleGroupController(t, cluster, autoscaled, policy, group, deployment)
	transient := errors.New("service unavailable")
	controller.Client = interceptor.NewClient(controller.Client.(client.WithWatch), interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if _, ok := obj.(*resourcev1.ResourceClaimTemplate); ok {
				return transient
			}
			return c.Get(ctx, key, obj, opts...)
		},
	})

	err := controller.scheduleGroupToTheClusterWithAvailableResources(context.Background(), policy, group, clusters)

	var claimsErr *ClaimsFetchError
	require.True(t, errors.As(err, &claimsErr), "expected ClaimsFetchError, got %v", err)
	assert.ErrorIs(t, err, transient)
	assert.Empty(t, recorder.events)
	fresh := &policyv1alpha1.ScheduleGroup{}
	require.NoError(t, controller.Client.Get(context.Background(), types.NamespacedName{Name: "group"}, fresh))
	assert.False(t, fresh.Scheduled)

	// A group update still falls back to the group's current cluster, which doesn't depend on its pods fitting.
	fresh.Labels = map[string]string{TargetClusterLabelKey: "cluster-1", GroupUpdateRescheduleKey: "true"}
	require.NoError(t, controller.Client.Update(context.Background(), fresh))
	err = controller.scheduleGroupToTheClusterWithAvailableResources(context.Background(), policy, fresh, clusters)
	require.NoError(t, err)
	require.NoError(t, controller.Client.Get(context.Background(), types.NamespacedName{Name: "group"}, fresh))
	assert.True(t, fresh.Scheduled)
	assert.Equal(t, "cluster-1", fresh.GetLabels()[TargetClusterLabelKey], "not moved to the autoscaled cluster")
}

// TestAvailableNodesLessReservationsWithAllRequestInUse checks that a reserved pod whose AllocationMode=All claim
// the agent already reports as allocated still has its resources subtracted: the devices in use may be its own.
func TestAvailableNodesLessReservationsWithAllRequestInUse(t *testing.T) {
	cluster := &v1alpha1.Cluster{
		ObjectMeta: v1.ObjectMeta{Name: "c1"},
		Status: v1alpha1.ClusterStatus{
			AvailableResources: map[string]corev1.ResourceList{
				"node-1": {corev1.ResourceCPU: resource.MustParse("8"), corev1.ResourceMemory: resource.MustParse("32Gi")},
			},
			// gpu-0 is reported allocated, to the reserved pod.
			AvailableResourceSlicesSpecs: map[string]map[string]resourcev1.ResourceSliceSpec{
				"node-1": gpuDeviceSlice("node-1", "gpu-1"),
			},
			CapacityResourceSlicesSpecs: map[string]map[string]resourcev1.ResourceSliceSpec{
				"node-1": gpuDeviceSlice("node-1", "gpu-0", "gpu-1"),
			},
		},
	}
	podReq := gpuPodRequest("Deployment:a:ns", 1, "0")
	podReq.Claims = &PodClaims{ResClaimTemplates: []resourcev1.ResourceClaimTemplate{{Spec: resourcev1.ResourceClaimTemplateSpec{
		Spec: resourcev1.ResourceClaimSpec{Devices: resourcev1.DeviceClaim{Requests: []resourcev1.DeviceRequest{{
			Name: "all", Exactly: &resourcev1.ExactDeviceRequest{DeviceClassName: NvidiaDRAGPUDeviceClass, AllocationMode: "All"},
		}}}},
	}}}}

	nodes := availableNodesLess(cluster, []*PodRequest{podReq})

	require.Len(t, nodes, 1)
	assert.Equal(t, int64(7000), nodes[0].cpu)
	assert.Empty(t, nodes[0].slicesSpecs[NvidiaDRAGPUDeviceClass].Devices)
	assert.False(t, podReq.Claims.Placed, "the reserved pod request is left unchanged")
}
