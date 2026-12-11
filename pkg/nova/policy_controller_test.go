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
	"time"

	"github.com/elotl-nova/elotl-nova/pkg/kubernetes"
	apierrors "k8s.io/apimachinery/pkg/api/errors"

	clusterv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/cluster/v1alpha1"

	policyv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/policy/v1alpha1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	runtimefake "sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func newPolicyControllerWithFakeClient(t *testing.T) (*PolicyController, client.WithWatch) {
	fakeClient := runtimefake.NewClientBuilder().Build()
	err := policyv1alpha1.Install(fakeClient.Scheme())
	assert.NoError(t, err)
	fakeDynamicClient := newFakeDynamicClient()

	// add policyController to controller manager
	policyController := &PolicyController{
		Client:        fakeClient,
		DynamicClient: fakeDynamicClient,
	}
	return policyController, fakeClient
}

func setupPodScheduleUsingOldPolicy(
	t *testing.T,
	policyController *PolicyController,
	fakeClient client.WithWatch,
	oldPolicy *policyv1alpha1.SchedulePolicy,
) *policyv1alpha1.ScheduleGroup {
	err := fakeClient.Create(context.TODO(), oldPolicy)
	assert.NoError(t, err)

	// Test is not mocking pod update to add ForceGroupByKey
	samplePod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-pod",
			Namespace: "test-namespace",
			Labels: map[string]string{
				ForceGroupByKey: "pod-test-namespace-test-pod",
			},
		},
	}
	obj, err := runtime.DefaultUnstructuredConverter.ToUnstructured(samplePod)
	assert.NoError(t, err)
	uns := &unstructured.Unstructured{Object: obj}
	uns.SetKind(PodKind)

	schedule, err := newScheduleForWorkload("cluster1", uns, oldPolicy, nil)
	assert.NoError(t, err)
	err = fakeClient.Create(context.TODO(), schedule)
	assert.NoError(t, err)

	scheduleGroupScheduled := newGroupForPolicy(oldPolicy, "1")
	scheduleGroupScheduled.Scheduled = true
	err = fakeClient.Create(context.TODO(), scheduleGroupScheduled)
	assert.NoError(t, err)

	return scheduleGroupScheduled
}

func TestOnUpdate(t *testing.T) {
	policyController, fakeClient := newPolicyControllerWithFakeClient(t)
	_ = clusterv1alpha1.Install(fakeClient.Scheme())
	assert.NoError(t, fakeClient.Create(context.TODO(), &clusterv1alpha1.Cluster{
		ObjectMeta: metav1.ObjectMeta{
			Name: "cluster1",
			Labels: map[string]string{
				clusterNameLabel:   "cluster1",
				k8sVersionLabel:    "v1.22.0",
				cloudProviderLabel: "kind",
			},
		},
		Spec: clusterv1alpha1.ClusterSpec{
			Name:              "cluster1",
			KubernetesVersion: "v1.22.0",
			Provider:          "kind",
			KubernetesCluster: "cluster1",
		},
	}))
	assert.NoError(t, fakeClient.Create(context.TODO(), &clusterv1alpha1.Cluster{
		ObjectMeta: metav1.ObjectMeta{
			Name: "cluster2",
			Labels: map[string]string{
				clusterNameLabel:   "cluster2",
				k8sVersionLabel:    "v1.22.0",
				cloudProviderLabel: "kind",
			},
		},
		Spec: clusterv1alpha1.ClusterSpec{
			Name:              "cluster2",
			KubernetesVersion: "v1.22.0",
			Provider:          "kind",
			KubernetesCluster: "cluster2",
		},
	}))

	oldPolicy := &policyv1alpha1.SchedulePolicy{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test-policy",
		},
		Spec: policyv1alpha1.SchedulePolicySpec{
			ResourceSelectors: policyv1alpha1.ResourceSelectors{
				LabelSelectors: []metav1.LabelSelector{},
			},
			ClusterSelector: metav1.LabelSelector{
				MatchLabels: map[string]string{
					"kubernetes.io/metadata.name": "cluster1",
				},
			},
			// Test is not using policyController.onAdd to add ForceGroupByKey
			GroupBy: &policyv1alpha1.GroupBy{LabelKey: ForceGroupByKey},
		},
	}
	newPolicy := oldPolicy.DeepCopy()
	assert.NotNil(t, newPolicy)
	newPolicy.Spec.ClusterSelector = metav1.LabelSelector{
		MatchLabels: map[string]string{
			"kubernetes.io/metadata.name": "cluster2",
		},
	}

	// Returns schedule group associated with policy marked as scheduled
	sg := setupPodScheduleUsingOldPolicy(t, policyController, fakeClient, oldPolicy)
	assert.True(t, sg.Scheduled)

	oldPolicyObject, err := runtime.DefaultUnstructuredConverter.ToUnstructured(oldPolicy)
	assert.NoError(t, err)
	oldPolicyUnstructured := &unstructured.Unstructured{Object: oldPolicyObject}

	newPolicyObject, err := runtime.DefaultUnstructuredConverter.ToUnstructured(newPolicy)
	assert.NoError(t, err)
	newPolicyUnstructured := &unstructured.Unstructured{Object: newPolicyObject}

	policyController.onUpdate(oldPolicyUnstructured, newPolicyUnstructured)

	freshSG := &policyv1alpha1.ScheduleGroup{}
	assert.NoError(t, fakeClient.Get(context.TODO(), types.NamespacedName{Name: sg.GetName(), Namespace: sg.GetNamespace()}, freshSG))
	assert.False(t, freshSG.Scheduled) // Check that onUpdate marked the schedule group associated with the policy as unscheduled
	assert.NoError(t, err)
}

func TestPolicyController_OnUpdate2(t *testing.T) {
	clusters := []*clusterv1alpha1.Cluster{
		{
			ObjectMeta: metav1.ObjectMeta{
				Name: "cluster1",
				Labels: map[string]string{
					clusterNameLabel:   "cluster1",
					k8sVersionLabel:    "v1.22.0",
					cloudProviderLabel: "kind",
				},
			},
			Spec: clusterv1alpha1.ClusterSpec{
				Name:              "cluster1",
				KubernetesVersion: "v1.22.0",
				Provider:          "kind",
				KubernetesCluster: "cluster1",
			},
		},
		{
			ObjectMeta: metav1.ObjectMeta{
				Name: "cluster2",
				Labels: map[string]string{
					clusterNameLabel:   "cluster2",
					k8sVersionLabel:    "v1.22.0",
					cloudProviderLabel: "kind",
				},
			},
			Spec: clusterv1alpha1.ClusterSpec{
				Name:              "cluster2",
				KubernetesVersion: "v1.22.0",
				Provider:          "kind",
				KubernetesCluster: "cluster2",
			},
		},
		{
			ObjectMeta: metav1.ObjectMeta{
				Name: "cluster3",
				Labels: map[string]string{
					clusterNameLabel:   "cluster3",
					k8sVersionLabel:    "v1.25.0",
					cloudProviderLabel: "kind",
				},
			},
			Spec: clusterv1alpha1.ClusterSpec{
				Name:              "cluster3",
				KubernetesVersion: "v1.25.0",
				Provider:          "kind",
				KubernetesCluster: "cluster3",
			},
		},
	}

	cases := []struct {
		name                          string
		oldPolicyPath                 string
		newPolicyPath                 string
		objectsToCreateBeforeOnUpdate func(newPolicy, oldPolicy *policyv1alpha1.SchedulePolicy, policyController *PolicyController) []client.Object
		expectPostOnUpdate            func(t *testing.T, c client.WithWatch, newPolicy *policyv1alpha1.SchedulePolicy)
	}{
		{
			name:          "cluster selector changed should reschedule",
			oldPolicyPath: "testdata/policy_onupdate_1.yaml", // policy has ForceGroupByKey since Test is not using policyController.onAdd to add
			newPolicyPath: "testdata/policy_onupdate_2.yaml", // policy has ForceGroupByKey since Test is not using policyController.onAdd to add
			objectsToCreateBeforeOnUpdate: func(newPolicy, oldPolicy *policyv1alpha1.SchedulePolicy, policyController *PolicyController) []client.Object {
				// Test is not mocking pod update to add ForceGroupByKey
				samplePod := &corev1.Pod{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "test-pod",
						Namespace: "test-namespace",
						Labels: map[string]string{
							ForceGroupByKey: "pod-test-namespace-test-pod",
						},
					},
				}
				obj, err := runtime.DefaultUnstructuredConverter.ToUnstructured(samplePod)
				assert.NoError(t, err)
				uns := &unstructured.Unstructured{Object: obj}
				uns.SetKind(PodKind)

				schedule, err := newScheduleForWorkload("cluster3", uns, oldPolicy, nil)
				assert.NoError(t, err)

				scheduleGroupScheduled := newGroupForPolicy(oldPolicy, "1")
				scheduleGroupScheduled.Scheduled = true
				return []client.Object{schedule, scheduleGroupScheduled}
			},
			expectPostOnUpdate: func(t *testing.T, c client.WithWatch, newPolicy *policyv1alpha1.SchedulePolicy) {
				sg := newGroupForPolicy(newPolicy, "1")
				freshSG := &policyv1alpha1.ScheduleGroup{}
				assert.NoError(t, c.Get(context.TODO(), types.NamespacedName{Name: sg.GetName(), Namespace: sg.GetNamespace()}, freshSG))
				assert.False(t, freshSG.Scheduled) // Check that update marked the schedule group associated with the policy as unscheduled
			},
		},
		{
			name:          "spreadConstraints changed",
			oldPolicyPath: "testdata/spread_constraints_changed_1.yaml",
			newPolicyPath: "testdata/spread_constraints_changed_2.yaml",
			objectsToCreateBeforeOnUpdate: func(newPolicy, oldPolicy *policyv1alpha1.SchedulePolicy, policyController *PolicyController) []client.Object {
				scheduleGroupScheduled := newGroupForPolicy(newPolicy, "1")
				scheduleGroupScheduled.Scheduled = true
				otherPolicy := newPolicy.DeepCopy()
				otherPolicy.SetName("different-policy")
				otherGroup := newGroupForPolicy(otherPolicy, "1")
				otherGroup.Scheduled = true
				return []client.Object{scheduleGroupScheduled, otherGroup}
			},
			expectPostOnUpdate: func(t *testing.T, c client.WithWatch, newPolicy *policyv1alpha1.SchedulePolicy) {
				sg := newGroupForPolicy(newPolicy, "1")
				freshSG := &policyv1alpha1.ScheduleGroup{}
				assert.NoError(t, c.Get(context.TODO(), types.NamespacedName{Name: sg.GetName(), Namespace: sg.GetNamespace()}, freshSG))
				assert.False(t, freshSG.Scheduled) // Check that update marked the schedule group associated with the policy as unscheduled

				otherSG := &policyv1alpha1.ScheduleGroup{}
				assert.NoError(t, c.Get(context.TODO(), types.NamespacedName{Name: "different-policy-1", Namespace: ""}, otherSG))
				// unchanged?
				assert.True(t, otherSG.Scheduled)
			},
		},
		{
			name:          "cluster selector changed no need to reschedule",
			oldPolicyPath: "testdata/policy_onupdate_1.yaml", // policy has ForceGroupByKey since Test is not using policyController.onAdd to add
			newPolicyPath: "testdata/policy_onupdate_2.yaml", // policy has ForceGroupByKey since Test is not using policyController.onAdd to add
			objectsToCreateBeforeOnUpdate: func(newPolicy, oldPolicy *policyv1alpha1.SchedulePolicy, policyController *PolicyController) []client.Object {
				samplePod := &corev1.Pod{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "test-pod",
						Namespace: "test-namespace",
					},
				}
				obj, err := runtime.DefaultUnstructuredConverter.ToUnstructured(samplePod)
				assert.NoError(t, err)
				uns := &unstructured.Unstructured{Object: obj}
				uns.SetKind(PodKind)

				schedule, err := newScheduleForWorkload("cluster1", uns, oldPolicy, nil)
				assert.NoError(t, err)
				return []client.Object{schedule}
			},
			expectPostOnUpdate: func(t *testing.T, c client.WithWatch, newPolicy *policyv1alpha1.SchedulePolicy) {
				schedule := &corev1.ConfigMap{}
				err := c.Get(context.TODO(), types.NamespacedName{Namespace: clusterNamespace("cluster3"), Name: scheduleName("Pod", "test-namespace", "test-pod")}, schedule)
				assert.Error(t, err)
				assert.True(t, apierrors.IsNotFound(err))
				schedule1, schedule2 := &corev1.ConfigMap{}, &corev1.ConfigMap{}
				cluster2Err := c.Get(context.TODO(), types.NamespacedName{Namespace: clusterNamespace("cluster2"), Name: scheduleName("Pod", "test-namespace", "test-pod")}, schedule2)
				cluster1Err := c.Get(context.TODO(), types.NamespacedName{Namespace: clusterNamespace("cluster1"), Name: scheduleName("Pod", "test-namespace", "test-pod")}, schedule1)
				assert.NoError(t, cluster1Err)
				assert.Error(t, cluster2Err)
				assert.True(t, apierrors.IsNotFound(cluster2Err))
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			policyController, fakeClient := newPolicyControllerWithFakeClient(t)
			assert.NoError(t, clusterv1alpha1.Install(fakeClient.Scheme()))

			// GIVEN
			for _, cluster := range clusters {
				cluster.SetResourceVersion("")
				assert.NoError(t, fakeClient.Create(context.TODO(), cluster))
			}
			oldPolicy := &policyv1alpha1.SchedulePolicy{}
			newPolicy := &policyv1alpha1.SchedulePolicy{}
			kubernetes.LoadResourceFromYaml(t, tc.oldPolicyPath, oldPolicy)
			kubernetes.LoadResourceFromYaml(t, tc.newPolicyPath, newPolicy)
			oldPolicyUnstr, err := toUnstructured(oldPolicy)
			assert.NoError(t, err)
			newPolicyUnstr, err := toUnstructured(newPolicy)
			assert.NoError(t, err)

			for _, obj := range tc.objectsToCreateBeforeOnUpdate(newPolicy, oldPolicy, policyController) {
				assert.NoError(t, fakeClient.Create(context.TODO(), obj))
			}

			// WHEN
			policyController.onUpdate(oldPolicyUnstr, newPolicyUnstr)

			// THEN
			tc.expectPostOnUpdate(t, fakeClient, newPolicy)
		})
	}
}

// testPolicy returns a SchedulePolicy named name. A non-empty groupBy turns grouping on.
func testPolicy(name, groupBy string) *policyv1alpha1.SchedulePolicy {
	policy := &policyv1alpha1.SchedulePolicy{ObjectMeta: metav1.ObjectMeta{Name: name}}
	if groupBy != "" {
		policy.Spec.GroupBy = &policyv1alpha1.GroupBy{LabelKey: groupBy}
	}
	return policy
}

// asUnstructured converts a policy to the unstructured form the informer passes to the handlers.
func asUnstructured(t *testing.T, policy *policyv1alpha1.SchedulePolicy) *unstructured.Unstructured {
	t.Helper()
	u, err := toUnstructured(policy)
	require.NoError(t, err)
	return u
}

// scheduledGroup returns a scheduled ScheduleGroup belonging to policy.
func scheduledGroup(policy *policyv1alpha1.SchedulePolicy, ind string) *policyv1alpha1.ScheduleGroup {
	group := newGroupForPolicy(policy, ind)
	group.Scheduled = true
	return group
}

func getGroup(t *testing.T, c client.Client, name string) *policyv1alpha1.ScheduleGroup {
	t.Helper()
	group := &policyv1alpha1.ScheduleGroup{}
	require.NoError(t, c.Get(context.Background(), types.NamespacedName{Name: name}, group))
	return group
}

// onAdd turns grouping on for new policies that don't set groupBy.
func TestPolicyControllerOnAdd(t *testing.T) {
	t.Run("adds the default groupBy to a policy without one", func(t *testing.T) {
		policyController, fakeClient := newPolicyControllerWithFakeClient(t)
		policy := testPolicy("web", "")
		require.NoError(t, fakeClient.Create(context.Background(), policy))

		policyController.onAdd(asUnstructured(t, policy))

		got := &policyv1alpha1.SchedulePolicy{}
		require.NoError(t, fakeClient.Get(context.Background(), types.NamespacedName{Name: "web"}, got))
		require.NotNil(t, got.Spec.GroupBy)
		assert.Equal(t, ForceGroupByKey, got.Spec.GroupBy.LabelKey)
	})

	t.Run("keeps a groupBy the policy already sets", func(t *testing.T) {
		policyController, fakeClient := newPolicyControllerWithFakeClient(t)
		policy := testPolicy("web", "app")
		require.NoError(t, fakeClient.Create(context.Background(), policy))

		policyController.onAdd(asUnstructured(t, policy))

		got := &policyv1alpha1.SchedulePolicy{}
		require.NoError(t, fakeClient.Get(context.Background(), types.NamespacedName{Name: "web"}, got))
		assert.Equal(t, "app", got.Spec.GroupBy.LabelKey)
	})
}

// onDelete deletes the schedule groups of a deleted policy, and only those.
func TestPolicyControllerOnDelete(t *testing.T) {
	policyController, fakeClient := newPolicyControllerWithFakeClient(t)
	web, api := testPolicy("web", "app"), testPolicy("api", "app")
	require.NoError(t, fakeClient.Create(context.Background(), scheduledGroup(web, "1")))
	require.NoError(t, fakeClient.Create(context.Background(), scheduledGroup(web, "2")))
	require.NoError(t, fakeClient.Create(context.Background(), scheduledGroup(api, "1")))

	policyController.onDelete(asUnstructured(t, web))

	groups := &policyv1alpha1.ScheduleGroupList{}
	require.NoError(t, fakeClient.List(context.Background(), groups))
	require.Len(t, groups.Items, 1)
	assert.Equal(t, "api-1", groups.Items[0].Name)
}

// onUpdate reschedules a policy's groups only when a change affects placement. The cases where it
// does reschedule because the cluster selector or spread constraints changed are covered above.
func TestPolicyControllerOnUpdateReschedulesOnlyWhenNeeded(t *testing.T) {
	// update creates a scheduled group for oldPolicy, runs onUpdate and returns
	// whether the group is still scheduled.
	update := func(t *testing.T, oldPolicy, newPolicy *policyv1alpha1.SchedulePolicy) bool {
		policyController, fakeClient := newPolicyControllerWithFakeClient(t)
		require.NoError(t, fakeClient.Create(context.Background(), scheduledGroup(oldPolicy, "1")))

		policyController.onUpdate(asUnstructured(t, oldPolicy), asUnstructured(t, newPolicy))

		return getGroup(t, fakeClient, oldPolicy.Name+"-1").Scheduled
	}

	t.Run("keeps groups when nothing affecting placement changed", func(t *testing.T) {
		oldPolicy := testPolicy("web", "app")
		newPolicy := oldPolicy.DeepCopy()
		newPolicy.Labels = map[string]string{"team": "frontend"}

		assert.True(t, update(t, oldPolicy, newPolicy))
	})

	t.Run("keeps groups of a policy without grouping", func(t *testing.T) {
		assert.True(t, update(t, testPolicy("web", ""), testPolicy("web", "")))
	})

	// The cluster registration controller sets this annotation when clusters join or leave.
	t.Run("reschedules groups when cluster membership changed", func(t *testing.T) {
		oldPolicy := testPolicy("web", "app")
		newPolicy := oldPolicy.DeepCopy()
		newPolicy.Annotations = map[string]string{novaClusterMembershipChanged: "1"}

		assert.False(t, update(t, oldPolicy, newPolicy))
	})

	t.Run("reschedules groups when cluster membership changed again", func(t *testing.T) {
		oldPolicy := testPolicy("web", "app")
		oldPolicy.Annotations = map[string]string{novaClusterMembershipChanged: "1"}
		newPolicy := oldPolicy.DeepCopy()
		newPolicy.Annotations[novaClusterMembershipChanged] = "2"

		assert.False(t, update(t, oldPolicy, newPolicy))
	})

	t.Run("ignores a nil policy", func(t *testing.T) {
		policyController, _ := newPolicyControllerWithFakeClient(t)

		assert.NotPanics(t, func() { policyController.onUpdate(nil, asUnstructured(t, testPolicy("web", "app"))) })
	})
}

// Start watches SchedulePolicies through the dynamic client and runs the handlers above until
// its context is cancelled.
func TestPolicyControllerStart(t *testing.T) {
	policy := testPolicy("web", "")
	policyController, fakeClient := newPolicyControllerWithFakeClient(t)
	require.NoError(t, fakeClient.Create(context.Background(), policy))
	policyController.DynamicClient = newFakeDynamicClient(policy)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() { done <- policyController.Start(ctx) }()

	// The existing policy is delivered to onAdd, which adds the default groupBy.
	assert.Eventually(t, func() bool {
		got := &policyv1alpha1.SchedulePolicy{}
		return fakeClient.Get(context.Background(), types.NamespacedName{Name: "web"}, got) == nil && got.Spec.GroupBy != nil
	}, 10*time.Second, 50*time.Millisecond)

	cancel()
	assert.NoError(t, <-done)
}
