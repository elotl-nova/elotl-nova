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

	"github.com/elotl-nova/elotl-nova/pkg/e2etest"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"

	policyv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/policy/v1alpha1"
	elotlk8s "github.com/elotl-nova/elotl-nova/pkg/kubernetes"
	"github.com/stretchr/testify/assert"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

var (
	deployGvk = schema.GroupVersionKind{
		Group:   appsv1.SchemeGroupVersion.Group,
		Version: appsv1.SchemeGroupVersion.Version,
		Kind:    "Deployment",
	}
	jobGvk = schema.GroupVersionKind{
		Group:   batchv1.SchemeGroupVersion.Group,
		Version: batchv1.SchemeGroupVersion.Version,
		Kind:    "Job",
	}

	nsGvk = schema.GroupVersionKind{
		Group:   corev1.SchemeGroupVersion.Group,
		Version: corev1.SchemeGroupVersion.Version,
		Kind:    "Namespace",
	}

	stsGvk = schema.GroupVersionKind{
		Group:   appsv1.SchemeGroupVersion.Group,
		Version: appsv1.SchemeGroupVersion.Version,
		Kind:    "StatefulSet",
	}

	podGvk = schema.GroupVersionKind{
		Group:   corev1.SchemeGroupVersion.Group,
		Version: corev1.SchemeGroupVersion.Version,
		Kind:    "Pod",
	}
	spreadTimeout = 540 * time.Second
)

func defaultContext() (context.Context, context.CancelFunc) {
	return context.WithCancel(context.Background())
}

//nolint:cyclop
func TestSpreadPolicy(t *testing.T) {
	skipOnCloudProvider(t)
	f := NewKindFixture(t, 2)
	clients := fixtureClientSet(f)
	cluster1, cluster2 := f.Agent(1), f.Agent(2)
	cases := []struct {
		name                  string
		context               func() (context.Context, context.CancelFunc)
		loadFixturesAndCreate func(t *testing.T, ctx context.Context, novaReplicas int32) []runtime.Object
		checkDeployAndJob     func(t *testing.T, ctx context.Context, novaReplicas, wlc1Replicas, wlc2Replicas int32, objs ...runtime.Object)
	}{
		// spreadMode:DivideWithPercentageAndOverrides
		{
			name:    "spreadMode:DivideWithPercentageAndOverrides",
			context: defaultContext,
			loadFixturesAndCreate: func(t *testing.T, ctx context.Context, novaReplicas int32) []runtime.Object {
				sa := &corev1.ServiceAccount{}
				deploy := &appsv1.Deployment{}
				policy := loadRetargetedPolicy(t, "testdata/spread-policy/spread-policy-divide.yaml", cluster1.ClusterName(), cluster2.ClusterName())
				job := &batchv1.Job{}
				sts := &appsv1.StatefulSet{}
				elotlk8s.LoadResourceFromYaml(t, "testdata/spread-policy/spread-nginx-divide.yaml", deploy)
				elotlk8s.LoadResourceFromYaml(t, "testdata/spread-policy/spread-nginx-sa-divide.yaml", sa)
				elotlk8s.LoadResourceFromYaml(t, "testdata/spread-policy/spread-job-divide.yaml", job)
				elotlk8s.LoadResourceFromYaml(t, "testdata/spread-policy/spread-sts-divide.yaml", sts)

				deploy.Spec.Replicas = &novaReplicas
				job.Spec.Parallelism = &novaReplicas
				sts.Spec.Replicas = &novaReplicas
				assert.NoError(t, clients.novaRuntimeClient.Create(ctx, policy))
				assert.NoError(t, clients.novaRuntimeClient.Create(ctx, sa))
				assert.NoError(t, clients.novaRuntimeClient.Create(ctx, deploy))
				assert.NoError(t, clients.novaRuntimeClient.Create(ctx, job))
				assert.NoError(t, clients.novaRuntimeClient.Create(ctx, sts))
				t.Cleanup(func() {
					cleanCtx, cleanCancel := context.WithTimeout(context.Background(), spreadTimeout)
					defer cleanCancel()
					if err := client.IgnoreNotFound(clients.novaRuntimeClient.Delete(cleanCtx, sa)); err != nil {
						t.Errorf("cleanup: delete sa: %v", err)
					}
					if err := client.IgnoreNotFound(clients.novaRuntimeClient.Delete(cleanCtx, policy)); err != nil {
						t.Errorf("cleanup: delete policy: %v", err)
					}
					ensureDeploymentDeletion(cleanCtx, t, clients, deploy)
					ensureJobDeletion(cleanCtx, t, clients, job)
					ensureStatefulSetDeletion(cleanCtx, t, clients, sts)
				})
				return []runtime.Object{sa, deploy, job, policy, sts}
			},
			checkDeployAndJob: func(t *testing.T, ctx context.Context, novaReplicas, _, _ int32, objs ...runtime.Object) {
				deploy := objs[1].(*appsv1.Deployment)
				job := objs[2].(*batchv1.Job)
				sts := objs[4].(*appsv1.StatefulSet)
				var wlc1Replicas, wlc2Replicas int32
				// schedule policy used in this test defines a 60%/40% split of replicas.
				if novaReplicas%2 == 0 {
					// for 4 replicas, 70%/30% will be rounded up to 3/1 replicas
					wlc1Replicas = 3
					wlc2Replicas = 1
				} else {
					wlc1Replicas = 4
					wlc2Replicas = 1
				}
				ensureDeploymentRunningInNovaAndWorkloadClusters(ctx, t, clients, deploy, novaReplicas, wlc1Replicas, wlc2Replicas)
				ensureJobCompletedInNovaAndWorkloadClusters(ctx, t, clients, job, novaReplicas, wlc1Replicas, wlc2Replicas)
				ensureStatefulSetRunningInNovaAndWorkloadClusters(ctx, t, clients, sts, novaReplicas, wlc1Replicas, wlc2Replicas)
			},
		},

		// spreadMode:DivideWithoutPercentageWithoutOverrides
		{
			name:    "spreadMode:DivideWithoutPercentageWithoutOverrides",
			context: defaultContext,
			loadFixturesAndCreate: func(t *testing.T, ctx context.Context, novaReplicas int32) []runtime.Object {
				sa := &corev1.ServiceAccount{}
				deploy := &appsv1.Deployment{}
				policy := loadRetargetedPolicy(t, "testdata/spread-policy/spread-policy-divide-without-percentage.yaml", cluster1.ClusterName(), cluster2.ClusterName())
				job := &batchv1.Job{}
				sts := &appsv1.StatefulSet{}
				elotlk8s.LoadResourceFromYaml(t, "testdata/spread-policy/spread-nginx-divide-without-percentage.yaml", deploy)
				elotlk8s.LoadResourceFromYaml(t, "testdata/spread-policy/spread-nginx-sa-divide-without-percentage.yaml", sa)
				elotlk8s.LoadResourceFromYaml(t, "testdata/spread-policy/spread-job-divide-without-percentage.yaml", job)
				elotlk8s.LoadResourceFromYaml(t, "testdata/spread-policy/spread-sts-divide-without-percentage.yaml", sts)

				deploy.Spec.Replicas = &novaReplicas
				job.Spec.Parallelism = &novaReplicas
				sts.Spec.Replicas = &novaReplicas
				assert.NoError(t, clients.novaRuntimeClient.Create(ctx, policy))
				assert.NoError(t, clients.novaRuntimeClient.Create(ctx, sa))
				assert.NoError(t, clients.novaRuntimeClient.Create(ctx, deploy))
				assert.NoError(t, clients.novaRuntimeClient.Create(ctx, job))
				assert.NoError(t, clients.novaRuntimeClient.Create(ctx, sts))
				t.Cleanup(func() {
					cleanCtx, cleanCancel := context.WithTimeout(context.Background(), spreadTimeout)
					defer cleanCancel()
					if err := client.IgnoreNotFound(clients.novaRuntimeClient.Delete(cleanCtx, sa)); err != nil {
						t.Errorf("cleanup: delete sa: %v", err)
					}
					if err := client.IgnoreNotFound(clients.novaRuntimeClient.Delete(cleanCtx, policy)); err != nil {
						t.Errorf("cleanup: delete policy: %v", err)
					}
					ensureDeploymentDeletion(cleanCtx, t, clients, deploy)
					ensureJobDeletion(cleanCtx, t, clients, job)
					ensureStatefulSetDeletion(cleanCtx, t, clients, sts)
				})
				return []runtime.Object{sa, deploy, job, policy, sts}
			},
			checkDeployAndJob: func(t *testing.T, ctx context.Context, novaReplicas, wlc1Replicas, wlc2Replicas int32, objs ...runtime.Object) {
				deploy := objs[1].(*appsv1.Deployment)
				job := objs[2].(*batchv1.Job)
				sts := objs[4].(*appsv1.StatefulSet)

				ensureDeploymentRunningInNovaAndWorkloadClusters(ctx, t, clients, deploy, novaReplicas, wlc1Replicas, wlc2Replicas)
				ensureJobCompletedInNovaAndWorkloadClusters(ctx, t, clients, job, novaReplicas, wlc1Replicas, wlc2Replicas)
				ensureStatefulSetRunningInNovaAndWorkloadClusters(ctx, t, clients, sts, novaReplicas, wlc1Replicas, wlc2Replicas)
			},
		},
	}
	type Replicas struct {
		nova, wlc1, wlc2 int32
		numberIs         string
	}
	replicas := []Replicas{
		{
			nova:     4,
			wlc1:     2,
			wlc2:     2,
			numberIs: "even",
		},
		{
			nova:     5,
			wlc1:     3,
			wlc2:     2,
			numberIs: "odd",
		},
	}

	for _, tc := range cases {
		for _, r := range replicas {
			testName := fmt.Sprintf("%s %s", tc.name, r.numberIs)
			t.Run(testName, func(t *testing.T) {
				ctx, cancel := tc.context()
				defer cancel()
				novaReplicas := r.nova
				wlc1Replicas := r.wlc1
				wlc2Replicas := r.wlc2
				objs := tc.loadFixturesAndCreate(t, ctx, novaReplicas)

				tc.checkDeployAndJob(t, ctx, novaReplicas, wlc1Replicas, wlc2Replicas, objs...)
			})
		}

	}
}

// updatePolicyClusterSelector applies desiredPolicy's cluster
// selector to the policy named policyName, retrying on conflict: the
// scheduler rewrites SchedulePolicies when cluster membership changes
// (e.g. agents finishing registration right after the fixture
// installs them), which bumps the resourceVersion between our create
// and update.
func updatePolicyClusterSelector(ctx context.Context, novaClient client.Client, policyName string, desired *policyv1alpha1.SchedulePolicy) error {
	return retry.OnError(retry.DefaultRetry, apierrors.IsConflict, func() error {
		fresh := &policyv1alpha1.SchedulePolicy{}
		if err := novaClient.Get(ctx, types.NamespacedName{Name: policyName}, fresh); err != nil {
			return err
		}
		fresh.Spec.ClusterSelector = desired.Spec.ClusterSelector
		return novaClient.Update(ctx, fresh)
	})
}

//nolint:cyclop
func TestSpreadPolicyDivideChangeClusterSelector(t *testing.T) {
	skipOnCloudProvider(t)
	f := NewKindFixture(t, 2)
	clients := fixtureClientSet(f)
	cluster1, cluster2 := f.Agent(1), f.Agent(2)

	t.Run("spreadMode:Divide change clusterSelector", func(t *testing.T) {
		initialPolicy := loadRetargetedPolicy(t, "testdata/spread-policy/policy-divide-cluster-selector-1.yaml", cluster1.ClusterName(), cluster2.ClusterName())
		afterUpdatePolicy := loadRetargetedPolicy(t, "testdata/spread-policy/policy-divide-cluster-selector-2.yaml", cluster1.ClusterName(), cluster2.ClusterName())
		deploy := &appsv1.Deployment{}
		elotlk8s.LoadResourceFromYaml(t, "testdata/spread-policy/nginx-divide-cluster-selector.yaml", deploy)
		ctx, cancel := defaultContext()
		defer cancel()
		assert.NoError(t, clients.novaRuntimeClient.Create(ctx, initialPolicy))
		assert.NoError(t, clients.novaRuntimeClient.Create(ctx, deploy))
		t.Cleanup(func() {
			cleanCtx, cleanCancel := context.WithTimeout(context.Background(), cleanupTimeout)
			defer cleanCancel()
			if err := client.IgnoreNotFound(clients.novaRuntimeClient.Delete(cleanCtx, deploy)); err != nil {
				t.Errorf("cleanup: delete deploy: %v", err)
			}
			if err := client.IgnoreNotFound(clients.novaRuntimeClient.Delete(cleanCtx, afterUpdatePolicy)); err != nil {
				t.Errorf("cleanup: delete afterUpdatePolicy: %v", err)
			}
		})

		novaReplicas := *deploy.Spec.Replicas
		wlcReplicas := *deploy.Spec.Replicas / 2

		ensureDeploymentRunningInNovaAndWorkloadClusters(ctx, t, clients, deploy, novaReplicas, wlcReplicas, wlcReplicas)

		// update schedule policy cluster selector
		assert.NoError(t, updatePolicyClusterSelector(ctx, clients.novaRuntimeClient, initialPolicy.GetName(), afterUpdatePolicy))

		assert.NoError(t, waitForObjectDeletion(ctx, t, clients.workload1RuntimeClient, deploy.GetNamespace(), deploy.GetName(), deployGvk, spreadTimeout))
		assert.NoError(t, waitForDeploymentRunning(ctx, t, clients.novaControlPlaneClient, deploy.GetNamespace(), deploy.GetName(), novaReplicas, spreadTimeout))
		assert.NoError(t, waitForDeploymentRunning(ctx, t, clients.workload2ClusterClient, deploy.GetNamespace(), deploy.GetName(), novaReplicas, spreadTimeout))

	})

}

//nolint:cyclop
func TestSpreadPolicyDuplicateOnly(t *testing.T) {
	skipOnCloudProvider(t)
	f := NewKindFixture(t, 2)
	clients := fixtureClientSet(f)
	cluster1, cluster2 := f.Agent(1), f.Agent(2)
	cases := []struct {
		name                  string
		context               func() (context.Context, context.CancelFunc)
		loadFixturesAndCreate func(t *testing.T, ctx context.Context, novaReplicas int32) []runtime.Object
		checkDeployAndJob     func(t *testing.T, ctx context.Context, novaReplicas, wlc1Replicas, wlc2Replicas int32, objs ...runtime.Object)
	}{
		// spreadMode:DuplicateWithoutOverrides
		{
			name:    "spreadMode:DuplicateWithoutOverrides",
			context: defaultContext,
			loadFixturesAndCreate: func(t *testing.T, ctx context.Context, novaReplicas int32) []runtime.Object {
				sa := &corev1.ServiceAccount{}
				deploy := &appsv1.Deployment{}
				policy := loadRetargetedPolicy(t, "testdata/spread-policy/spread-policy-duplicate.yaml", cluster1.ClusterName(), cluster2.ClusterName())
				elotlk8s.LoadResourceFromYaml(t, "testdata/spread-policy/spread-nginx-duplicate.yaml", deploy)
				elotlk8s.LoadResourceFromYaml(t, "testdata/spread-policy/spread-nginx-sa-duplicate.yaml", sa)

				deploy.Spec.Replicas = &novaReplicas
				assert.NoError(t, clients.novaRuntimeClient.Create(ctx, policy))
				assert.NoError(t, clients.novaRuntimeClient.Create(ctx, sa))
				assert.NoError(t, clients.novaRuntimeClient.Create(ctx, deploy))
				t.Cleanup(func() {
					cleanCtx, cleanCancel := context.WithTimeout(context.Background(), spreadTimeout)
					defer cleanCancel()
					if err := client.IgnoreNotFound(clients.novaRuntimeClient.Delete(cleanCtx, sa)); err != nil {
						t.Errorf("cleanup: delete sa: %v", err)
					}
					if err := client.IgnoreNotFound(clients.novaRuntimeClient.Delete(cleanCtx, policy)); err != nil {
						t.Errorf("cleanup: delete policy: %v", err)
					}
					ensureDeploymentDeletion(cleanCtx, t, clients, deploy)
				})
				return []runtime.Object{sa, deploy, policy}
			},
			checkDeployAndJob: func(t *testing.T, ctx context.Context, novaReplicas, wlc1Replicas, wlc2Replicas int32, objs ...runtime.Object) {
				deploy := objs[1].(*appsv1.Deployment)
				ensureDeploymentRunningInNovaAndWorkloadClusters(ctx, t, clients, deploy, novaReplicas*2, novaReplicas, novaReplicas)
			},
		},

		// spreadMode:DuplicateWithOverrides
		{
			name:    "spreadMode:DuplicateWithOverrides",
			context: defaultContext,
			loadFixturesAndCreate: func(t *testing.T, ctx context.Context, novaReplicas int32) []runtime.Object {
				ns := &corev1.Namespace{}
				deploy := &appsv1.Deployment{}
				policy := loadRetargetedPolicy(t, "testdata/spread-policy/spread-policy-override.yaml", cluster1.ClusterName(), cluster2.ClusterName())
				sts := &appsv1.StatefulSet{}
				job := &batchv1.Job{}
				elotlk8s.LoadResourceFromYaml(t, "testdata/spread-policy/spread-nginx-override.yaml", deploy)
				elotlk8s.LoadResourceFromYaml(t, "testdata/spread-policy/spread-ns-override.yaml", ns)
				elotlk8s.LoadResourceFromYaml(t, "testdata/spread-policy/spread-policy-duplicate-override-sts.yaml", sts)
				elotlk8s.LoadResourceFromYaml(t, "testdata/spread-policy/spread-policy-duplicate-override-job.yaml", job)

				deploy.Spec.Replicas = &novaReplicas
				job.Spec.Parallelism = &novaReplicas
				sts.Spec.Replicas = &novaReplicas

				assert.NoError(t, clients.novaRuntimeClient.Create(ctx, policy))
				assert.NoError(t, clients.novaRuntimeClient.Create(ctx, ns))
				assert.NoError(t, clients.novaRuntimeClient.Create(ctx, deploy))
				assert.NoError(t, clients.novaRuntimeClient.Create(ctx, sts))
				assert.NoError(t, clients.novaRuntimeClient.Create(ctx, job))
				t.Cleanup(func() {
					cleanCtx, cleanCancel := context.WithTimeout(context.Background(), spreadTimeout)
					defer cleanCancel()
					if err := client.IgnoreNotFound(clients.novaRuntimeClient.Delete(cleanCtx, policy)); err != nil {
						t.Errorf("cleanup: delete policy: %v", err)
					}
					ensureDeploymentDeletion(cleanCtx, t, clients, deploy)
					ensureJobDeletion(cleanCtx, t, clients, job)
					ensureStatefulSetDeletion(cleanCtx, t, clients, sts)
					ensureNamespaceDeletion(cleanCtx, t, clients, ns)
				})
				return []runtime.Object{ns, deploy, policy, sts, job}
			},
			checkDeployAndJob: func(t *testing.T, ctx context.Context, novaReplicas, wlc1Replicas, wlc2Replicas int32, objs ...runtime.Object) {
				deploy := objs[1].(*appsv1.Deployment)

				ns := objs[0].(*corev1.Namespace)

				sts := objs[3].(*appsv1.StatefulSet)

				job := objs[4].(*batchv1.Job)

				overrideLabelKey := "istio-network"

				ensureDeploymentRunningInNovaAndWorkloadClusters(ctx, t, clients, deploy, 2*novaReplicas, novaReplicas, novaReplicas)
				ensureStatefulSetRunningInNovaAndWorkloadClusters(ctx, t, clients, sts, 2*novaReplicas, novaReplicas, novaReplicas)
				ensureJobCompletedInNovaAndWorkloadClusters(ctx, t, clients, job, 2*novaReplicas, novaReplicas, novaReplicas)
				var gotLabel string
				assert.NoError(
					t,
					e2etest.PollUntilTimeout(ctx, 2*time.Second, spreadTimeout, false, func(ctx context.Context) (bool, error) {
						workloadDeploy, err := clients.workload1ClusterClient.AppsV1().Deployments(deploy.GetNamespace()).Get(ctx, deploy.GetName(), metav1.GetOptions{})
						if apierrors.IsNotFound(err) {
							return false, nil
						}
						if err != nil {
							return true, err
						}
						gotLabel = workloadDeploy.Spec.Template.GetLabels()[overrideLabelKey]

						return workloadDeploy.Spec.Template.GetLabels()[overrideLabelKey] == cluster1.ClusterName(), nil
					}),
					fmt.Sprintf("override label: %s is expected to be %s but it is %s", overrideLabelKey, cluster1.ClusterName(), gotLabel),
				)

				assert.NoError(
					t,
					e2etest.PollUntilTimeout(ctx, 2*time.Second, 10*time.Second, false, func(ctx context.Context) (bool, error) {
						workloadDeploy, err := clients.workload2ClusterClient.AppsV1().Deployments(deploy.GetNamespace()).Get(ctx, deploy.GetName(), metav1.GetOptions{})
						if apierrors.IsNotFound(err) {
							return false, nil
						}
						if err != nil {
							return true, err
						}
						gotLabel = workloadDeploy.Spec.Template.GetLabels()[overrideLabelKey]

						return workloadDeploy.Spec.Template.GetLabels()[overrideLabelKey] == cluster2.ClusterName(), nil
					}),
					fmt.Sprintf("override label: %s is expected to be %s but it is %s", overrideLabelKey, cluster2.ClusterName(), gotLabel),
				)
				assert.NoError(
					t,
					e2etest.PollUntilTimeout(ctx, 3*time.Second, 10*time.Second, false, func(ctx context.Context) (bool, error) {
						workloadNs, err := clients.workload1ClusterClient.CoreV1().Namespaces().Get(ctx, ns.GetName(), metav1.GetOptions{})
						if apierrors.IsNotFound(err) {
							return false, nil
						}
						if err != nil {
							return true, err
						}
						gotLabel = workloadNs.GetLabels()[overrideLabelKey]
						return workloadNs.GetLabels()[overrideLabelKey] == cluster1.ClusterName(), nil

					}),
					fmt.Sprintf("override label: %s is expected to be %s but it is %s", overrideLabelKey, cluster1.ClusterName(), gotLabel),
				)
				assert.NoError(
					t,
					e2etest.PollUntilTimeout(ctx, 3*time.Second, 10*time.Second, false, func(ctx context.Context) (bool, error) {
						workloadNs, err := clients.workload2ClusterClient.CoreV1().Namespaces().Get(ctx, ns.GetName(), metav1.GetOptions{})
						if apierrors.IsNotFound(err) {
							return false, nil
						}
						if err != nil {
							return false, err
						}
						gotLabel = workloadNs.GetLabels()[overrideLabelKey]
						return workloadNs.GetLabels()[overrideLabelKey] == cluster2.ClusterName(), nil

					}),
					fmt.Sprintf("override label: %s is expected to be %s but it is %s", overrideLabelKey, cluster2.ClusterName(), gotLabel),
				)
				// Let's edit overrides and see if the group gets rescheduled
				policy := objs[2].(*policyv1alpha1.SchedulePolicy)
				freshPolicy := &policyv1alpha1.SchedulePolicy{}
				assert.NoError(t, clients.novaRuntimeClient.Get(ctx, types.NamespacedName{Name: policy.GetName()}, freshPolicy))
				t.Logf("updating schedulepolicy's %s overrides", freshPolicy.GetName())
				newPolicy := freshPolicy.DeepCopy()
				newPolicy.Spec.SpreadConstraints.Overrides[0].Resources[0].Override[0].Value.StaticValue = "new-value"
				t.Logf("overrides: %v", newPolicy.Spec.SpreadConstraints.Overrides)
				assert.NoError(t, clients.novaRuntimeClient.Update(ctx, newPolicy))
				assert.NoError(t, clients.novaRuntimeClient.Get(ctx, types.NamespacedName{Name: newPolicy.GetName()}, newPolicy))

				ensureDeploymentRunningInNovaAndWorkloadClusters(ctx, t, clients, deploy, 2*novaReplicas, novaReplicas, novaReplicas)
				ensureStatefulSetRunningInNovaAndWorkloadClusters(ctx, t, clients, sts, 2*novaReplicas, novaReplicas, novaReplicas)
				ensureJobCompletedInNovaAndWorkloadClusters(ctx, t, clients, job, 2*novaReplicas, novaReplicas, novaReplicas)

				assert.NoError(
					t,
					e2etest.PollUntilTimeout(ctx, 2*time.Second, spreadTimeout, false, func(ctx context.Context) (bool, error) {
						workloadDeploy, err := clients.workload1ClusterClient.AppsV1().Deployments(deploy.GetNamespace()).Get(ctx, deploy.GetName(), metav1.GetOptions{})
						if apierrors.IsNotFound(err) {
							return false, nil
						}
						if err != nil {
							return true, err
						}

						return workloadDeploy.Spec.Template.GetLabels()[overrideLabelKey] == "new-value", nil
					}),
				)

			},
		},
	}
	type Replicas struct {
		nova, wlc1, wlc2 int32
		numberIs         string
	}
	replicas := []Replicas{
		{
			nova:     4,
			wlc1:     2,
			wlc2:     2,
			numberIs: "even",
		},
		{
			nova:     5,
			wlc1:     3,
			wlc2:     2,
			numberIs: "odd",
		},
	}

	for _, tc := range cases {
		for _, r := range replicas {
			testName := fmt.Sprintf("%s %s", tc.name, r.numberIs)
			t.Run(testName, func(t *testing.T) {
				ctx, cancel := tc.context()
				defer cancel()
				novaReplicas := r.nova
				wlc1Replicas := r.wlc1
				wlc2Replicas := r.wlc2
				objs := tc.loadFixturesAndCreate(t, ctx, novaReplicas)

				tc.checkDeployAndJob(t, ctx, novaReplicas, wlc1Replicas, wlc2Replicas, objs...)
			})
		}

	}

}

//nolint:cyclop
func TestSpreadPolicyDuplicateChangeClusterSelector(t *testing.T) {
	f := NewKindFixture(t, 2)
	clients := fixtureClientSet(f)
	cluster1, cluster2 := f.Agent(1), f.Agent(2)

	t.Run("spreadMode:Duplicate change clusterSelector", func(t *testing.T) {
		initialPolicy := loadRetargetedPolicy(t, "testdata/spread-policy/policy-duplicate-cluster-selector-1.yaml", cluster1.ClusterName(), cluster2.ClusterName())
		afterUpdatePolicy := loadRetargetedPolicy(t, "testdata/spread-policy/policy-duplicate-cluster-selector-2.yaml", cluster1.ClusterName(), cluster2.ClusterName())
		deploy := &appsv1.Deployment{}
		elotlk8s.LoadResourceFromYaml(t, "testdata/spread-policy/nginx-duplicate-cluster-selector.yaml", deploy)

		ctx, cancel := defaultContext()
		defer cancel()
		assert.NoError(t, clients.novaRuntimeClient.Create(ctx, initialPolicy))
		assert.NoError(t, clients.novaRuntimeClient.Create(ctx, deploy))
		t.Cleanup(func() {
			cleanCtx, cleanCancel := context.WithTimeout(context.Background(), cleanupTimeout)
			defer cleanCancel()
			if err := client.IgnoreNotFound(clients.novaRuntimeClient.Delete(cleanCtx, deploy)); err != nil {
				t.Errorf("cleanup: delete deploy: %v", err)
			}
			if err := client.IgnoreNotFound(clients.novaRuntimeClient.Delete(cleanCtx, afterUpdatePolicy)); err != nil {
				t.Errorf("cleanup: delete afterUpdatePolicy: %v", err)
			}
		})

		novaReplicas := 2 * *deploy.Spec.Replicas

		ensureDeploymentRunningInNovaAndWorkloadClusters(ctx, t, clients, deploy, novaReplicas, *deploy.Spec.Replicas, *deploy.Spec.Replicas)

		// update schedule policy cluster selector
		assert.NoError(t, updatePolicyClusterSelector(ctx, clients.novaRuntimeClient, initialPolicy.GetName(), afterUpdatePolicy))

		assert.NoError(t, waitForObjectDeletion(ctx, t, clients.workload1RuntimeClient, deploy.GetNamespace(), deploy.GetName(), deployGvk, spreadTimeout))
		assert.NoError(t, waitForDeploymentRunning(ctx, t, clients.novaControlPlaneClient, deploy.GetNamespace(), deploy.GetName(), *deploy.Spec.Replicas, spreadTimeout))
		assert.NoError(t, waitForDeploymentRunning(ctx, t, clients.workload2ClusterClient, deploy.GetNamespace(), deploy.GetName(), *deploy.Spec.Replicas, spreadTimeout))

	})

}

func TestSpreadPolicy_SchedulingFailed(t *testing.T) {
	skipOnCloudProvider(t)
	// Two agents are leased so ready clusters exist without the
	// matching label: the SchedulingFailed message below is only
	// produced when ready clusters exist but none matches the
	// selector (with zero ready clusters the scheduler reports a
	// different error).
	f := NewKindFixture(t, 2)
	clients := fixtureClientSet(f)
	cases := []struct {
		name                  string
		loadFixturesAndCreate func(t *testing.T, ctx context.Context, novaReplicas int32) []runtime.Object
		checkEvent            func(t *testing.T, ctx context.Context, objs ...runtime.Object)
	}{
		{
			name: "spreadMode:DivideWithPercentageNonExistingCluster",
			loadFixturesAndCreate: func(t *testing.T, ctx context.Context, novaReplicas int32) []runtime.Object {
				deploy := &appsv1.Deployment{}
				policy := &policyv1alpha1.SchedulePolicy{}
				elotlk8s.LoadResourceFromYaml(t, "testdata/spread-policy/spread-nginx-non-existent-clusters.yaml", deploy)
				elotlk8s.LoadResourceFromYaml(t, "testdata/spread-policy/spread-policy-non-existent-clusters.yaml", policy)

				deploy.Spec.Replicas = &novaReplicas
				assert.NoError(t, clients.novaRuntimeClient.Create(ctx, policy))
				assert.NoError(t, clients.novaRuntimeClient.Create(ctx, deploy))
				t.Cleanup(func() {
					cleanCtx, cleanCancel := context.WithTimeout(context.Background(), cleanupTimeout)
					defer cleanCancel()
					if err := client.IgnoreNotFound(clients.novaRuntimeClient.Delete(cleanCtx, deploy)); err != nil {
						t.Errorf("cleanup: delete deploy: %v", err)
					}
					if err := client.IgnoreNotFound(clients.novaRuntimeClient.Delete(cleanCtx, policy)); err != nil {
						t.Errorf("cleanup: delete policy: %v", err)
					}
				})
				return []runtime.Object{deploy, policy}
			},
			checkEvent: func(t *testing.T, ctx context.Context, objs ...runtime.Object) {
				ensureEventAppeared(
					ctx,
					t,
					clients,
					"default",
					"SchedulingFailed",
					"can not spread: (there are no ready clusters with kubernetes.io/metadata.name=kind-workload-non-existent label.",
				)
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := defaultContext()
			defer cancel()
			objs := tc.loadFixturesAndCreate(t, ctx, 2)
			tc.checkEvent(t, ctx, objs...)
		})
	}

}

func TestSpreadPolicy_DuplicateDifferentNamespaces(t *testing.T) {
	skipOnCloudProvider(t)
	f := NewKindFixture(t, 2)
	clients := fixtureClientSet(f)
	cluster1, cluster2 := f.Agent(1), f.Agent(2)
	cases := []struct {
		name                   string
		contextFn              func() (context.Context, context.CancelFunc)
		loadFixturesAndCreate1 func(t *testing.T, ctx context.Context, novaReplicas int32) []runtime.Object
		checkDeployAndJob1     func(t *testing.T, ctx context.Context, novaReplicas, wlc1Replicas, wlc2Replicas int32, objs ...runtime.Object)
		loadFixturesAndCreate2 func(t *testing.T, ctx context.Context, novaReplicas int32, objs ...runtime.Object) []runtime.Object
		checkDeployAndJob2     func(t *testing.T, ctx context.Context, novaReplicas, wlc1Replicas, wlc2Replicas int32, objs ...runtime.Object)
	}{
		{
			name:      "spreadMode:DuplicateDifferentNamespaces",
			contextFn: defaultContext,
			loadFixturesAndCreate1: func(t *testing.T, ctx context.Context, novaReplicas int32) []runtime.Object {
				policy := loadRetargetedPolicy(t, "testdata/spread-policy/spread-policy-duplicate-anyns.yaml", cluster1.ClusterName(), cluster2.ClusterName())
				ns1 := &corev1.Namespace{}
				elotlk8s.LoadResourceFromYaml(t, "testdata/spread-policy/spread-nginx-duplicate-ns1-ns.yaml", ns1)
				deployns1 := &appsv1.Deployment{}
				elotlk8s.LoadResourceFromYaml(t, "testdata/spread-policy/spread-nginx-duplicate-ns1.yaml", deployns1)

				deployns1.Spec.Replicas = &novaReplicas
				assert.NoError(t, clients.novaRuntimeClient.Create(ctx, policy))
				assert.NoError(t, clients.novaRuntimeClient.Create(ctx, ns1))
				assert.NoError(t, clients.novaRuntimeClient.Create(ctx, deployns1))
				t.Cleanup(func() {
					cleanCtx, cleanCancel := context.WithTimeout(context.Background(), cleanupTimeout)
					defer cleanCancel()
					if err := client.IgnoreNotFound(clients.novaRuntimeClient.Delete(cleanCtx, deployns1)); err != nil {
						t.Errorf("cleanup: delete deployns1: %v", err)
					}
					if err := client.IgnoreNotFound(clients.novaRuntimeClient.Delete(cleanCtx, ns1)); err != nil {
						t.Errorf("cleanup: delete ns1: %v", err)
					}
					if err := client.IgnoreNotFound(clients.novaRuntimeClient.Delete(cleanCtx, policy)); err != nil {
						t.Errorf("cleanup: delete policy: %v", err)
					}
				})
				return []runtime.Object{policy, ns1, deployns1}
			},
			checkDeployAndJob1: func(t *testing.T, ctx context.Context, novaReplicas, wlc1Replicas, wlc2Replicas int32, objs ...runtime.Object) {
				deployns1 := objs[2].(*appsv1.Deployment)
				ensureDeploymentRunningInNovaAndWorkloadClusters(ctx, t, clients, deployns1, novaReplicas, wlc1Replicas, wlc2Replicas)
			},
			loadFixturesAndCreate2: func(t *testing.T, ctx context.Context, novaReplicas int32, objs ...runtime.Object) []runtime.Object {
				ns2 := &corev1.Namespace{}
				elotlk8s.LoadResourceFromYaml(t, "testdata/spread-policy/spread-nginx-duplicate-ns2-ns.yaml", ns2)
				deployns2 := &appsv1.Deployment{}
				elotlk8s.LoadResourceFromYaml(t, "testdata/spread-policy/spread-nginx-duplicate-ns2.yaml", deployns2)

				deployns2.Spec.Replicas = &novaReplicas
				assert.NoError(t, clients.novaRuntimeClient.Create(ctx, ns2))
				assert.NoError(t, clients.novaRuntimeClient.Create(ctx, deployns2))
				t.Cleanup(func() {
					cleanCtx, cleanCancel := context.WithTimeout(context.Background(), cleanupTimeout)
					defer cleanCancel()
					if err := client.IgnoreNotFound(clients.novaRuntimeClient.Delete(cleanCtx, deployns2)); err != nil {
						t.Errorf("cleanup: delete deployns2: %v", err)
					}
					if err := client.IgnoreNotFound(clients.novaRuntimeClient.Delete(cleanCtx, ns2)); err != nil {
						t.Errorf("cleanup: delete ns2: %v", err)
					}
				})
				return []runtime.Object{objs[0], objs[1], objs[2], ns2, deployns2}
			},
			checkDeployAndJob2: func(t *testing.T, ctx context.Context, novaReplicas, wlc1Replicas, wlc2Replicas int32, objs ...runtime.Object) {
				deployns2 := objs[4].(*appsv1.Deployment)
				ensureDeploymentRunningInNovaAndWorkloadClusters(ctx, t, clients, deployns2, novaReplicas, wlc1Replicas, wlc2Replicas)
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := tc.contextFn()
			defer cancel()
			objs1 := tc.loadFixturesAndCreate1(t, ctx, 1)
			tc.checkDeployAndJob1(t, ctx, 2, 1, 1, objs1...)
			objs2 := tc.loadFixturesAndCreate2(t, ctx, 1, objs1...)
			tc.checkDeployAndJob2(t, ctx, 2, 1, 1, objs2...)
		})
	}

}

func TestSpreadPolicy_DuplicateMergeServices(t *testing.T) {
	skipOnCloudProvider(t)
	f := NewKindFixture(t, 2)
	clients := fixtureClientSet(f)
	cluster1, cluster2 := f.Agent(1), f.Agent(2)
	cases := []struct {
		name                  string
		contextFn             func() (context.Context, context.CancelFunc)
		loadFixturesAndCreate func(t *testing.T, ctx context.Context, novaReplicas int32) []runtime.Object
		checkDeployAndService func(t *testing.T, ctx context.Context, novaReplicas, wlc1Replicas, wlc2Replicas int32, objs ...runtime.Object)
	}{
		{
			name:      "spreadMode:DuplicateMergeServices",
			contextFn: defaultContext,
			loadFixturesAndCreate: func(t *testing.T, ctx context.Context, novaReplicas int32) []runtime.Object {
				policy := loadRetargetedPolicy(t, "testdata/spread-policy/spread-policy-duplicate-anyns.yaml", cluster1.ClusterName(), cluster2.ClusterName())
				ns1 := &corev1.Namespace{}
				elotlk8s.LoadResourceFromYaml(t, "testdata/spread-policy/spread-nginx-duplicate-ns1-ns.yaml", ns1)
				deployns1 := &appsv1.Deployment{}
				elotlk8s.LoadResourceFromYaml(t, "testdata/spread-policy/spread-nginx-duplicate-ns1.yaml", deployns1)
				servicens1 := &corev1.Service{}
				elotlk8s.LoadResourceFromYaml(t, "testdata/spread-policy/spread-nginx-duplicate-ns1-service.yaml", servicens1)

				deployns1.Spec.Replicas = &novaReplicas
				assert.NoError(t, clients.novaRuntimeClient.Create(ctx, policy))
				assert.NoError(t, clients.novaRuntimeClient.Create(ctx, ns1))
				assert.NoError(t, clients.novaRuntimeClient.Create(ctx, deployns1))
				assert.NoError(t, clients.novaRuntimeClient.Create(ctx, servicens1))
				t.Cleanup(func() {
					cleanCtx, cleanCancel := context.WithTimeout(context.Background(), cleanupTimeout)
					defer cleanCancel()
					if err := client.IgnoreNotFound(clients.novaRuntimeClient.Delete(cleanCtx, deployns1)); err != nil {
						t.Errorf("cleanup: delete deployns1: %v", err)
					}
					if err := client.IgnoreNotFound(clients.novaRuntimeClient.Delete(cleanCtx, servicens1)); err != nil {
						t.Errorf("cleanup: delete servicens1: %v", err)
					}
					if err := client.IgnoreNotFound(clients.novaRuntimeClient.Delete(cleanCtx, ns1)); err != nil {
						t.Errorf("cleanup: delete ns1: %v", err)
					}
					if err := client.IgnoreNotFound(clients.novaRuntimeClient.Delete(cleanCtx, policy)); err != nil {
						t.Errorf("cleanup: delete policy: %v", err)
					}
				})
				return []runtime.Object{policy, ns1, deployns1, servicens1}
			},
			checkDeployAndService: func(t *testing.T, ctx context.Context, novaReplicas, wlc1Replicas, wlc2Replicas int32, objs ...runtime.Object) {
				deployns1 := objs[2].(*appsv1.Deployment)
				ensureDeploymentRunningInNovaAndWorkloadClusters(ctx, t, clients, deployns1, novaReplicas, wlc1Replicas, wlc2Replicas)
				servicens1 := objs[3].(*corev1.Service)
				ensureServiceIngressMergedToNovaFromWorkloadClusters(ctx, t, clients, servicens1)
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := tc.contextFn()
			defer cancel()
			objs := tc.loadFixturesAndCreate(t, ctx, 1)
			tc.checkDeployAndService(t, ctx, 2, 1, 1, objs...)
		})
	}

}
