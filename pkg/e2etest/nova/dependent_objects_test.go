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

	"github.com/stretchr/testify/require"

	appsv1 "k8s.io/api/apps/v1"
	apiv1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/selection"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"sigs.k8s.io/controller-runtime/pkg/client"

	policyv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/policy/v1alpha1"
	"github.com/elotl-nova/elotl-nova/pkg/e2etest"
	elotlk8s "github.com/elotl-nova/elotl-nova/pkg/kubernetes"
	"github.com/elotl-nova/elotl-nova/pkg/nova"
)

func TestScheduleDependentObjectsWithSingleClusterAssigned(t *testing.T) {
	f := NewKindFixture(t, 1)
	agent := f.Agent(1)
	ctx, cancel := defaultContext()
	defer cancel()

	groupPolicy := loadRetargetedPolicy(t, "testdata/group_policy.yaml", agent.ClusterName(), agent.ClusterName())
	testScheduleGroupWithSingleCluster(ctx, f.ControlPlane().RuntimeClient(),
		agent.Cluster(), agent.Runtime(),
		groupPolicy, t)

}

func groupContainsBothDeploys(group policyv1alpha1.ScheduleGroup, ref1, ref2 policyv1alpha1.ObjectRef) bool {
	count := 0
	for _, objRef := range group.ObjectRefs {
		if nova.ObjRefsEqual(ref1, objRef) || nova.ObjRefsEqual(ref2, objRef) {
			count++
		}
	}
	return count == 2
}

func testScheduleGroupWithSingleCluster(
	ctx context.Context,
	novaRuntimeClient client.Client,
	workloadClusterClient kubernetes.Interface,
	workloadRuntimeClient client.Client,
	groupPolicy *policyv1alpha1.SchedulePolicy,
	t *testing.T,
) {
	// Let's create a schedule policy with cluster assigned and two deployments that match this policy
	require.NoError(t, novaRuntimeClient.Create(ctx, groupPolicy))
	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), cleanupTimeout)
		defer cleanCancel()
		if err := client.IgnoreNotFound(novaRuntimeClient.Delete(cleanCtx, groupPolicy)); err != nil {
			t.Errorf("cleanup: delete groupPolicy: %v", err)
		}
	})
	deploy1 := &appsv1.Deployment{}
	deploy2 := &appsv1.Deployment{}
	elotlk8s.LoadResourceFromYaml(t, "testdata/group_deploy_1.yaml", deploy1)
	deploy1.SetNamespace(apiv1.NamespaceDefault)
	require.NoError(t, novaRuntimeClient.Create(ctx, deploy1))
	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), cleanupTimeout)
		defer cleanCancel()
		if err := client.IgnoreNotFound(novaRuntimeClient.Delete(cleanCtx, deploy1)); err != nil {
			t.Errorf("cleanup: delete deploy1: %v", err)
		}
	})
	deploy1Ref := policyv1alpha1.ObjectRef{
		GroupVersionKind: metav1.GroupVersionKind{
			Group:   "apps",
			Kind:    "Deployment",
			Version: "v1",
		},
		NamespacedName: policyv1alpha1.NamespacedName{
			Namespace: deploy1.GetNamespace(),
			Name:      deploy1.GetName(),
		},
	}

	elotlk8s.LoadResourceFromYaml(t, "testdata/group_deploy_2.yaml", deploy2)
	deploy2.SetNamespace(apiv1.NamespaceDefault)
	require.NoError(t, novaRuntimeClient.Create(ctx, deploy2))
	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), cleanupTimeout)
		defer cleanCancel()
		if err := client.IgnoreNotFound(novaRuntimeClient.Delete(cleanCtx, deploy2)); err != nil {
			t.Errorf("cleanup: delete deploy2: %v", err)
		}
	})
	deploy2Ref := policyv1alpha1.ObjectRef{
		GroupVersionKind: metav1.GroupVersionKind{
			Group:   "apps",
			Kind:    "Deployment",
			Version: "v1",
		},
		NamespacedName: policyv1alpha1.NamespacedName{
			Namespace: deploy2.GetNamespace(),
			Name:      deploy2.GetName(),
		},
	}

	groupSelector := labels.NewSelector()
	r, _ := labels.NewRequirement(nova.SchedulePolicyLabelKey, selection.Equals, []string{groupPolicy.GetName()})
	groupSelector = groupSelector.Add(*r)

	groupName := ""

	// let's check if two deployments were added to the one schedule group
	require.NoError(t, e2etest.PollUntilTimeout(
		ctx,
		time.Second,
		waitTimeout,
		true,
		func(ctx context.Context) (done bool, err error) {
			groupList := &policyv1alpha1.ScheduleGroupList{}
			err = novaRuntimeClient.List(ctx, groupList, &client.ListOptions{
				LabelSelector: groupSelector,
			})
			if err != nil {
				return false, err
			}

			for _, group := range groupList.Items {
				if groupContainsBothDeploys(group, deploy1Ref, deploy2Ref) {
					t.Logf("deploy 1 & 2 refs added to schedule group %s", group.GetName())
					groupName = group.GetName()
					return true, nil
				}
			}

			return false, nil
		},
	))

	// let's see if deployments are running
	require.NoError(t, waitForDeploymentRunning(
		ctx,
		t,
		workloadClusterClient,
		deploy1.GetNamespace(),
		deploy1.GetName(),
		1,
		waitTimeout,
	), "deploy %s should be running in workload cluster 1", deploy1.GetName())
	require.NoError(t, waitForDeploymentRunning(
		ctx,
		t,
		workloadClusterClient,
		deploy2.GetNamespace(),
		deploy2.GetName(),
		1,
		waitTimeout,
	), "deploy %s should be running in workload cluster 1", deploy2.GetName())

	// schedule group has to be marked as scheduled
	require.NoError(t, e2etest.PollUntilTimeout(
		ctx,
		time.Second,
		waitTimeout,
		true,
		func(ctx context.Context) (done bool, err error) {
			sg := &policyv1alpha1.ScheduleGroup{}
			err = novaRuntimeClient.Get(
				ctx,
				types.NamespacedName{
					Name: groupName,
				}, sg)
			if err != nil {
				return false, err
			}
			if sg.Scheduled {
				t.Logf("schedule group %s .scheduled set correctly", sg.GetName())
				return true, nil
			}
			return false, nil
		},
	))

	require.NoError(t, novaRuntimeClient.Delete(ctx, deploy1))
	require.NoError(t, novaRuntimeClient.Delete(ctx, deploy2))

	sg := &policyv1alpha1.ScheduleGroup{}
	require.NoError(t, e2etest.PollUntilTimeout(
		ctx,
		time.Second,
		waitTimeout,
		true,
		func(ctx context.Context) (done bool, err error) {

			err = novaRuntimeClient.Get(
				ctx,
				types.NamespacedName{
					Name: groupName,
				}, sg)
			if err != nil {
				return false, err
			}
			if sg.Scheduled && len(sg.ObjectRefs) == 0 {
				t.Logf("object refs cleaned in schedule group %s", sg.GetName())
				return true, nil
			}
			return false, nil
		},
	), "groupPolicy %s .status.Scheduled should be true, is %v and len(%s.Status.ObjectsRefs should be 0, is %d",
		sg.GetName(), sg.Scheduled, sg.GetName(), len(sg.ObjectRefs))
	require.NoError(t, waitForObjectDeletion(ctx, t, workloadRuntimeClient, deploy1.GetNamespace(), deploy1.GetName(), schema.GroupVersionKind(deploy1Ref.GroupVersionKind), 45*time.Second))
	require.NoError(t, waitForObjectDeletion(ctx, t, workloadRuntimeClient, deploy2.GetNamespace(), deploy2.GetName(), schema.GroupVersionKind(deploy2Ref.GroupVersionKind), 45*time.Second))

	// cleanup policy

}

// nolint
func TestScheduleDependentObjectsWithoutClusterAssigned(t *testing.T) {
	f := NewKindFixture(t, 2)
	clients := fixtureClientSet(f)
	cluster1, cluster2 := f.Agent(1), f.Agent(2)
	ctx, cancel := defaultContext()
	defer cancel()
	// Let's create a schedule policy without cluster assigned and two deployments that match this policy
	groupPolicy2 := loadRetargetedPolicy(t, "testdata/group_policy_without_single_cluster.yaml", cluster1.ClusterName(), cluster2.ClusterName())
	require.NoError(t, clients.novaRuntimeClient.Create(ctx, groupPolicy2))
	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), cleanupTimeout)
		defer cleanCancel()
		if err := client.IgnoreNotFound(clients.novaRuntimeClient.Delete(cleanCtx, groupPolicy2)); err != nil {
			t.Errorf("cleanup: delete groupPolicy2: %v", err)
		}
	})

	sa := &apiv1.ServiceAccount{}
	sa.SetNamespace(apiv1.NamespaceDefault)
	elotlk8s.LoadResourceFromYaml(t, "testdata/group_sa_1.yaml", sa)
	require.NoError(t, clients.novaRuntimeClient.Create(ctx, sa))
	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), cleanupTimeout)
		defer cleanCancel()
		if err := client.IgnoreNotFound(clients.novaRuntimeClient.Delete(cleanCtx, sa)); err != nil {
			t.Errorf("cleanup: delete sa: %v", err)
		}
	})

	cr := &rbacv1.ClusterRole{}
	elotlk8s.LoadResourceFromYaml(t, "testdata/group_cluster_role_1.yaml", cr)
	require.NoError(t, clients.novaRuntimeClient.Create(ctx, cr))
	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), cleanupTimeout)
		defer cleanCancel()
		if err := client.IgnoreNotFound(clients.novaRuntimeClient.Delete(cleanCtx, cr)); err != nil {
			t.Errorf("cleanup: delete cr: %v", err)
		}
	})

	crb := &rbacv1.ClusterRoleBinding{}
	elotlk8s.LoadResourceFromYaml(t, "testdata/group_clusterrolebinding_1.yaml", crb)
	require.NoError(t, clients.novaRuntimeClient.Create(ctx, crb))
	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), cleanupTimeout)
		defer cleanCancel()
		if err := client.IgnoreNotFound(clients.novaRuntimeClient.Delete(cleanCtx, crb)); err != nil {
			t.Errorf("cleanup: delete crb: %v", err)
		}
	})

	saRef := policyv1alpha1.ObjectRef{
		GroupVersionKind: metav1.GroupVersionKind{
			Group:   "",
			Version: "v1",
			Kind:    "ServiceAccount",
		},
		NamespacedName: policyv1alpha1.NamespacedName{
			Namespace: apiv1.NamespaceDefault,
			Name:      sa.GetName(),
		},
	}

	crRef := policyv1alpha1.ObjectRef{
		GroupVersionKind: metav1.GroupVersionKind{
			Group:   "rbac.authorization.k8s.io",
			Version: "v1",
			Kind:    "ClusterRole",
		},
		NamespacedName: policyv1alpha1.NamespacedName{
			Name: cr.GetName(),
		},
	}

	crbRef := policyv1alpha1.ObjectRef{
		GroupVersionKind: metav1.GroupVersionKind{
			Group:   "rbac.authorization.k8s.io",
			Version: "v1",
			Kind:    "ClusterRoleBinding",
		},
		NamespacedName: policyv1alpha1.NamespacedName{
			Name: crb.GetName(),
		},
	}

	deploy3 := &appsv1.Deployment{}
	deploy4 := &appsv1.Deployment{}
	elotlk8s.LoadResourceFromYaml(t, "testdata/group_deploy_3.yaml", deploy3)
	deploy3.SetNamespace("default")
	require.NoError(t, clients.novaRuntimeClient.Create(ctx, deploy3))
	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), cleanupTimeout)
		defer cleanCancel()
		if err := client.IgnoreNotFound(clients.novaRuntimeClient.Delete(cleanCtx, deploy3)); err != nil {
			t.Errorf("cleanup: delete deploy3: %v", err)
		}
	})
	deploy3Ref := policyv1alpha1.ObjectRef{
		GroupVersionKind: metav1.GroupVersionKind{
			Group:   "apps",
			Kind:    "Deployment",
			Version: "v1",
		},
		NamespacedName: policyv1alpha1.NamespacedName{
			Namespace: deploy3.GetNamespace(),
			Name:      deploy3.GetName(),
		},
	}
	cm := &apiv1.ConfigMap{}
	elotlk8s.LoadResourceFromYaml(t, "testdata/group_cm.yaml", cm)
	cm.SetNamespace("default")
	require.NoError(t, clients.novaRuntimeClient.Create(ctx, cm))
	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), cleanupTimeout)
		defer cleanCancel()
		if err := client.IgnoreNotFound(clients.novaRuntimeClient.Delete(cleanCtx, cm)); err != nil {
			t.Errorf("cleanup: delete cm: %v", err)
		}
	})
	cmRef := policyv1alpha1.ObjectRef{
		GroupVersionKind: metav1.GroupVersionKind{
			Group:   "",
			Kind:    "ConfigMap",
			Version: "v1",
		},
		NamespacedName: policyv1alpha1.NamespacedName{
			Namespace: cm.GetNamespace(),
			Name:      cm.GetName(),
		},
	}

	elotlk8s.LoadResourceFromYaml(t, "testdata/group_deploy_4.yaml", deploy4)
	deploy4.SetNamespace("default")
	require.NoError(t, clients.novaRuntimeClient.Create(ctx, deploy4))
	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), cleanupTimeout)
		defer cleanCancel()
		if err := client.IgnoreNotFound(clients.novaRuntimeClient.Delete(cleanCtx, deploy4)); err != nil {
			t.Errorf("cleanup: delete deploy4: %v", err)
		}
	})
	deploy4Ref := policyv1alpha1.ObjectRef{
		GroupVersionKind: metav1.GroupVersionKind{
			Group:   "apps",
			Kind:    "Deployment",
			Version: "v1",
		},
		NamespacedName: policyv1alpha1.NamespacedName{
			Namespace: deploy4.GetNamespace(),
			Name:      deploy4.GetName(),
		},
	}
	groupSelector := labels.NewSelector()
	r, _ := labels.NewRequirement(nova.SchedulePolicyLabelKey, selection.Equals, []string{groupPolicy2.GetName()})
	groupSelector = groupSelector.Add(*r)

	groupName := ""

	// let's see if two deployments were added to the same schedule group
	require.NoError(t, e2etest.PollUntilTimeout(
		ctx,
		time.Second,
		waitTimeout,
		true,
		func(ctx context.Context) (done bool, err error) {

			groupList := &policyv1alpha1.ScheduleGroupList{}
			err = clients.novaRuntimeClient.List(ctx, groupList, &client.ListOptions{
				LabelSelector: groupSelector,
			})

			if err != nil {
				return false, err
			}

			for _, group := range groupList.Items {
				refs := 0
				for _, objRef := range group.ObjectRefs {
					switch {
					case nova.ObjRefsEqual(deploy3Ref, objRef):
						refs++
					case nova.ObjRefsEqual(deploy4Ref, objRef):
						refs++
					case nova.ObjRefsEqual(saRef, objRef):
						refs++
					case nova.ObjRefsEqual(crRef, objRef):
						refs++
					case nova.ObjRefsEqual(crbRef, objRef):
						refs++
					case nova.ObjRefsEqual(cmRef, objRef):
						refs++
					}

				}
				if refs == 6 {
					groupName = group.GetName()
					return true, nil
				}
			}
			return false, nil
		},
	))

	require.NoError(t, waitForDeploymentRunning(
		ctx,
		t,
		clients.novaControlPlaneClient,
		deploy3.GetNamespace(),
		deploy3.GetName(),
		1,
		waitTimeout,
	))
	require.NoError(t, waitForDeploymentRunning(
		ctx,
		t,
		clients.novaControlPlaneClient,
		deploy4.GetNamespace(),
		deploy4.GetName(),
		1,
		waitTimeout,
	))

	err := clients.novaRuntimeClient.Get(ctx, types.NamespacedName{
		Name:      deploy3.GetName(),
		Namespace: deploy3.GetNamespace(),
	}, deploy3)
	require.NoError(t, err)

	cluster := deploy3.GetLabels()[nova.TargetClusterLabelKey]

	// schedule group should be marked as scheduled
	waitForGroupStatus(ctx, t, clients.novaRuntimeClient, groupName, GroupScheduled)

	// let's check if deployments are running in workload cluster
	switch cluster {
	case cluster1.ClusterName():
		require.NoError(t, waitForDeploymentRunning(
			ctx,
			t,
			clients.workload1ClusterClient,
			deploy3.GetNamespace(),
			deploy3.GetName(),
			1,
			waitTimeout,
		))
		require.NoError(t, waitForDeploymentRunning(
			ctx,
			t,
			clients.workload1ClusterClient,
			deploy4.GetNamespace(),
			deploy4.GetName(),
			1,
			waitTimeout,
		))
		require.NoError(
			t, clients.workload1RuntimeClient.Get(
				ctx,
				types.NamespacedName{
					Namespace: sa.GetNamespace(),
					Name:      sa.GetName(),
				},
				sa,
			), "service account should be present in %s", cluster)
		require.NoError(
			t, clients.workload1RuntimeClient.Get(
				ctx,
				types.NamespacedName{Name: cr.GetName()},
				cr,
			), "cluster role should be present in %s", cluster)
		require.NoError(
			t, clients.workload1RuntimeClient.Get(
				ctx,
				types.NamespacedName{Name: crb.GetName()},
				crb,
			), "cluster role binding should be present in %s", cluster)

	case cluster2.ClusterName():
		require.NoError(t, waitForDeploymentRunning(
			ctx,
			t,
			clients.workload2ClusterClient,
			deploy3.GetNamespace(),
			deploy3.GetName(),
			1,
			waitTimeout,
		))
		require.NoError(t, waitForDeploymentRunning(
			ctx,
			t,
			clients.workload2ClusterClient,
			deploy4.GetNamespace(),
			deploy4.GetName(),
			1,
			waitTimeout,
		))
		require.NoError(
			t, clients.workload2RuntimeClient.Get(
				ctx,
				types.NamespacedName{Namespace: sa.GetNamespace(), Name: sa.GetName()},
				sa,
			), "service account should be present in %s", cluster)
		require.NoError(
			t, clients.workload2RuntimeClient.Get(
				ctx,
				types.NamespacedName{Name: cr.GetName()},
				cr,
			), "cluster role should be present in %s", cluster)
		require.NoError(
			t, clients.workload2RuntimeClient.Get(
				ctx,
				types.NamespacedName{Name: crb.GetName()},
				crb,
			), "cluster role binding should be present in %s", cluster)
	default:
		require.NotEmpty(t, cluster, "deploy should be labeled with %s", nova.TargetClusterLabelKey)
	}
	// schedule group should be marked as scheduled
	waitForGroupStatus(ctx, t, clients.novaRuntimeClient, groupName, GroupScheduled)

	// update CM
	cmUpdated := &apiv1.ConfigMap{}
	elotlk8s.LoadResourceFromYaml(t, "testdata/group_cm_updated.yaml", cmUpdated)
	cmUpdated.SetNamespace("default")
	require.NoError(t, clients.novaRuntimeClient.Update(ctx, cmUpdated))
	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), cleanupTimeout)
		defer cleanCancel()
		if err := client.IgnoreNotFound(clients.novaRuntimeClient.Delete(cleanCtx, cmUpdated)); err != nil {
			t.Errorf("cleanup: delete cmUpdated: %v", err)
		}
	})

	// schedule group should be marked as scheduled
	waitForGroupStatus(ctx, t, clients.novaRuntimeClient, groupName, GroupScheduled)

	// let's check if deployments are running in workload cluster
	switch cluster {
	case cluster1.ClusterName():
		require.NoError(t, waitForDeploymentRunning(
			ctx,
			t,
			clients.workload1ClusterClient,
			deploy4.GetNamespace(),
			deploy4.GetName(),
			1,
			waitTimeout,
		))
		cmInWLC := &apiv1.ConfigMap{}
		namespacedName := types.NamespacedName{Name: cmUpdated.GetName(), Namespace: cmUpdated.GetNamespace()}
		require.NoError(
			t, clients.workload1RuntimeClient.Get(
				ctx,
				namespacedName,
				cmInWLC,
			), "configmap should be present in %s", cluster)
		waitForConfigMapData(ctx, t, clients.workload1RuntimeClient, namespacedName, configMapCheck, waitTimeout)

	case cluster2.ClusterName():
		require.NoError(t, waitForDeploymentRunning(
			ctx,
			t,
			clients.workload2ClusterClient,
			deploy4.GetNamespace(),
			deploy4.GetName(),
			1,
			waitTimeout,
		))
		cmInWLC := &apiv1.ConfigMap{}
		namespacedName := types.NamespacedName{Name: cmUpdated.GetName(), Namespace: cmUpdated.GetNamespace()}
		require.NoError(
			t, clients.workload2RuntimeClient.Get(
				ctx,
				namespacedName,
				cmInWLC,
			), "configmap should be present in %s", cluster)
		waitForConfigMapData(ctx, t, clients.workload2RuntimeClient, namespacedName, configMapCheck, waitTimeout)
	default:
		require.NotEmpty(t, cluster, "deploy should be labeled with %s", nova.TargetClusterLabelKey)
	}

	// delete group members so the group transitions to GroupEmptyAndScheduled
	require.NoError(t, clients.novaRuntimeClient.Delete(ctx, deploy3))
	require.NoError(t, clients.novaRuntimeClient.Delete(ctx, deploy4))
	require.NoError(t, clients.novaRuntimeClient.Delete(ctx, sa))
	require.NoError(t, clients.novaRuntimeClient.Delete(ctx, cr))
	require.NoError(t, clients.novaRuntimeClient.Delete(ctx, crb))
	require.NoError(t, clients.novaRuntimeClient.Delete(ctx, cmUpdated))

	waitForGroupStatus(ctx, t, clients.novaRuntimeClient, groupName, GroupEmptyAndScheduled)
}

func waitForConfigMapData(
	ctx context.Context,
	t *testing.T,
	runtimeClient client.Client,
	namespacedName types.NamespacedName,
	configMapCheck func(t *testing.T, cm *apiv1.ConfigMap) bool,
	timeout time.Duration,
) {

	t.Helper()
	t.Logf("waiting for configMap %s being updated", namespacedName)
	require.NoError(t, e2etest.PollUntilTimeout(
		ctx, time.Second, timeout, true, func(childCtx context.Context) (bool, error) {
			cmInWLC := &apiv1.ConfigMap{}
			err := runtimeClient.Get(childCtx, namespacedName, cmInWLC)
			if err != nil {
				return false, fmt.Errorf("error fetching ConfigMap: %s", err.Error())
			}

			return configMapCheck(t, cmInWLC), nil
		}))
}

func configMapCheck(t *testing.T, cm *apiv1.ConfigMap) bool {
	if data, exists := cm.Data["FOO2"]; exists && data == "BAR3" {
		require.Equal(t, "BAR3", cm.Data["FOO2"])
		return true
	}
	return false
}

func TestReinstallDependentObjectsWithSingleClusterAssigned(t *testing.T) {
	// The namespace policy below spreads namespaces to both workload
	// clusters, so two agents are leased even though the deployment
	// policy only targets the first one.
	f := NewKindFixture(t, 2)
	clients := fixtureClientSet(f)
	cluster1, cluster2 := f.Agent(1), f.Agent(2)
	ctx, cancel := defaultContext()
	defer cancel()

	// Let's create a schedule policy with cluster assigned and a deployment that matches the policy
	groupPolicy := loadRetargetedPolicy(t, "testdata/group_policy_reinstall.yaml", cluster1.ClusterName(), cluster2.ClusterName())
	require.NoError(t, clients.novaRuntimeClient.Create(ctx, groupPolicy))

	groupNsPolicy := loadRetargetedPolicy(t, "testdata/group_policy_reinstall_ns.yaml", cluster1.ClusterName(), cluster2.ClusterName())
	require.NoError(t, clients.novaRuntimeClient.Create(ctx, groupNsPolicy))

	ns3 := &apiv1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: "namespace3",
			Labels: map[string]string{
				"reinstallGroupTestNs": "true",
			},
		},
	}
	require.NoError(t, clients.novaRuntimeClient.Create(ctx, ns3))

	deploy1 := &appsv1.Deployment{}
	elotlk8s.LoadResourceFromYaml(t, "testdata/group_deploy_reinstall_ns3.yaml", deploy1)
	deploy1.SetNamespace("namespace3")
	require.NoError(t, clients.novaRuntimeClient.Create(ctx, deploy1))

	service1 := &apiv1.Service{}
	elotlk8s.LoadResourceFromYaml(t, "testdata/group_deploy_reinstall_service_ns3.yaml", service1)
	service1.SetNamespace("namespace3")
	require.NoError(t, clients.novaRuntimeClient.Create(ctx, service1))

	groupSelector := labels.NewSelector()
	r, _ := labels.NewRequirement(nova.SchedulePolicyLabelKey, selection.Equals, []string{groupPolicy.GetName()})
	groupSelector = groupSelector.Add(*r)

	// let's see if deployment is running
	require.NoError(t, waitForDeploymentRunning(
		ctx,
		t,
		clients.workload1ClusterClient,
		deploy1.GetNamespace(),
		deploy1.GetName(),
		1,
		waitTimeout,
	), "deploy %s should be running in workload cluster 1", deploy1.GetName())

	// let's delete namespace3 and redeploy the same deployment to namespace4
	require.NoError(t, clients.novaRuntimeClient.Delete(ctx, ns3))

	// let's check if all schedule group object references were cleaned
	require.NoError(t, e2etest.PollUntilTimeout(
		ctx,
		time.Second,
		waitTimeout,
		true,
		func(ctx context.Context) (done bool, err error) {
			groupList := &policyv1alpha1.ScheduleGroupList{}
			err = clients.novaRuntimeClient.List(ctx, groupList, &client.ListOptions{
				LabelSelector: groupSelector,
			})
			if err != nil {
				return false, err
			}

			for _, group := range groupList.Items {
				if len(group.ObjectRefs) > 0 {
					t.Logf("schedule group %s has ObjectRefs %v", group.GetName(), group.ObjectRefs)
					return false, nil
				}
			}

			return true, nil
		},
	))

	ns4 := &apiv1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: "namespace4",
			Labels: map[string]string{
				"reinstallGroupTestNs": "true",
			},
		},
	}
	require.NoError(t, clients.novaRuntimeClient.Create(ctx, ns4))

	deploy2 := &appsv1.Deployment{}
	elotlk8s.LoadResourceFromYaml(t, "testdata/group_deploy_reinstall_ns4.yaml", deploy2)
	deploy2.SetNamespace("namespace4")
	require.NoError(t, clients.novaRuntimeClient.Create(ctx, deploy2))

	service2 := &apiv1.Service{}
	elotlk8s.LoadResourceFromYaml(t, "testdata/group_deploy_reinstall_service_ns4.yaml", service2)
	service2.SetNamespace("namespace4")
	require.NoError(t, clients.novaRuntimeClient.Create(ctx, service2))

	// let's see if deployment is running
	require.NoError(t, waitForDeploymentRunning(
		ctx,
		t,
		clients.workload1ClusterClient,
		deploy2.GetNamespace(),
		deploy2.GetName(),
		1,
		waitTimeout,
	), "deploy %s should be running in workload cluster 2", deploy2.GetName())

	// cleanup
	require.NoError(t, clients.novaRuntimeClient.Delete(ctx, deploy2))
	require.NoError(t, clients.novaRuntimeClient.Delete(ctx, service2))
	require.NoError(t, clients.novaRuntimeClient.Delete(ctx, ns4))

	// let's check if all schedule group object references were cleaned
	require.NoError(t, e2etest.PollUntilTimeout(
		ctx,
		time.Second,
		waitTimeout,
		true,
		func(ctx context.Context) (done bool, err error) {
			groupList := &policyv1alpha1.ScheduleGroupList{}
			err = clients.novaRuntimeClient.List(ctx, groupList, &client.ListOptions{
				LabelSelector: groupSelector,
			})
			if err != nil {
				return false, err
			}

			for _, group := range groupList.Items {
				if len(group.ObjectRefs) > 0 {
					t.Logf("schedule group %s has ObjectRefs %v", group.GetName(), group.ObjectRefs)
					return false, nil
				}
			}

			return true, nil
		},
	))

	// cleanup
	require.NoError(t, clients.novaRuntimeClient.Delete(ctx, groupPolicy))
	require.NoError(t, clients.novaRuntimeClient.Delete(ctx, groupNsPolicy))
}
