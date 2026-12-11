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
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"sigs.k8s.io/controller-runtime/pkg/client"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"

	"k8s.io/apimachinery/pkg/runtime/schema"

	policyv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/policy/v1alpha1"
	"github.com/elotl-nova/elotl-nova/pkg/e2etest"
	elotlk8s "github.com/elotl-nova/elotl-nova/pkg/kubernetes"
	"github.com/elotl-nova/elotl-nova/pkg/nova"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
)

const defaultReschedulingTimeout = 360 * time.Second

// rescheduleEnv bundles the clients the rescheduling tests need: the
// control plane, the two leased workload agents, and a lookup from
// Nova Cluster name to agent, since the scheduler decides at runtime
// which cluster a workload lands on.
type rescheduleEnv struct {
	cp     *ControlPlaneClients
	agent1 *AgentClient
	agent2 *AgentClient
	agents map[string]*AgentClient
}

// newRescheduleEnv leases a control plane and two workload clusters
// from the Kind pool.
func newRescheduleEnv(t *testing.T) *rescheduleEnv {
	f := NewKindFixture(t, 2)
	env := &rescheduleEnv{
		cp:     f.ControlPlane(),
		agent1: f.Agent(1),
		agent2: f.Agent(2),
	}
	env.agents = map[string]*AgentClient{
		env.agent1.ClusterName(): env.agent1,
		env.agent2.ClusterName(): env.agent2,
	}
	return env
}

// agentFor returns the leased agent for the Nova Cluster CR with the
// given name.
func (e *rescheduleEnv) agentFor(t *testing.T, cluster string) *AgentClient {
	t.Helper()
	agent, ok := e.agents[cluster]
	if !ok {
		t.Fatalf("no leased agent for cluster %q", cluster)
	}
	return agent
}

func (e *rescheduleEnv) clusterClient(t *testing.T, cluster string) *kubernetes.Clientset {
	t.Helper()
	return e.agentFor(t, cluster).Cluster()
}

func (e *rescheduleEnv) clusterRuntimeClient(t *testing.T, cluster string) client.Client {
	t.Helper()
	return e.agentFor(t, cluster).Runtime()
}

// taintClusterNodes lists and taints all nodes in cluster, returning the node list.
func (e *rescheduleEnv) taintClusterNodes(ctx context.Context, t *testing.T, cluster string) []corev1.Node {
	t.Helper()
	kc := e.clusterClient(t, cluster)
	nodesResp, err := kc.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	require.NoError(t, err)
	nodes := nodesResp.Items
	require.Greater(t, len(nodes), 0)
	for _, node := range nodes {
		taintNodeAndWaitForAgentReportingIt(ctx, t, cluster, node.Name, kc, e.cp.ClusterCRDClient())
	}
	return nodes
}

// registerUntaintCleanup registers a t.Cleanup that untaints nodes in
// cluster.  Node taints live on the workload cluster itself and are
// not removed by the fixture teardown, so without this they would
// dirty the pool cluster for its next lease.
func (e *rescheduleEnv) registerUntaintCleanup(t *testing.T, cluster string, nodes []corev1.Node) {
	t.Helper()
	t.Cleanup(func() {
		kc := e.clusterClient(t, cluster)
		for _, node := range nodes {
			if err := unTaintNode(t, kc, node.Name); err != nil {
				t.Errorf("cleanup: untaint node %s on %s: %v", node.Name, cluster, err)
			}
		}
	})
}

// cleanupPolicy registers a t.Cleanup that removes the policy from
// the Nova API.
func (e *rescheduleEnv) cleanupPolicy(t *testing.T, policy *policyv1alpha1.SchedulePolicy) {
	t.Helper()
	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), cleanupTimeout)
		defer cleanCancel()
		if err := client.IgnoreNotFound(e.cp.RuntimeClient().Delete(cleanCtx, policy)); err != nil {
			t.Errorf("cleanup: delete %s: %v", policy.GetName(), err)
		}
	})
}

// cleanupScheduledObject registers a t.Cleanup that removes obj from
// the Nova API and waits for it to disappear from both workload
// clusters so the leased pool clusters are returned clean.
func (e *rescheduleEnv) cleanupScheduledObject(t *testing.T, obj client.Object, gvk schema.GroupVersionKind) {
	t.Helper()
	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), cleanupTimeout)
		defer cleanCancel()
		if err := client.IgnoreNotFound(e.cp.RuntimeClient().Delete(cleanCtx, obj)); err != nil {
			t.Errorf("cleanup: delete %s %s/%s: %v",
				gvk.Kind, obj.GetNamespace(), obj.GetName(), err)
		}
		for _, agent := range []*AgentClient{e.agent1, e.agent2} {
			waitCtx, waitCancel := context.WithTimeout(context.Background(), defaultReschedulingTimeout)
			_ = waitForObjectDeletion(waitCtx, t, agent.Runtime(),
				obj.GetNamespace(), obj.GetName(), gvk, defaultReschedulingTimeout)
			waitCancel()
		}
	})
}

func TestReschedulingOnInsufficientResourcesForPod(t *testing.T) {
	// In this test, we:
	// 1. Create a schedule policy in Nova with .spec.groupScheduling = true and no direct cluster assignment
	// (.spec.assignment.singleCluster = "")
	// 2. Create a pod in Nova with resource request that can fit on either workload cluster
	// 3. Tainting only node in the cluster where pod landed
	// 4. Now, we manually update pod.status.conditions with "Insufficient resources" condition, which should trigger rescheduling
	// 5. Because we tainted a node in the cluster where pod runs, we know that the pod will be rescheduled to another cluster
	// 6. We wait until pod runs in new cluster
	env := newRescheduleEnv(t)
	ctx, cancel := defaultContext()
	defer cancel()
	groupPolicy := &policyv1alpha1.SchedulePolicy{}
	elotlk8s.LoadResourceFromYaml(t, "testdata/group_policy_no_cluster.yaml", groupPolicy)

	require.NoError(t, env.cp.RuntimeClient().Create(ctx, groupPolicy))
	env.cleanupPolicy(t, groupPolicy)

	pod1 := &corev1.Pod{}
	elotlk8s.LoadResourceFromYaml(t, "testdata/group_pod_5.yaml", pod1)
	require.NoError(t, env.cp.RuntimeClient().Create(ctx, pod1))
	podGVK := metav1.GroupVersionKind{Group: "", Version: "v1", Kind: "Pod"}
	env.cleanupScheduledObject(t, pod1, schema.GroupVersionKind(podGVK))

	require.NoError(t, e2etest.WaitForPodInPhasePoll(ctx, t, env.cp.NovaClient(), pod1.GetNamespace(), pod1.GetName(), corev1.PodRunning, defaultReschedulingTimeout))
	require.NoError(t, env.cp.RuntimeClient().Get(ctx, types.NamespacedName{Name: pod1.GetName(), Namespace: pod1.GetNamespace()}, pod1))
	cluster := pod1.GetLabels()[nova.TargetClusterLabelKey]
	if cluster == "" {
		t.Fatalf("pod should have cluster label")
	}
	nodes := env.taintClusterNodes(ctx, t, cluster)
	env.registerUntaintCleanup(t, cluster, nodes)
	failPodToTriggerRescheduling(
		t,
		env.cp.RuntimeClient(),
		env.clusterRuntimeClient(t, cluster),
		pod1.GetNamespace(),
		pod1.GetName(),
	)

	podRef := policyv1alpha1.ObjectRef{
		GroupVersionKind: podGVK,
		NamespacedName: policyv1alpha1.NamespacedName{
			Namespace: pod1.GetNamespace(),
			Name:      pod1.GetName(),
		},
	}

	// check for rescheduling triggered; since test may miss seeing GroupNotScheduled, it checks below that pod is running on other cluster
	t.Logf("waiting to see group go into not scheduled state or default rescheduling timeout %v", defaultReschedulingTimeout)
	_ = waitForOwningGroupStatus(ctx, t, env.cp.RuntimeClient(), podRef, defaultReschedulingTimeout, GroupNotScheduled)

	// let's wait for pod running again
	require.NoError(t, e2etest.WaitForPodInPhasePoll(ctx, t, env.cp.NovaClient(), pod1.GetNamespace(), pod1.GetName(), corev1.PodRunning, defaultReschedulingTimeout))

	// let's see if schedule policy is marked as scheduled again
	require.NoError(t, waitForOwningGroupStatus(ctx, t, env.cp.RuntimeClient(), podRef, defaultReschedulingTimeout, GroupScheduled))

	// let's check that pod1 is now running on a different cluster
	require.NoError(t, env.cp.RuntimeClient().Get(ctx, types.NamespacedName{Name: pod1.GetName(), Namespace: pod1.GetNamespace()}, pod1))
	newCluster := pod1.GetLabels()[nova.TargetClusterLabelKey]
	require.NotEqual(t, cluster, newCluster)

	kc := env.clusterClient(t, cluster)
	for _, node := range nodes {
		unTaintNodeAndWaitForAgentReportingIt(ctx, t, cluster, node.Name, kc, env.cp.ClusterCRDClient())
	}
}

func TestReschedulingOnMinimumReplicasUnavailable(t *testing.T) {
	skipOnCloudProvider(t)
	// In this test, we:
	// 1. Create a schedule policy in Nova with .spec.groupScheduling = true and no direct cluster assignment
	// (.spec.assignment.singleCluster = "")
	// 2. Create a deployment in Nova with resource request that can fit on either workload cluster
	// 3. Update deployment label in Nova, it should be synced to the workload cluster deployment, without rescheduling of a whole group
	// 4. Taint the node where the deployment landed
	// 5. Set deploy.status.conditions with "MinimumReplicasUnavailable" condition, which triggers rescheduling
	// 6. Because we tainted a node in the cluster where deployment runs, we know that the pod will be rescheduled to another cluster
	// 7. We wait until deployment runs in new cluster
	env := newRescheduleEnv(t)
	ctx, cancel := defaultContext()
	defer cancel()
	groupPolicy := &policyv1alpha1.SchedulePolicy{}
	elotlk8s.LoadResourceFromYaml(t, "testdata/group_policy_no_cluster_deploy.yaml", groupPolicy)

	require.NoError(t, env.cp.RuntimeClient().Create(ctx, groupPolicy))
	env.cleanupPolicy(t, groupPolicy)

	deploy := &appsv1.Deployment{}
	elotlk8s.LoadResourceFromYaml(t, "testdata/group_deploy_5.yaml", deploy)
	require.NoError(t, env.cp.RuntimeClient().Create(ctx, deploy))
	deployGVK := metav1.GroupVersionKind{Group: "apps", Version: "v1", Kind: "Deployment"}
	env.cleanupScheduledObject(t, deploy, schema.GroupVersionKind(deployGVK))

	require.NoError(t, e2etest.WaitForDeploymentRunning(ctx, t, env.cp.NovaClient(), deploy.GetNamespace(), deploy.GetName(), *deploy.Spec.Replicas, defaultReschedulingTimeout))

	deployRef := policyv1alpha1.ObjectRef{
		GroupVersionKind: deployGVK,
		NamespacedName: policyv1alpha1.NamespacedName{
			Namespace: deploy.GetNamespace(),
			Name:      deploy.GetName(),
		},
	}

	// rescheduling shouldn't be triggered
	require.NoError(t, waitForOwningGroupStatus(ctx, t, env.cp.RuntimeClient(), deployRef, defaultReschedulingTimeout, GroupScheduled))
	// update a deployment label, rescheduling shouldn't be trigger, but deployment synced
	require.NoError(t, env.cp.RuntimeClient().Get(ctx, types.NamespacedName{Name: deploy.GetName(), Namespace: deploy.GetNamespace()}, deploy))
	cluster := deploy.GetLabels()[nova.TargetClusterLabelKey]
	deployLabels := deploy.GetLabels()
	deployLabels["foo"] = "bar"
	deploy.SetLabels(deployLabels)
	require.NoError(t, env.cp.RuntimeClient().Update(ctx, deploy))
	if cluster == "" {
		t.Fatalf("deploy should have cluster label")
	}
	requireDeploymentHasLabel(ctx, t, env.clusterRuntimeClient(t, cluster), deploy.GetNamespace(), deploy.GetName(), "foo", "bar")
	nodes := env.taintClusterNodes(ctx, t, cluster)
	env.registerUntaintCleanup(t, cluster, nodes)
	failDeploymentToTriggerRescheduling(t, env.clusterRuntimeClient(t, cluster), deploy.GetNamespace(), deploy.GetName())

	// check for rescheduling triggered; test may miss seeing GroupNotScheduled, so it checks deployment is running on other cluster
	_ = waitForOwningGroupStatus(ctx, t, env.cp.RuntimeClient(), deployRef, defaultReschedulingTimeout, GroupNotScheduled)

	// let's wait for deployment running again
	require.NoError(t, e2etest.WaitForDeploymentRunning(ctx, t, env.cp.NovaClient(), deploy.GetNamespace(), deploy.GetName(), *deploy.Spec.Replicas, defaultReschedulingTimeout))

	// let's see if schedule policy is marked as scheduled again
	require.NoError(t, waitForOwningGroupStatus(ctx, t, env.cp.RuntimeClient(), deployRef, defaultReschedulingTimeout, GroupScheduled))

	// let's check that deployment is now running on a different cluster
	require.NoError(t, env.cp.RuntimeClient().Get(ctx, types.NamespacedName{Name: deploy.GetName(), Namespace: deploy.GetNamespace()}, deploy))
	newCluster := deploy.GetLabels()[nova.TargetClusterLabelKey]
	require.NotEqual(t, cluster, newCluster)

	kc := env.clusterClient(t, cluster)
	for _, node := range nodes {
		unTaintNodeAndWaitForAgentReportingIt(ctx, t, cluster, node.Name, kc, env.cp.ClusterCRDClient())
	}
}

func TestReschedulingOnJobPodUnschedulable(t *testing.T) {
	skipOnCloudProvider(t)
	// In this test, we:
	// 1. Create a schedule policy in Nova with no direct cluster assignment
	// 2. Create a long-running Job
	// 3. Taint the nodes in the cluster where the Job's pod landed
	// 4. Mark the Job's running pod as Unschedulable and update the Job status,
	//    which triggers rescheduling (jobRescheduleTrigger + checkIfPodsHavePending)
	// 5. We wait until the Job runs on a different cluster
	env := newRescheduleEnv(t)
	ctx, cancel := defaultContext()
	defer cancel()
	groupPolicy := &policyv1alpha1.SchedulePolicy{}
	elotlk8s.LoadResourceFromYaml(t, "testdata/group_policy_no_cluster_job.yaml", groupPolicy)

	require.NoError(t, env.cp.RuntimeClient().Create(ctx, groupPolicy))
	env.cleanupPolicy(t, groupPolicy)

	job := &batchv1.Job{}
	elotlk8s.LoadResourceFromYaml(t, "testdata/group_job.yaml", job)
	require.NoError(t, env.cp.RuntimeClient().Create(ctx, job))
	jobGVK := metav1.GroupVersionKind{Group: "batch", Version: "v1", Kind: "Job"}
	env.cleanupScheduledObject(t, job, schema.GroupVersionKind(jobGVK))

	jobRef := policyv1alpha1.ObjectRef{
		GroupVersionKind: jobGVK,
		NamespacedName: policyv1alpha1.NamespacedName{
			Namespace: job.GetNamespace(),
			Name:      job.GetName(),
		},
	}

	// wait for the schedule group to be scheduled, then find the cluster
	require.NoError(t, waitForOwningGroupStatus(ctx, t, env.cp.RuntimeClient(), jobRef, defaultReschedulingTimeout, GroupScheduled))
	require.NoError(t, env.cp.RuntimeClient().Get(ctx, types.NamespacedName{Name: job.GetName(), Namespace: job.GetNamespace()}, job))
	cluster := job.GetLabels()[nova.TargetClusterLabelKey]
	if cluster == "" {
		t.Fatalf("job should have cluster label")
	}

	// wait for the Job's pod to be running on that cluster
	require.NoError(t, waitForJobPodRunning(ctx, t, env.clusterRuntimeClient(t, cluster), job.GetNamespace(), job.GetName(), defaultReschedulingTimeout))

	nodes := env.taintClusterNodes(ctx, t, cluster)
	env.registerUntaintCleanup(t, cluster, nodes)
	failJobToTriggerRescheduling(t, env.cp.RuntimeClient(), env.clusterRuntimeClient(t, cluster), job.GetNamespace(), job.GetName())

	// check for rescheduling triggered; test may miss seeing GroupNotScheduled, so it waits for the job to be retargeted instead
	require.NoError(t, waitForJobToLeaveCluster(
		ctx, t, env.cp.RuntimeClient(), env.clusterRuntimeClient(t, cluster), jobRef, cluster, defaultReschedulingTimeout,
	), "job was not rescheduled away from %s", cluster)

	// let's wait for schedule policy to be marked as scheduled again
	require.NoError(t, waitForOwningGroupStatus(ctx, t, env.cp.RuntimeClient(), jobRef, defaultReschedulingTimeout, GroupScheduled))

	// let's check that the job is now scheduled on a different cluster
	require.NoError(t, env.cp.RuntimeClient().Get(ctx, types.NamespacedName{Name: job.GetName(), Namespace: job.GetNamespace()}, job))
	newCluster := job.GetLabels()[nova.TargetClusterLabelKey]
	require.NotEqual(t, cluster, newCluster)

	// wait for the Job's pod to be running on the new cluster
	require.NoError(t, waitForJobPodRunning(ctx, t, env.clusterRuntimeClient(t, newCluster), job.GetNamespace(), job.GetName(), defaultReschedulingTimeout))

	kc := env.clusterClient(t, cluster)
	for _, node := range nodes {
		unTaintNodeAndWaitForAgentReportingIt(ctx, t, cluster, node.Name, kc, env.cp.ClusterCRDClient())
	}
}

func TestReschedulingTriggeredByUser(t *testing.T) {
	skipOnCloudProvider(t)
	env := newRescheduleEnv(t)
	cases := []struct {
		name      string
		pod1File  string
		pod2File  string
		groupFile string
	}{
		{
			name:      "schedule policy grouping disabled",
			pod1File:  "testdata/group_pod_1.yaml",
			pod2File:  "testdata/group_pod_2.yaml",
			groupFile: "testdata/no_group_policy_test_worker_1.yaml",
		},
		{
			name:      "schedule policy grouping enabled",
			pod1File:  "testdata/group_pod_3.yaml",
			pod2File:  "testdata/group_pod_4.yaml",
			groupFile: "testdata/group_policy_test_worker_1.yaml",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// user can trigger rescheduling by changing `.spec.assignment.singleCluster` value
			ctx, cancel := defaultContext()
			defer cancel()
			podGVK := schema.GroupVersionKind{Group: "", Version: "v1", Kind: "Pod"}
			groupPolicy := &policyv1alpha1.SchedulePolicy{}
			elotlk8s.LoadResourceFromYaml(t, tc.groupFile, groupPolicy)
			// Pin the policy to the first workload cluster; the
			// pool cluster names are only known at runtime.
			groupPolicy.Spec.ClusterSelector = metav1.LabelSelector{
				MatchLabels: map[string]string{"kubernetes.io/metadata.name": env.agent1.ClusterName()},
			}

			assert.NoError(t, env.cp.RuntimeClient().Create(ctx, groupPolicy))
			waitForPolicyGrouping(ctx, t, env.cp.RuntimeClient(), groupPolicy.GetName())
			env.cleanupPolicy(t, groupPolicy)
			policyRef := types.NamespacedName{Namespace: groupPolicy.GetNamespace(), Name: groupPolicy.GetName()}

			pod1 := &corev1.Pod{}
			pod2 := &corev1.Pod{}
			elotlk8s.LoadResourceFromYaml(t, tc.pod1File, pod1)
			elotlk8s.LoadResourceFromYaml(t, tc.pod2File, pod2)
			assert.NoError(t, env.cp.RuntimeClient().Create(ctx, pod1))
			assert.NoError(t, env.cp.RuntimeClient().Create(ctx, pod2))
			env.cleanupScheduledObject(t, pod1, podGVK)
			env.cleanupScheduledObject(t, pod2, podGVK)

			assert.NoError(t, e2etest.WaitForPodInPhasePoll(ctx, t, env.cp.NovaClient(), pod1.GetNamespace(), pod1.GetName(), corev1.PodRunning, defaultReschedulingTimeout))
			assert.NoError(t, e2etest.WaitForPodInPhasePoll(ctx, t, env.cp.NovaClient(), pod2.GetNamespace(), pod2.GetName(), corev1.PodRunning, defaultReschedulingTimeout))
			assert.NoError(t, e2etest.WaitForPodInPhase(ctx, t, env.agent1.Cluster(), pod1.GetNamespace(), pod1.GetName(), corev1.PodRunning, defaultReschedulingTimeout))
			assert.NoError(t, e2etest.WaitForPodInPhase(ctx, t, env.agent1.Cluster(), pod2.GetNamespace(), pod2.GetName(), corev1.PodRunning, defaultReschedulingTimeout))

			// now, let change the policy's cluster selector to the second workload cluster
			freshPolicy := &policyv1alpha1.SchedulePolicy{}
			assert.NoError(t, env.cp.RuntimeClient().Get(ctx, policyRef, freshPolicy))

			freshPolicy.Spec.ClusterSelector = metav1.LabelSelector{
				MatchLabels: map[string]string{"kubernetes.io/metadata.name": env.agent2.ClusterName()},
			}
			assert.NoError(t, env.cp.RuntimeClient().Update(ctx, freshPolicy))

			// pods should be removed from the first workload cluster first
			assert.NoError(t, waitForObjectDeletion(ctx, t, env.agent1.Runtime(), pod1.GetNamespace(), pod1.GetName(), podGVK, defaultReschedulingTimeout))
			assert.NoError(t, waitForObjectDeletion(ctx, t, env.agent1.Runtime(), pod2.GetNamespace(), pod2.GetName(), podGVK, defaultReschedulingTimeout))

			// wait for the nova-scheduler to assign both pods to the second workload cluster (target-cluster label)
			// before checking it — avoids a race where the deletion on the first cluster completes
			// before the scheduler has written the second cluster's schedule CM.
			waitForTargetCluster := func(pod *corev1.Pod, want string) error {
				return e2etest.PollUntilTimeout(ctx, 2*time.Second, defaultReschedulingTimeout, false, func(_ context.Context) (bool, error) {
					fresh := &corev1.Pod{}
					if err := env.cp.RuntimeClient().Get(ctx, types.NamespacedName{Name: pod.GetName(), Namespace: pod.GetNamespace()}, fresh); err != nil {
						return false, err
					}
					got := fresh.GetLabels()[nova.TargetClusterLabelKey]
					t.Logf("pod %s/%s target-cluster: %q (want %q)", pod.GetNamespace(), pod.GetName(), got, want)
					return got == want, nil
				})
			}
			assert.NoError(t, waitForTargetCluster(pod1, env.agent2.ClusterName()))
			assert.NoError(t, waitForTargetCluster(pod2, env.agent2.ClusterName()))

			// wait for both pods running on the second workload cluster concurrently so each has the full timeout
			var wg sync.WaitGroup
			wg2Errs := make([]error, 2)
			for i, pod := range []*corev1.Pod{pod1, pod2} {
				wg.Add(1)
				go func(i int, pod *corev1.Pod) {
					defer wg.Done()
					wg2Errs[i] = e2etest.WaitForPodInPhasePoll(ctx, t, env.agent2.Cluster(), pod.GetNamespace(), pod.GetName(), corev1.PodRunning, defaultReschedulingTimeout)
				}(i, pod)
			}
			wg.Wait()
			assert.NoError(t, wg2Errs[0])
			assert.NoError(t, wg2Errs[1])
		})
	}
}
