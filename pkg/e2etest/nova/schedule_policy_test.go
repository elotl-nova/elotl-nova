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
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"

	"github.com/elotl-nova/elotl-nova/pkg/apis/policy/v1alpha1"
	"github.com/elotl-nova/elotl-nova/pkg/e2etest"
	elotlk8s "github.com/elotl-nova/elotl-nova/pkg/kubernetes"
	"github.com/elotl-nova/elotl-nova/pkg/nova"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const podDeletionWaitTime = 60
const podCreationWaitTime = 120

const (
	scheduleWait          = 60 * time.Second
	noScheduleWait        = 20 * time.Second
	annotationClusterName = "kind-workload-1"
)

func loadPodfilename(t *testing.T, filename string) *unstructured.Unstructured {
	t.Helper()
	u := &unstructured.Unstructured{}
	elotlk8s.LoadResourceFromYaml(t, filename, u)
	u.SetNamespace("default")
	return u
}

// scheduleNamespace returns the namespace holding the schedules of
// clusterName on the control plane (see clusterNamespace in pkg/nova).
func scheduleNamespace(clusterName string) string {
	return fmt.Sprintf("elotl-cluster-%s", elotlk8s.ComputeHashFromString(clusterName))
}

func objectRef(u *unstructured.Unstructured) v1alpha1.ObjectRef {
	return v1alpha1.ObjectRef{
		GroupVersionKind: metav1.GroupVersionKind{
			Version: "v1",
			Kind:    u.GetKind(),
		},
		NamespacedName: v1alpha1.NamespacedName{
			Namespace: u.GetNamespace(),
			Name:      u.GetName(),
		},
	}
}

// groupHasRef returns a polling condition that is true when a
// ScheduleGroup referencing obj already exists.
func groupHasRef(c client.Client, obj v1alpha1.ObjectRef) func(ctx context.Context) (bool, error) {
	return func(ctx context.Context) (bool, error) {
		groups := &v1alpha1.ScheduleGroupList{}
		if err := c.List(ctx, groups); err != nil {
			return false, err
		}
		for i := range groups.Items {
			if nova.GroupHasObjectRefAlready(&groups.Items[i], obj) {
				return true, nil
			}
		}
		return false, nil
	}
}

// deleteObject deletes obj via the Nova API, ignoring NotFound.
func deleteObject(c client.Client, obj client.Object) func() {
	return func() {
		cleanCtx, cancel := context.WithTimeout(context.Background(), cleanupTimeout)
		defer cancel()
		_ = client.IgnoreNotFound(c.Delete(cleanCtx, obj))
	}
}

// TestSchedulePolicy verifies control-plane scheduling behavior on a
// KindFixture with only a control plane installed (no agents, no
// registered clusters).  The observable control-plane behavior is
// asserted instead of workload replication: unmatched objects produce
// no ScheduleGroup, the cluster annotation produces a pending schedule
// ConfigMap in the cluster namespace (and the target-cluster label on
// the pod), and a policy-matched pod produces an unscheduled
// ScheduleGroup.
func TestSchedulePolicy(t *testing.T) {
	f := NewKindFixture(t, 0)
	if f.ExistingClusters() {
		// The subtests need a control plane with no registered clusters.
		t.Skip("skipping test: needs a control plane without registered workload clusters")
	}
	cp := f.ControlPlane()
	novaClient := cp.RuntimeClient()
	novaClientSet := cp.NovaClient()
	ctx := t.Context()

	policy := &unstructured.Unstructured{}
	elotlk8s.LoadResourceFromYaml(t, "testdata/schedule_policy.yaml", policy)
	require.NoError(t, novaClient.Create(ctx, policy))
	waitForPolicyGrouping(ctx, t, novaClient, policy.GetName())
	t.Cleanup(func() {
		cleanCtx, cancel := context.WithTimeout(context.Background(), cleanupTimeout)
		defer cancel()
		if err := client.IgnoreNotFound(novaClient.Delete(cleanCtx, policy)); err != nil {
			t.Errorf("cleanup: delete policy: %v", err)
		}
	})

	t.Run("creating a pod without any annotation and label creates no schedule", func(t *testing.T) {
		pod := loadPodfilename(t, "testdata/pod_no_annotation_no_label.yaml")
		require.NoError(t, novaClient.Create(ctx, pod))
		require.Error(t, e2etest.PollUntilTimeout(
			ctx, time.Second, noScheduleWait, true,
			groupHasRef(novaClient, objectRef(pod)),
		), "no schedule group should reference the unmatched pod")
		require.NoError(t, novaClient.Delete(ctx, pod))
	})

	t.Run("creating a configmap with label creates no schedule", func(t *testing.T) {
		configMap := loadPodfilename(t, "testdata/configmap_with_label.yaml")
		require.NoError(t, novaClient.Create(ctx, configMap))
		require.Error(t, e2etest.PollUntilTimeout(
			ctx, time.Second, noScheduleWait, true,
			groupHasRef(novaClient, objectRef(configMap)),
		), "no schedule group should reference the configmap")
		require.NoError(t, novaClient.Delete(ctx, configMap))
	})

	t.Run("creating pod with annotation creates a pending schedule", func(t *testing.T) {
		pod := loadPodfilename(t, "testdata/pod_with_cluster_annotation.yaml")
		require.NoError(t, novaClient.Create(ctx, pod))
		t.Cleanup(deleteObject(novaClient, pod))

		// the pod is labeled with its target cluster in the Nova API
		require.NoError(t, e2etest.PollUntilTimeout(
			ctx, time.Second, scheduleWait, true,
			func(ctx context.Context) (bool, error) {
				podCopy := &corev1.Pod{}
				if err := novaClient.Get(ctx, types.NamespacedName{
					Namespace: pod.GetNamespace(), Name: pod.GetName(),
				}, podCopy); err != nil {
					return false, err
				}
				return podCopy.Labels[nova.TargetClusterLabelKey] == annotationClusterName, nil
			},
		), "pod should get the %q label", nova.TargetClusterLabelKey)

		// the cluster namespace and a pending schedule ConfigMap are
		// created on the control plane, without any registered cluster
		schedNs := scheduleNamespace(annotationClusterName)
		scheduleName := scheduleConfigMapName(pod.GetNamespace(), pod.GetName())
		require.NoError(t, e2etest.PollUntilTimeout(
			ctx, time.Second, scheduleWait, true,
			func(ctx context.Context) (bool, error) {
				schedule, err := novaClientSet.CoreV1().ConfigMaps(
					schedNs).Get(ctx, scheduleName, metav1.GetOptions{})
				if err != nil {
					return false, err
				}
				return schedule.Data["status"] == nova.SchedulePending, nil
			},
		), "pending schedule ConfigMap should exist in %s", schedNs)

		ns, err := novaClientSet.CoreV1().Namespaces().Get(
			ctx, schedNs, metav1.GetOptions{})
		require.NoError(t, err, "getting cluster namespace")
		require.Equal(t, annotationClusterName,
			ns.Annotations[nova.OriginalClusterNameAnnotation],
			"cluster namespace should map back to the cluster name")

		// deleting the workload starts deletion of its schedule; the
		// ConfigMap carries the agent finalizer, so without an agent
		// it only reaches the terminating state
		require.NoError(t, novaClient.Delete(ctx, pod))
		require.NoError(t, e2etest.PollUntilTimeout(
			ctx, time.Second, scheduleWait, true,
			func(ctx context.Context) (bool, error) {
				schedule, err := novaClientSet.CoreV1().ConfigMaps(
					schedNs).Get(ctx, scheduleName, metav1.GetOptions{})
				if err != nil {
					return false, err
				}
				return !schedule.GetDeletionTimestamp().IsZero(), nil
			},
		), "schedule ConfigMap should be deleted with the workload")
	})

	t.Run("creating pod with matched labels creates an unscheduled schedule group", func(t *testing.T) {
		pod := loadPodfilename(t, "testdata/pod_with_cluster_labels.yaml")
		require.NoError(t, novaClient.Create(ctx, pod))
		t.Cleanup(deleteObject(novaClient, pod))

		// with no registered cluster the group exists but stays unscheduled
		require.NoError(t, waitForOwningGroupStatus(
			ctx, t, novaClient, objectRef(pod), scheduleWait,
			GroupNotScheduled,
		))
	})
}

// newSchedulePolicy builds a SchedulePolicy matching Pods with the
// given label in the default namespace.  An empty clusterSelector
// matches all connected clusters.
func newSchedulePolicy(name, label string, clusterSelector metav1.LabelSelector) *v1alpha1.SchedulePolicy {
	return &v1alpha1.SchedulePolicy{
		ObjectMeta: metav1.ObjectMeta{
			Name: name,
		},
		Spec: v1alpha1.SchedulePolicySpec{
			NamespaceSelector: metav1.LabelSelector{
				MatchLabels: map[string]string{
					"kubernetes.io/metadata.name": "default",
				},
			},
			ClusterSelector: clusterSelector,
			ResourceSelectors: v1alpha1.ResourceSelectors{
				LabelSelectors: []metav1.LabelSelector{
					{MatchLabels: map[string]string{"label": label}},
				},
				Kinds: []v1alpha1.GroupVersionKind{
					{Version: "v1", Kind: "Pod"},
				},
			},
		},
	}
}

// TestSchedulePolicyWorkloadScheduling restores the agent-dependent
// coverage removed from TestSchedulePolicy: workloads replicated to
// leased workload clusters, retargeting via policy updates, and
// taint-based cluster selection.  It uses the KindFixture with two
// agent clusters.
func TestSchedulePolicyWorkloadScheduling(t *testing.T) {
	f := NewKindFixture(t, 2)
	cp := f.ControlPlane()
	novaClient := cp.RuntimeClient()
	cluster1, cluster2 := f.Agent(1), f.Agent(2)
	cluster1Name := cluster1.ClusterName()
	cluster2Name := cluster2.ClusterName()
	ctx := t.Context()

	podGVK := schema.GroupVersionKind{Group: "", Version: "v1", Kind: "pod"}

	policy := newSchedulePolicy("kind-schedule-policy", "value", metav1.LabelSelector{
		MatchLabels: map[string]string{
			"kubernetes.io/metadata.name": cluster1Name,
		},
	})
	require.NoError(t, novaClient.Create(ctx, policy))
	waitForPolicyGrouping(ctx, t, novaClient, policy.GetName())
	t.Cleanup(func() {
		cleanCtx, cancel := context.WithTimeout(context.Background(), cleanupTimeout)
		defer cancel()
		if err := client.IgnoreNotFound(novaClient.Delete(cleanCtx, policy)); err != nil {
			t.Errorf("cleanup: delete policy: %v", err)
		}
	})

	t.Run("creating pod with annotation, workload should be scheduled", func(t *testing.T) {
		pod := loadPodfilename(t, "testdata/pod_with_cluster_annotation.yaml")
		pod.SetAnnotations(map[string]string{nova.ClusterAnnotationKey: cluster1Name})
		require.NoError(t, novaClient.Create(ctx, pod))
		require.NoError(t, e2etest.PollUntilTimeout(
			ctx,
			time.Second,
			podCreationWaitTime*time.Second,
			true,
			isObjectSynced(t, cluster1.Runtime(), pod.GetNamespace(), pod.GetName(), pod)),
		)
		require.NoError(t, novaClient.Delete(ctx, pod))
		require.NoError(t,
			waitForObjectDeletion(
				ctx,
				t,
				cluster1.Runtime(),
				pod.GetNamespace(),
				pod.GetName(),
				podGVK,
				podDeletionWaitTime*time.Second,
			),
		)
	})

	t.Run("creating pod with matched labels, workload should be retargeted by policy update", func(t *testing.T) {
		skipOnCloudProvider(t)
		pod := loadPodfilename(t, "testdata/pod_with_cluster_labels.yaml")
		require.NoError(t, novaClient.Create(ctx, pod))
		t.Cleanup(deleteObject(novaClient, pod))
		require.NoError(t, e2etest.PollUntilTimeout(
			ctx,
			time.Second,
			podCreationWaitTime*time.Second,
			true,
			isObjectSynced(t, cluster1.Runtime(), pod.GetNamespace(), pod.GetName(), pod)),
		)

		// update target cluster in policy
		oldPolicy := &v1alpha1.SchedulePolicy{}
		require.NoError(t, novaClient.Get(ctx, types.NamespacedName{
			Name: policy.GetName(),
		}, oldPolicy))
		updatedPolicy := oldPolicy.DeepCopy()
		updatedPolicy.Spec.ClusterSelector = metav1.LabelSelector{
			MatchLabels: map[string]string{
				"kubernetes.io/metadata.name": cluster2Name,
			},
		}
		require.NoError(t, novaClient.Update(ctx, updatedPolicy))

		// pod in cluster 1 should be deleted
		require.NoError(t,
			waitForObjectDeletion(
				ctx,
				t,
				cluster1.Runtime(),
				pod.GetNamespace(),
				pod.GetName(),
				podGVK,
				podDeletionWaitTime*time.Second,
			),
		)

		// pod in cluster 2 should be created
		require.NoError(t, e2etest.PollUntilTimeout(
			ctx,
			time.Second,
			podCreationWaitTime*time.Second,
			true,
			isObjectSynced(t, cluster2.Runtime(), pod.GetNamespace(), pod.GetName(), pod)),
		)

		// deleting the workload removes it from the retargeted cluster
		require.NoError(t, novaClient.Delete(ctx, pod))
		require.NoError(t,
			waitForObjectDeletion(
				ctx,
				t,
				cluster2.Runtime(),
				pod.GetNamespace(),
				pod.GetName(),
				podGVK,
				podDeletionWaitTime*time.Second,
			),
		)
	})

	t.Run("creating pod with matched labels copies it to the cluster where nodes are not tainted", func(t *testing.T) {
		skipOnCloudProvider(t)
		nodesResp, err := cluster2.Cluster().CoreV1().Nodes().List(ctx, metav1.ListOptions{})
		require.NoError(t, err)
		nodes := nodesResp.Items
		require.Greater(t, len(nodes), 0)

		for _, node := range nodes {
			// Taint a node in the second workload cluster
			node.Spec.Taints = append(node.Spec.Taints, corev1.Taint{
				Key:    "key",
				Value:  "val",
				Effect: corev1.TaintEffectNoSchedule,
			})
			_, err = cluster2.Cluster().CoreV1().Nodes().Update(ctx, &node, metav1.UpdateOptions{})
			require.NoError(t, err, "node taint failed")
		}
		t.Cleanup(func() {
			for _, node := range nodes {
				nodeToUntaint, err := cluster2.Cluster().CoreV1().Nodes().Get(ctx, node.Name, metav1.GetOptions{})
				if err != nil {
					t.Logf("cleanup: get node %s: %v", node.Name, err)
					continue
				}
				nodeToUntaint.Spec.Taints = make([]corev1.Taint, 0)
				if _, err := cluster2.Cluster().CoreV1().Nodes().Update(ctx, nodeToUntaint, metav1.UpdateOptions{}); err != nil {
					t.Logf("cleanup: untaint node %s: %v", node.Name, err)
				}
			}
		})

		// create scheduling policy without cluster assignment, so it
		// matches all connected clusters
		policyWOAssignment := newSchedulePolicy(
			"kind-schedule-policy-without-assignment", "value2",
			metav1.LabelSelector{})
		require.NoError(t, novaClient.Create(ctx, policyWOAssignment), "policy creation failed")
		waitForPolicyGrouping(ctx, t, novaClient, policyWOAssignment.GetName())
		t.Cleanup(func() {
			cleanCtx, cancel := context.WithTimeout(context.Background(), cleanupTimeout)
			defer cancel()
			if err := client.IgnoreNotFound(novaClient.Delete(cleanCtx, policyWOAssignment)); err != nil {
				t.Errorf("cleanup: delete policy: %v", err)
			}
		})

		// wait until node taint is synced by nova agent to the Cluster
		// object in the Nova control plane
		require.NoError(t, e2etest.PollUntilTimeout(
			ctx,
			time.Second,
			20*time.Second,
			true,
			func(ctx context.Context) (bool, error) {
				cluster, err := cp.ClusterCRDClient().ClusterV1alpha1().
					Clusters().Get(ctx, cluster2Name, metav1.GetOptions{})
				if err != nil {
					return false, err
				}
				if len(cluster.Status.NodeTaints) > 0 {
					t.Logf("node in cluster %s has taints.", cluster2Name)
					return true, nil
				}
				return false, nil
			},
		))

		// create a pod, make sure pod lands in the first (untainted) cluster
		pod := loadPodfilename(t, "testdata/pod_no_annotation_cluster_label_and_resource_req.yaml")
		require.NoError(t, novaClient.Create(ctx, pod), "pod creation failed")
		t.Cleanup(deleteObject(novaClient, pod))
		require.NoError(t, e2etest.PollUntilTimeout(
			ctx,
			time.Second,
			podCreationWaitTime*time.Second,
			true,
			isObjectSynced(t, cluster1.Runtime(), pod.GetNamespace(), pod.GetName(), pod)),
			"pod is not synced to the untainted cluster",
		)
	})

}

// TestObjectsBeingCleanedInWorkloadClusterProperly verifies that
// group-scheduled pods are removed from their target workload cluster
// when deleted via the Nova API.
func TestObjectsBeingCleanedInWorkloadClusterProperly(t *testing.T) {
	skipOnCloudProvider(t)
	f := NewKindFixture(t, 2)
	cluster1, cluster2 := f.Agent(1), f.Agent(2)
	novaClient := f.ControlPlane().RuntimeClient()
	novaClientSet := f.ControlPlane().NovaClient()
	ctx := t.Context()

	policy := &v1alpha1.SchedulePolicy{
		ObjectMeta: metav1.ObjectMeta{
			Name: "schedule-policy-test-object-deletion",
		},
		Spec: v1alpha1.SchedulePolicySpec{
			NamespaceSelector: metav1.LabelSelector{
				MatchLabels: map[string]string{
					"kubernetes.io/metadata.name": "default",
				},
			},
			ClusterSelector: metav1.LabelSelector{
				MatchExpressions: []metav1.LabelSelectorRequirement{{
					Key:      "kubernetes.io/metadata.name",
					Operator: metav1.LabelSelectorOpIn,
					Values:   []string{cluster1.ClusterName(), cluster2.ClusterName()},
				}},
			},
			GroupBy: &v1alpha1.GroupBy{LabelKey: "group-label"},
			ResourceSelectors: v1alpha1.ResourceSelectors{
				LabelSelectors: []metav1.LabelSelector{
					{MatchLabels: map[string]string{
						"schedule-group-label": "schedule-policy-test-object-deletion",
					}},
				},
			},
		},
	}
	assert.NoError(t, novaClient.Create(ctx, policy))
	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), cleanupTimeout)
		defer cleanCancel()
		if err := client.IgnoreNotFound(novaClient.Delete(cleanCtx, policy)); err != nil {
			t.Errorf("cleanup: delete policy: %v", err)
		}
	})
	timeout := 150 * time.Second
	for i := 0; i < 4; i++ {
		runName := fmt.Sprintf("run-%d", i)
		t.Run(runName, func(t *testing.T) {
			ctx, cancel := defaultContext()
			defer cancel()
			pod := &corev1.Pod{}
			elotlk8s.LoadResourceFromYaml(t, "testdata/pod_matching_group.yaml", pod)
			labels := pod.GetLabels()
			labels[policy.Spec.GroupBy.LabelKey] = runName
			podName := pod.GetName() + runName
			pod.SetName(podName)
			pod.SetLabels(labels)
			assert.NoError(t, novaClient.Create(ctx, pod))

			name := pod.GetName()
			ns := pod.GetNamespace()
			podRef := types.NamespacedName{Namespace: ns, Name: name}
			podGvk := schema.GroupVersionKind{
				Group:   "",
				Version: "v1",
				Kind:    "Pod",
			}

			assert.NoError(t, e2etest.WaitForPodInPhasePoll(ctx, t, novaClientSet, ns, name, corev1.PodRunning, timeout))
			assert.NoError(t, novaClient.Get(ctx, podRef, pod))
			targetCluster := pod.GetLabels()["nova.elotl.co/target-cluster"]
			require.NotEmpty(t, targetCluster)
			assert.NoError(t, novaClient.Delete(ctx, pod))

			switch targetCluster {
			case cluster1.ClusterName():
				assert.NoError(t, waitForObjectDeletion(ctx, t, cluster1.Runtime(), ns, name, podGvk, timeout))
			case cluster2.ClusterName():
				assert.NoError(t, waitForObjectDeletion(ctx, t, cluster2.Runtime(), ns, name, podGvk, timeout))
			default:
				t.Fatalf("pod %s/%s targeted unexpected cluster %q", ns, name, targetCluster)
			}
		})

	}

}
