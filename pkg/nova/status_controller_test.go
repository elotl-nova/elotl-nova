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
	"testing"
	"time"

	policyv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/policy/v1alpha1"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	"k8s.io/client-go/kubernetes/scheme"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"

	elotlk8s "github.com/elotl-nova/elotl-nova/pkg/kubernetes"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	runtimefake "sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func newStatusControllerForGVK(gvk schema.GroupVersionKind) *StatusController {
	fakeClientCP := runtimefake.NewClientBuilder().WithScheme(scheme.Scheme).Build()
	fakeClientWorkload := runtimefake.NewClientBuilder().WithScheme(scheme.Scheme).Build()
	clusterName := "clusterName"
	fakeCPClusterClient := newControlPlaneWithTestCluster(clusterName)
	return &StatusController{
		clusterClient:       fakeClientWorkload,
		cpClient:            fakeClientCP,
		gvk:                 gvk,
		clusterName:         clusterName,
		cpClusterClient:     fakeCPClusterClient,
		reschedulingEnabled: true,
	}
}

func newPodStatusControllerWithFakeClient() *StatusController {
	podGvk := schema.GroupVersionKind{
		Group:   corev1.SchemeGroupVersion.Group,
		Version: corev1.SchemeGroupVersion.Version,
		Kind:    PodKind,
	}
	return newStatusControllerForGVK(podGvk)
}

func newDeployStatusControllerWithFakeClient() *StatusController {
	deployGvk := schema.GroupVersionKind{
		Group:   appsv1.SchemeGroupVersion.Group,
		Version: appsv1.SchemeGroupVersion.Version,
		Kind:    DeploymentKind,
	}
	return newStatusControllerForGVK(deployGvk)
}

func newJobStatusControllerWithFakeClient() *StatusController {
	jobGvk := schema.GroupVersionKind{
		Group:   batchv1.SchemeGroupVersion.Group,
		Version: batchv1.SchemeGroupVersion.Version,
		Kind:    JobKind,
	}
	return newStatusControllerForGVK(jobGvk)
}

func TestStatusController_Reconcile(t *testing.T) {
	ctx := context.TODO()
	podFile := "testdata/pod_nginx_status_controller_test.yaml"
	podId := types.NamespacedName{
		Namespace: "default",
		Name:      "test-pod",
	}

	{
		t.Run("pod does not exist in workload cluster", func(t *testing.T) {
			// Pod does not exist in workload cluster, empty result without error
			controller := newPodStatusControllerWithFakeClient()
			controller.recorder = &eventRecorderMock{}
			cpPod := &corev1.Pod{}
			elotlk8s.LoadResourceFromYaml(t, podFile, cpPod)
			err := controller.cpClient.Create(ctx, cpPod)
			assert.NoError(t, err)
			res, err := controller.Reconcile(ctx, reconcile.Request{
				NamespacedName: podId,
			})
			assert.NoError(t, err)
			assert.Equal(t, reconcile.Result{}, res)
		})
	}

	{
		t.Run("pod does not exist in control plane cluster", func(t *testing.T) {
			// Pod does not exist in control plane cluster, empty result without error
			controller := newPodStatusControllerWithFakeClient()
			pod := &corev1.Pod{}
			elotlk8s.LoadResourceFromYaml(t, podFile, pod)
			err := controller.clusterClient.Create(ctx, pod)
			assert.NoError(t, err)
			res, err := controller.Reconcile(ctx, reconcile.Request{
				NamespacedName: podId,
			})
			assert.NoError(t, err)
			assert.Equal(t, reconcile.Result{}, res)
		})
	}

	{
		// pod status synced to CP cluster
		t.Run("pod status synced to CP cluster", func(t *testing.T) {
			controller := newPodStatusControllerWithFakeClient()

			cpPod := &corev1.Pod{}
			elotlk8s.LoadResourceFromYaml(t, podFile, cpPod)
			cpPod.Status.Phase = corev1.PodPending
			err := controller.cpClient.Create(ctx, cpPod)
			assert.NoError(t, err)

			pod := &corev1.Pod{}
			elotlk8s.LoadResourceFromYaml(t, podFile, pod)
			pod.Status.Phase = corev1.PodRunning
			err = controller.clusterClient.Create(ctx, pod)
			assert.NoError(t, err)

			unstrPod, err := toUnstructured(cpPod)
			assert.NoError(t, err)
			unstrPod.SetKind("Pod")
			schedule, err := newScheduleForWorkload(controller.clusterName, unstrPod, &policyv1alpha1.SchedulePolicy{}, nil)
			assert.NoError(t, err)
			err = controller.cpClient.Create(ctx, schedule)
			assert.NoError(t, err)

			res, err := controller.Reconcile(ctx, reconcile.Request{
				NamespacedName: podId,
			})
			assert.NoError(t, err)
			assert.Equal(t, reconcile.Result{}, res)

			updatedPod := &corev1.Pod{}
			err = controller.cpClient.Get(ctx, podId, updatedPod)
			assert.NoError(t, err)
			assert.Equal(t, corev1.PodRunning, updatedPod.Status.Phase)
		})
	}

	{
		// pod being deleted, so we skip status update
		t.Run("pod being deleted skip status update", func(t *testing.T) {
			podGvk := schema.GroupVersionKind{
				Group:   corev1.SchemeGroupVersion.Group,
				Version: corev1.SchemeGroupVersion.Version,
				Kind:    PodKind,
			}

			cpPod := &corev1.Pod{}
			elotlk8s.LoadResourceFromYaml(t, podFile, cpPod)

			cpPod.Status.Phase = corev1.PodPending

			pod := &corev1.Pod{}
			elotlk8s.LoadResourceFromYaml(t, podFile, pod)
			pod.Status.Phase = corev1.PodRunning

			deletionTimestamp := metav1.NewTime(time.Now())
			cpPod.DeletionTimestamp = &deletionTimestamp
			cpPod.SetFinalizers([]string{"foo"})

			fakeClientCP := runtimefake.NewClientBuilder().WithObjects(cpPod).Build()
			fakeClientWorkload := runtimefake.NewClientBuilder().WithObjects(pod).Build()
			controller := &StatusController{
				clusterClient: fakeClientWorkload,
				cpClient:      fakeClientCP,
				gvk:           podGvk,
			}

			res, err := controller.Reconcile(ctx, reconcile.Request{
				NamespacedName: podId,
			})
			assert.NoError(t, err)
			assert.Equal(t, reconcile.Result{}, res)

			updatedPod := &corev1.Pod{}
			err = controller.cpClient.Get(ctx, podId, updatedPod)
			assert.NoError(t, err)
			assert.Equal(t, corev1.PodPending, updatedPod.Status.Phase)
		})

		t.Run("deployment status synced to CP cluster", func(t *testing.T) {
			controller := newDeployStatusControllerWithFakeClient()
			deployFile := "testdata/deployment_status_available.yaml"
			deployId := types.NamespacedName{
				Namespace: "default",
				Name:      "nginx-deployment-large",
			}
			cpDeploy := &appsv1.Deployment{}
			deploy := &appsv1.Deployment{}
			elotlk8s.LoadResourceFromYaml(t, deployFile, cpDeploy)
			elotlk8s.LoadResourceFromYaml(t, deployFile, deploy)
			deploy.Status.AvailableReplicas = 2
			assert.NoError(t, controller.cpClient.Create(ctx, cpDeploy))
			assert.NoError(t, controller.clusterClient.Create(ctx, deploy))

			unstrDeploy, err := toUnstructured(cpDeploy)
			assert.NoError(t, err)
			unstrDeploy.SetKind("Deployment")
			schedule, err := newScheduleForWorkload(controller.clusterName, unstrDeploy, &policyv1alpha1.SchedulePolicy{}, nil)
			assert.NoError(t, err)
			err = controller.cpClient.Create(ctx, schedule)
			assert.NoError(t, err)

			assert.NoError(t, controller.clusterClient.Get(ctx, deployId, deploy))

			res, err := controller.Reconcile(ctx, reconcile.Request{NamespacedName: deployId})
			assert.NoError(t, err)
			assert.Equal(t, reconcile.Result{}, res)

			updatedDeploy := &appsv1.Deployment{}
			assert.NoError(t, controller.cpClient.Get(ctx, deployId, updatedDeploy))
			assert.Equal(t, deploy.Status.AvailableReplicas, updatedDeploy.Status.AvailableReplicas)

		})

		t.Run("deployment status synced to CP cluster but reconcile requeues for rescheduling", func(t *testing.T) {
			setup := setupUnavailableDeploymentForReschedule(t, ctx, true, "", metav1.Now())

			res, err := setup.controller.Reconcile(
				ctx, reconcile.Request{NamespacedName: setup.deployId})
			assert.NoError(t, err)
			assert.Equal(t, reconcile.Result{RequeueAfter: RescheduleRequeue}, res)

		})

	}
}

func TestStatusController_ReschedulingDisabled(t *testing.T) {
	ctx := context.TODO()

	t.Run("pending deployment does not trigger group reschedule when rescheduling disabled", func(t *testing.T) {
		setup := setupUnavailableDeploymentForReschedule(t, ctx, true, "", metav1.Now())
		setup.controller.reschedulingEnabled = false

		res, err := setup.controller.Reconcile(
			ctx, reconcile.Request{NamespacedName: setup.deployId})
		assert.NoError(t, err)
		// must not requeue for rescheduling
		assert.Equal(t, reconcile.Result{}, res)

		// ScheduleGroup must remain scheduled=true
		// rescheduling was suppressed
		sg := &policyv1alpha1.ScheduleGroup{}
		assert.NoError(t, setup.controller.cpClient.Get(
			ctx, types.NamespacedName{Name: "schedule-policy-1"}, sg))
		assert.True(t, sg.Scheduled,
			"ScheduleGroup.Scheduled should remain true "+
				"when rescheduling is disabled")
	})

	t.Run("status is still propagated to CP when rescheduling disabled", func(t *testing.T) {
		setup := setupUnavailableDeploymentForReschedule(t, ctx, true, "", metav1.Now())
		setup.controller.reschedulingEnabled = false

		// The testdata YAML has availableReplicas:3 in CP;
		// the workload cluster is set to 2 by setup.
		// After reconcile the CP value should be overwritten
		// with the workload cluster value.
		cpDeployBefore := &appsv1.Deployment{}
		assert.NoError(t, setup.controller.cpClient.Get(
			ctx, setup.deployId, cpDeployBefore))
		assert.Equal(t, int32(3),
			cpDeployBefore.Status.AvailableReplicas)

		res, err := setup.controller.Reconcile(
			ctx, reconcile.Request{NamespacedName: setup.deployId})
		assert.NoError(t, err)
		assert.Equal(t, reconcile.Result{}, res)

		// CP deployment status must be updated to match workload
		// cluster even though rescheduling is disabled
		cpDeployAfter := &appsv1.Deployment{}
		assert.NoError(t, setup.controller.cpClient.Get(
			ctx, setup.deployId, cpDeployAfter))
		assert.Equal(t, int32(2), cpDeployAfter.Status.AvailableReplicas,
			"status should be propagated to CP "+
				"regardless of rescheduling flag")
	})
}

// rescheduleTestSetup holds a StatusController wired with recorder
// and metrics, plus the schedule group/policy/deployments/schedule
// created by setupUnavailableDeploymentForReschedule.
type rescheduleTestSetup struct {
	controller     *StatusController
	deployId       types.NamespacedName
	schedulePolicy *policyv1alpha1.SchedulePolicy
	scheduleGroup  *policyv1alpha1.ScheduleGroup
}

// setupUnavailableDeploymentForReschedule creates a deploy
// StatusController (with recorder and metrics) plus an unavailable
// deployment, schedule group, schedule policy, and schedule in both
// the CP and workload fake clients.
//
// When createPolicy is false the schedule policy is not created in
// the CP (the group still references it by name), simulating an
// orphaned group. policyName overrides the schedule group's policy
// name when non-empty.
func setupUnavailableDeploymentForReschedule(
	t *testing.T, ctx context.Context,
	createPolicy bool, policyName string, lastStatusUpdate metav1.Time,
) *rescheduleTestSetup {
	t.Helper()

	controller := newDeployStatusControllerWithFakeClient()
	controller.recorder = &eventRecorderMock{}
	controller.metrics = FakeAgentMetrics
	assert.NoError(t, policyv1alpha1.Install(controller.cpClient.Scheme()))

	schedulePolicy := &policyv1alpha1.SchedulePolicy{}
	scheduleGroup := &policyv1alpha1.ScheduleGroup{}
	elotlk8s.LoadResourceFromYaml(t,
		"testdata/schedule_group_status_controller_test.yaml", scheduleGroup)
	elotlk8s.LoadResourceFromYaml(t,
		"testdata/schedule_policy_status_controller_test.yaml", schedulePolicy)
	if policyName != "" {
		scheduleGroup.Policy.Name = policyName
	}
	scheduleGroup.LastStatusUpdate = lastStatusUpdate

	if createPolicy {
		assert.NoError(t, controller.cpClient.Create(ctx, schedulePolicy))
	}
	assert.NoError(t, controller.cpClient.Create(ctx, scheduleGroup))

	deployFile := "testdata/deployment_status_unavailable.yaml"
	deployId := types.NamespacedName{
		Namespace: "default", Name: "nginx-deployment-large",
	}
	cpDeploy := &appsv1.Deployment{}
	deploy := &appsv1.Deployment{}
	elotlk8s.LoadResourceFromYaml(t, deployFile, cpDeploy)
	elotlk8s.LoadResourceFromYaml(t, deployFile, deploy)
	deploy.Status.AvailableReplicas = 2
	assert.NoError(t, controller.cpClient.Create(ctx, cpDeploy))
	assert.NoError(t, controller.clusterClient.Create(ctx, deploy))

	// Use the policy object for the schedule only when it was
	// created; otherwise pass an empty policy so
	// newScheduleForWorkload doesn't record a UID.
	schedPolicy := schedulePolicy
	if !createPolicy {
		schedPolicy = &policyv1alpha1.SchedulePolicy{}
	}
	unstrDeploy, err := toUnstructured(cpDeploy)
	assert.NoError(t, err)
	unstrDeploy.SetKind("Deployment")
	schedule, err := newScheduleForWorkload(
		controller.clusterName, unstrDeploy, schedPolicy, nil)
	assert.NoError(t, err)
	assert.NoError(t, controller.cpClient.Create(ctx, schedule))

	return &rescheduleTestSetup{
		controller:     controller,
		deployId:       deployId,
		schedulePolicy: schedulePolicy,
		scheduleGroup:  scheduleGroup,
	}
}

func TestStatusController_ReschedulingErrorIsReturned(t *testing.T) {
	ctx := context.TODO()
	setup := setupUnavailableDeploymentForReschedule(
		t, ctx, true, "", metav1.Now())

	// Wrap the cp client with an interceptor that fails the schedule
	// group list call (used by
	// findScheduleGroupAndMarkUnscheduled) with a non-NotFound error,
	// simulating a transient API failure that must be surfaced.
	origClient := setup.controller.cpClient
	setup.controller.cpClient = interceptor.NewClient(
		origClient.(client.WithWatch), interceptor.Funcs{
			List: func(ctx context.Context, c client.WithWatch,
				list client.ObjectList, opts ...client.ListOption) error {
				if _, ok := list.(*policyv1alpha1.ScheduleGroupList); ok {
					return errors.New("simulated transient API error")
				}
				return c.List(ctx, list, opts...)
			},
		})

	res, err := setup.controller.Reconcile(
		ctx, reconcile.Request{NamespacedName: setup.deployId})
	assert.Error(t, err)
	assert.Equal(t, reconcile.Result{}, res)
}

func TestStatusController_MissingPolicyDoesNotBlockReschedule(t *testing.T) {
	ctx := context.TODO()
	// A schedule group referencing a policy that was never created
	// (orphaned group). The reschedule should proceed and mark the
	// group as not scheduled, rather than aborting because the policy
	// is missing.
	setup := setupUnavailableDeploymentForReschedule(t, ctx, false,
		"this-policy-does-not-exist",
		metav1.NewTime(time.Now().Add(-5*time.Minute)))

	// The workload is unavailable and the referenced policy is
	// missing, but the reconcile must not error: the group should be
	// marked for reschedule.
	res, err := setup.controller.Reconcile(
		ctx, reconcile.Request{NamespacedName: setup.deployId})
	assert.NoError(t, err)
	assert.Equal(t, reconcile.Result{}, res)

	// The schedule group must have been marked as not scheduled.
	updatedGroup := &policyv1alpha1.ScheduleGroup{}
	assert.NoError(t, setup.controller.cpClient.Get(
		ctx, types.NamespacedName{Name: "schedule-policy-1"}, updatedGroup))
	assert.False(t, updatedGroup.Scheduled,
		"orphaned group should be marked for reschedule "+
			"even when policy is missing")
}

func fakePod(label string) *corev1.Pod {
	return &corev1.Pod{
		TypeMeta: metav1.TypeMeta{
			Kind:       PodKind,
			APIVersion: corev1.SchemeGroupVersion.Version,
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:         "pod",
			GenerateName: "pod",
			Namespace:    "dummy",
			Labels:       map[string]string{label: label},
		},
	}
}

func TestFilterPodByNamespaceAndLabels(t *testing.T) {
	// Pod without the ScheduleLabelKey are skipped
	assert.False(t, isObjectScheduled(fakePod("dummy")))
	// Pod with the ScheduleLabelKey label are processed
	assert.True(t, isObjectScheduled(fakePod(ScheduleLabelKey)))
}

func TestCheckIfPodsHaveContainerCreatingStatuses(t *testing.T) {
	cases := []struct {
		name     string
		deploy   *appsv1.Deployment
		pods     []corev1.Pod
		expected bool
	}{
		{
			name: "pods are pulling images",
			deploy: &appsv1.Deployment{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "nginx",
					Namespace: "default",
				},
				Spec: appsv1.DeploymentSpec{
					Selector: &metav1.LabelSelector{
						MatchLabels: map[string]string{"app": "nginx"},
					},
				},
			},
			pods: []corev1.Pod{
				{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "nginx-1",
						Namespace: "default",
						Labels:    map[string]string{"app": "nginx"},
					},
					Status: corev1.PodStatus{
						ContainerStatuses: []corev1.ContainerStatus{
							{
								Name: "container-1",
								State: corev1.ContainerState{
									Waiting: &corev1.ContainerStateWaiting{
										Reason: "ContainerCreating",
									},
								},
							},
						},
					},
				},
				{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "nginx-2",
						Namespace: "default",
						Labels:    map[string]string{"app": "nginx"},
					},
					Status: corev1.PodStatus{
						ContainerStatuses: []corev1.ContainerStatus{
							{
								Name: "container-1",
								State: corev1.ContainerState{
									Running: &corev1.ContainerStateRunning{
										StartedAt: metav1.Time{
											Time: time.Time{},
										},
									},
								},
							},
						},
					},
				},
			},
			expected: true,
		},
		{
			name: "pods are running init container",
			deploy: &appsv1.Deployment{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "nginx",
					Namespace: "default",
				},
				Spec: appsv1.DeploymentSpec{
					Selector: &metav1.LabelSelector{
						MatchLabels: map[string]string{"app": "nginx"},
					},
				},
			},
			pods: []corev1.Pod{
				{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "nginx-1",
						Namespace: "default",
						Labels:    map[string]string{"app": "nginx"},
					},
					Status: corev1.PodStatus{
						ContainerStatuses: []corev1.ContainerStatus{
							{
								Name: "container-1",
								State: corev1.ContainerState{
									Waiting: &corev1.ContainerStateWaiting{
										Reason: "PodInitializing",
									},
								},
							},
						},
					},
				},
				{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "nginx-2",
						Namespace: "default",
						Labels:    map[string]string{"app": "nginx"},
					},
					Status: corev1.PodStatus{
						ContainerStatuses: []corev1.ContainerStatus{
							{
								Name: "container-1",
								State: corev1.ContainerState{
									Running: &corev1.ContainerStateRunning{
										StartedAt: metav1.Time{
											Time: time.Time{},
										},
									},
								},
							},
						},
					},
				},
			},
			expected: true,
		},
		{
			name: "pods are pending",
			deploy: &appsv1.Deployment{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "nginx",
					Namespace: "default",
				},
				Spec: appsv1.DeploymentSpec{
					Selector: &metav1.LabelSelector{
						MatchLabels: map[string]string{"app": "nginx"},
					},
				},
			},
			pods: []corev1.Pod{
				{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "nginx-1",
						Namespace: "default",
						Labels:    map[string]string{"app": "nginx"},
					},
					Status: corev1.PodStatus{
						ContainerStatuses: []corev1.ContainerStatus{
							{
								Name:  "container-1",
								State: corev1.ContainerState{},
							},
						},
					},
				},
				{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "nginx-2",
						Namespace: "default",
						Labels:    map[string]string{"app": "nginx"},
					},
					Status: corev1.PodStatus{
						ContainerStatuses: []corev1.ContainerStatus{
							{
								Name:  "container-1",
								State: corev1.ContainerState{},
							},
						},
					},
				},
			},
			expected: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			controller := newDeployStatusControllerWithFakeClient()
			assert.NoError(t, controller.clusterClient.Create(context.TODO(), tc.deploy))
			for _, pod := range tc.pods {
				assert.NoError(t, controller.clusterClient.Create(context.TODO(), &pod))
			}
			assert.Equal(
				t,
				tc.expected,
				controller.checkIfPodsHaveContainerCreatingStatuses(
					context.TODO(),
					tc.deploy.Spec.Selector,
					tc.deploy.GetNamespace(),
				),
			)
		})
	}

}

// setupJobForReschedule creates a Job StatusController plus a non-terminal
// Job in both CP and workload, a schedule policy/group/schedule in the CP,
// and (when withPendingPod is true) an unschedulable pod in the workload
// matching the Job selector.
func setupJobForReschedule(
	t *testing.T, ctx context.Context, withPendingPod bool,
) *StatusController {
	t.Helper()
	controller := newJobStatusControllerWithFakeClient()
	controller.recorder = &eventRecorderMock{}
	controller.metrics = FakeAgentMetrics
	assert.NoError(t, policyv1alpha1.Install(controller.cpClient.Scheme()))

	schedulePolicy := &policyv1alpha1.SchedulePolicy{}
	elotlk8s.LoadResourceFromYaml(t, "testdata/schedule_policy_status_controller_test.yaml", schedulePolicy)
	assert.NoError(t, controller.cpClient.Create(ctx, schedulePolicy))

	jobId := types.NamespacedName{Namespace: "default", Name: "job"}
	scheduleGroup := &policyv1alpha1.ScheduleGroup{
		ObjectMeta: metav1.ObjectMeta{
			Name:   "schedule-policy-1",
			Labels: map[string]string{SchedulePolicyLabelKey: schedulePolicy.GetName()},
		},
		Policy: policyv1alpha1.NamespacedName{Name: schedulePolicy.GetName()},
		ObjectRefs: []policyv1alpha1.ObjectRef{{
			GroupVersionKind: metav1.GroupVersionKind{
				Group: batchv1.GroupName, Version: "v1", Kind: JobKind,
			},
			NamespacedName: policyv1alpha1.NamespacedName{
				Namespace: jobId.Namespace, Name: jobId.Name,
			},
		}},
		// Age the group past RescheduleInitialDelay so the reschedule
		// proceeds to mark the group instead of just requeueing.
		LastStatusUpdate: metav1.NewTime(time.Now().Add(-5 * time.Minute)),
		Scheduled:        true,
	}
	assert.NoError(t, controller.cpClient.Create(ctx, scheduleGroup))

	cpJob := &batchv1.Job{}
	wlJob := &batchv1.Job{}
	elotlk8s.LoadResourceFromYaml(t, "testdata/job_status_running.yaml", cpJob)
	elotlk8s.LoadResourceFromYaml(t, "testdata/job_status_running.yaml", wlJob)
	assert.NoError(t, controller.cpClient.Create(ctx, cpJob))
	assert.NoError(t, controller.clusterClient.Create(ctx, wlJob))

	unstrJob, err := toUnstructured(cpJob)
	assert.NoError(t, err)
	unstrJob.SetKind(JobKind)
	schedule, err := newScheduleForWorkload(controller.clusterName, unstrJob, schedulePolicy, nil)
	assert.NoError(t, err)
	assert.NoError(t, controller.cpClient.Create(ctx, schedule))

	if withPendingPod {
		pod := &corev1.Pod{}
		elotlk8s.LoadResourceFromYaml(t, "testdata/pod_pending_unschedulable.yaml", pod)
		pod.SetName("job-pending")
		pod.SetNamespace(jobId.Namespace)
		pod.SetLabels(map[string]string{"app": "job"})
		assert.NoError(t, controller.clusterClient.Create(ctx, pod))
	}
	return controller
}

func TestStatusController_JobReschedule(t *testing.T) {
	ctx := context.TODO()
	jobId := types.NamespacedName{Namespace: "default", Name: "job"}

	t.Run("non-terminal job with unschedulable pod triggers reschedule", func(t *testing.T) {
		controller := setupJobForReschedule(t, ctx, true)
		res, err := controller.Reconcile(ctx, reconcile.Request{NamespacedName: jobId})
		assert.NoError(t, err)
		// Group is old enough to mark, so reschedule proceeds (no requeue).
		assert.Equal(t, reconcile.Result{}, res)

		sg := &policyv1alpha1.ScheduleGroup{}
		assert.NoError(t, controller.cpClient.Get(
			ctx, types.NamespacedName{Name: "schedule-policy-1"}, sg))
		assert.False(t, sg.Scheduled, "ScheduleGroup should be marked for reschedule")
	})

	t.Run("non-terminal job without pending pod does not reschedule", func(t *testing.T) {
		controller := setupJobForReschedule(t, ctx, false)
		res, err := controller.Reconcile(ctx, reconcile.Request{NamespacedName: jobId})
		assert.NoError(t, err)
		assert.Equal(t, reconcile.Result{}, res)

		sg := &policyv1alpha1.ScheduleGroup{}
		assert.NoError(t, controller.cpClient.Get(
			ctx, types.NamespacedName{Name: "schedule-policy-1"}, sg))
		assert.True(t, sg.Scheduled, "ScheduleGroup should remain scheduled")
	})
}

// newWorkloadClient returns a fake workload-cluster client holding objs. Events are indexed by the
// fields that podRescheduleTriggerNoScale filters on, so Luna node-add events can be looked up.
func newWorkloadClient(objs ...client.Object) client.Client {
	b := runtimefake.NewClientBuilder().WithScheme(scheme.Scheme).WithObjects(objs...)
	eventIndexes := map[string]func(e *corev1.Event) string{
		"involvedObject.name": func(e *corev1.Event) string { return e.InvolvedObject.Name },
		"involvedObject.uid":  func(e *corev1.Event) string { return string(e.InvolvedObject.UID) },
		"involvedObject.kind": func(e *corev1.Event) string { return e.InvolvedObject.Kind },
		"reason":              func(e *corev1.Event) string { return e.Reason },
	}
	for field, value := range eventIndexes {
		b = b.WithIndex(&corev1.Event{}, field, func(o client.Object) []string {
			return []string{value(o.(*corev1.Event))}
		})
	}
	return b.Build()
}

// testPod returns a pod in namespace "default". If scheduledReason is non-empty the pod gets a
// PodScheduled=False condition with that reason; otherwise it has no PodScheduled condition.
func testPod(name string, podLabels map[string]string, scheduledReason string) *corev1.Pod {
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{
		Name: name, Namespace: "default", UID: types.UID(name + "-uid"), Labels: podLabels,
	}}
	if scheduledReason != "" {
		pod.Status.Conditions = []corev1.PodCondition{
			{Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: scheduledReason},
		}
	}
	return pod
}

// podEvent returns an event about pod with the given reason, last seen at t.
func podEvent(pod *corev1.Pod, reason string, t time.Time) *corev1.Event {
	return &corev1.Event{
		ObjectMeta: metav1.ObjectMeta{Name: pod.Name + "-" + reason, Namespace: pod.Namespace},
		InvolvedObject: corev1.ObjectReference{
			Kind: PodKind, Name: pod.Name, Namespace: pod.Namespace, UID: pod.UID,
		},
		Reason:        reason,
		LastTimestamp: metav1.NewTime(t),
	}
}

// podNames returns the names of pods, for easy comparison in assertions.
func podNames(pods []*corev1.Pod) []string {
	names := make([]string, 0, len(pods))
	for _, pod := range pods {
		names = append(names, pod.Name)
	}
	return names
}

// TestRescheduleErrError checks that RescheduleErr wraps the underlying error message.
func TestRescheduleErrError(t *testing.T) {
	err := &RescheduleErr{err: errors.New("boom")}
	assert.Equal(t, "schedule reconciling failed with: boom", err.Error())
}

// TestNextStatusControllerNameIsUnique checks that each call yields a new name for the same kind.
func TestNextStatusControllerNameIsUnique(t *testing.T) {
	gvk := schema.GroupVersionKind{Group: "apps", Version: "v1", Kind: "Deployment"}
	first, second := nextStatusControllerName(gvk), nextStatusControllerName(gvk)
	assert.Contains(t, first, "status-controller-deployment-")
	assert.NotEqual(t, first, second)
}

// TestIsInvalidStatusConditionError checks which apiserver errors are treated as invalid Job conditions.
func TestIsInvalidStatusConditionError(t *testing.T) {
	assert.False(t, isInvalidStatusConditionError(nil))
	assert.False(t, isInvalidStatusConditionError(errors.New("conflict")))
	assert.True(t, isInvalidStatusConditionError(errors.New("cannot set SuccessCriteriaMet without Complete")))
	assert.True(t, isInvalidStatusConditionError(errors.New("cannot set Complete=True without SuccessCriteriaMet")))
}

// TestCorrectJobConditionsUnstructured checks that Job conditions are rebuilt from the succeeded/failed counts.
func TestCorrectJobConditionsUnstructured(t *testing.T) {
	// conditionTypes returns the condition types of job, in order.
	conditionTypes := func(job *unstructured.Unstructured) []string {
		conds, _, _ := unstructured.NestedSlice(job.Object, "status", "conditions")
		types := make([]string, 0, len(conds))
		for _, c := range conds {
			types = append(types, c.(map[string]interface{})["type"].(string))
		}
		return types
	}

	testCases := []struct {
		name          string
		status        map[string]interface{}
		expectedTypes []string
	}{
		{
			name: "succeeded job gets SuccessCriteriaMet and Complete, stale ones are dropped",
			status: map[string]interface{}{
				"succeeded": int64(1),
				"conditions": []interface{}{
					map[string]interface{}{"type": "Complete"},
					map[string]interface{}{"type": "Suspended"},
				},
			},
			expectedTypes: []string{"Suspended", "SuccessCriteriaMet", "Complete"},
		},
		{
			name:          "failed job gets Failed",
			status:        map[string]interface{}{"failed": int64(1)},
			expectedTypes: []string{"Failed"},
		},
		{
			name: "failed job with Failed already keeps a single Failed",
			status: map[string]interface{}{
				"failed":     int64(1),
				"conditions": []interface{}{map[string]interface{}{"type": "Failed"}},
			},
			expectedTypes: []string{"Failed"},
		},
		{
			name:          "running job gets no conditions",
			status:        map[string]interface{}{"active": int64(1)},
			expectedTypes: []string{},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			job := &unstructured.Unstructured{Object: map[string]interface{}{"status": tc.status}}
			require.NoError(t, correctJobConditionsUnstructured(job))
			assert.Equal(t, tc.expectedTypes, conditionTypes(job))
		})
	}
}

// TestListPodsRequeuesOnError checks that a failed pod List asks the caller to retry.
func TestListPodsRequeuesOnError(t *testing.T) {
	s := newPodStatusControllerWithFakeClient()
	s.clusterClient = runtimefake.NewClientBuilder().WithScheme(scheme.Scheme).
		WithInterceptorFuncs(interceptor.Funcs{
			List: func(context.Context, client.WithWatch, client.ObjectList, ...client.ListOption) error {
				return errors.New("list failed")
			},
		}).Build()

	requeue, pods := s.listPods(context.Background(), labels.Everything(), "default")

	assert.True(t, requeue)
	assert.Empty(t, pods)
}

// TestGetPodsByWorkload checks how pods are matched to Ray clusters, NIMServices and name labels.
func TestGetPodsByWorkload(t *testing.T) {
	ctx := context.Background()
	s := newPodStatusControllerWithFakeClient()
	s.clusterClient = newWorkloadClient(
		testPod("ray-head", map[string]string{RayClusterName: "raycluster-a"}, ""),
		testPod("ray-worker", map[string]string{RayClusterName: "raycluster-a-workers"}, ""),
		testPod("other-ray", map[string]string{RayClusterName: "other"}, ""),
		testPod("nim", map[string]string{AppPartOfLabel: NIMServiceAppLabelValue, "app.kubernetes.io/instance": "llm"}, ""),
		testPod("not-nim", map[string]string{"app.kubernetes.io/instance": "llm"}, ""),
		testPod("named", map[string]string{"app": "web"}, ""),
	)

	// Ray pods match on a prefix of the ray.io/cluster label value.
	_, pods := s.getRayClusterPods(ctx, "raycluster-a", "default")
	assert.ElementsMatch(t, []string{"ray-head", "ray-worker"}, podNames(pods))

	// NIMService pods need both the part-of and instance labels.
	_, pods = s.getNIMServicePods(ctx, "llm", "default")
	assert.Equal(t, []string{"nim"}, podNames(pods))

	_, pods = s.getNameLabelPods(ctx, "web", "default", "app")
	assert.Equal(t, []string{"named"}, podNames(pods))
}

// TestGetPendingPods checks that only Unschedulable pods are pending, and that a pod not yet
// considered by the scheduler (no PodScheduled condition) causes a requeue.
func TestGetPendingPods(t *testing.T) {
	s := newPodStatusControllerWithFakeClient()
	unschedulable := testPod("unschedulable", nil, corev1.PodReasonUnschedulable)
	gated := testPod("gated", nil, corev1.PodReasonSchedulingGated)
	unknown := testPod("unknown", nil, "")

	requeue, pending := s.getPendingPods(context.Background(), []*corev1.Pod{unschedulable, gated})
	assert.False(t, requeue)
	assert.Equal(t, []string{"unschedulable"}, podNames(pending))

	requeue, _ = s.getPendingPods(context.Background(), []*corev1.Pod{unknown})
	assert.True(t, requeue)
}

// TestGetWorkloadPendingPods checks the per-workload pending pod lookups.
func TestGetWorkloadPendingPods(t *testing.T) {
	ctx := context.Background()
	s := newPodStatusControllerWithFakeClient()
	s.clusterClient = newWorkloadClient(
		testPod("ray", map[string]string{RayClusterName: "rc"}, corev1.PodReasonUnschedulable),
		testPod("nim", map[string]string{AppPartOfLabel: NIMServiceAppLabelValue, "app.kubernetes.io/instance": "llm"}, corev1.PodReasonUnschedulable),
		testPod("web", map[string]string{"app": "web"}, corev1.PodReasonUnschedulable),
	)

	_, pending := s.getRayClusterPendingPods(ctx, "rc", "default")
	assert.Equal(t, []string{"ray"}, podNames(pending))

	_, pending = s.getNIMServicePendingPods(ctx, "llm", "default")
	assert.Equal(t, []string{"nim"}, podNames(pending))

	_, pending = s.getNameLabelPendingPods(ctx, "web", "default", "app")
	assert.Equal(t, []string{"web"}, podNames(pending))

	// No matching pods: nothing pending and no requeue.
	requeue, pending := s.getNameLabelPendingPods(ctx, "missing", "default", "app")
	assert.False(t, requeue)
	assert.Empty(t, pending)
}

// TestNoScalePods checks that a pod is "no-scale" when Luna's latest event says it could not add a node.
func TestNoScalePods(t *testing.T) {
	ctx := context.Background()
	now := time.Now()
	// Luna could not add a node for this pod.
	noScale := testPod("no-scale", map[string]string{"app": "web", RayClusterName: "rc",
		AppPartOfLabel: NIMServiceAppLabelValue, "app.kubernetes.io/instance": "llm"}, corev1.PodReasonUnschedulable)
	// Luna failed earlier but has since added a node for this pod.
	recovered := testPod("recovered", map[string]string{"app": "api"}, corev1.PodReasonUnschedulable)

	s := newPodStatusControllerWithFakeClient()
	s.clusterClient = newWorkloadClient(
		noScale, recovered,
		podEvent(noScale, LunaNoNodeAddRqstEventName, now),
		podEvent(recovered, LunaNoNodeAddRqstEventName, now.Add(-time.Minute)),
		podEvent(recovered, LunaNodeAddRqstEventName, now),
	)

	assert.Equal(t, []string{"no-scale"}, podNames(s.getNoScalePods(ctx, []*corev1.Pod{noScale, recovered})))

	_, pods := s.getRayClusterNoScalePods(ctx, "rc", "default")
	assert.Equal(t, []string{"no-scale"}, podNames(pods))
	_, pods = s.getNIMServiceNoScalePods(ctx, "llm", "default")
	assert.Equal(t, []string{"no-scale"}, podNames(pods))
	_, pods = s.getNameLabelNoScalePods(ctx, "web", "default", "app")
	assert.Equal(t, []string{"no-scale"}, podNames(pods))

	assert.True(t, s.checkIfPodsHaveNoScale(ctx, &metav1.LabelSelector{MatchLabels: map[string]string{"app": "web"}}, "default"))

	// The fake client ignores the raw selector used by checkIfPodsHaveNoScale, so check the
	// negative case against a cluster holding only the recovered pod.
	s.clusterClient = newWorkloadClient(
		recovered,
		podEvent(recovered, LunaNoNodeAddRqstEventName, now.Add(-time.Minute)),
		podEvent(recovered, LunaNodeAddRqstEventName, now),
	)
	assert.False(t, s.checkIfPodsHaveNoScale(ctx, &metav1.LabelSelector{MatchLabels: map[string]string{"app": "api"}}, "default"))
}

// TestUnplacedPodsRescheduleTrigger checks that rescheduling is triggered only when the workload has
// unplaced pods: pending pods without autoscaling, or no-scale pods with autoscaling.
func TestUnplacedPodsRescheduleTrigger(t *testing.T) {
	ctx := context.Background()
	workload := &unstructured.Unstructured{}
	workload.SetName("web")
	workload.SetNamespace("default")

	t.Run("pending pod triggers without autoscaling", func(t *testing.T) {
		s := newPodStatusControllerWithFakeClient()
		s.clusterClient = newWorkloadClient(testPod("p", map[string]string{"app": "web"}, corev1.PodReasonUnschedulable))

		requeue, triggered := s.unplacedPodsRescheduleTrigger(ctx, workload, "Kind", "app", false, false)
		assert.False(t, requeue)
		assert.True(t, triggered)
	})

	t.Run("no-scale pod triggers with autoscaling", func(t *testing.T) {
		pod := testPod("p", map[string]string{"app": "web"}, corev1.PodReasonUnschedulable)
		s := newPodStatusControllerWithFakeClient()
		s.clusterClient = newWorkloadClient(pod, podEvent(pod, LunaNoNodeAddRqstEventName, time.Now()))

		requeue, triggered := s.unplacedPodsRescheduleTrigger(ctx, workload, "Kind", "app", true, false)
		assert.False(t, requeue)
		assert.True(t, triggered)
	})

	t.Run("no unplaced pods does not trigger, optionally requeues", func(t *testing.T) {
		s := newPodStatusControllerWithFakeClient()
		s.clusterClient = newWorkloadClient()

		requeue, triggered := s.unplacedPodsRescheduleTrigger(ctx, workload, "Kind", "app", false, false)
		assert.False(t, requeue)
		assert.False(t, triggered)

		requeue, triggered = s.unplacedPodsRescheduleTrigger(ctx, workload, "Kind", "app", false, true)
		assert.True(t, requeue)
		assert.False(t, triggered)
	})
}

// TestChooseReschedCluster checks which target cluster a multi-cluster Ray worker is relocated to.
func TestChooseReschedCluster(t *testing.T) {
	ctx := context.Background()
	// placeholder returns a Ray pod already rescheduled to cluster.
	placeholder := func(name, cluster string) *corev1.Pod {
		pod := testPod(name, map[string]string{RayClusterName: "rc"}, "")
		pod.Annotations = map[string]string{ReschedToAnnotation: cluster}
		return pod
	}
	s := newPodStatusControllerWithFakeClient()

	// No targets, or a single target, need no lookup.
	cluster, err := s.chooseReschedCluster(ctx, "default", "rc", map[string]int64{})
	require.NoError(t, err)
	assert.Equal(t, EmptyClusterName, cluster)
	cluster, err = s.chooseReschedCluster(ctx, "default", "rc", map[string]int64{"c1": 1})
	require.NoError(t, err)
	assert.Equal(t, "c1", cluster)

	// c1 already holds its 1 replica as a placeholder, so the next worker goes to c2.
	s.clusterClient = newWorkloadClient(placeholder("p1", "c1"))
	cluster, err = s.chooseReschedCluster(ctx, "default", "rc", map[string]int64{"c1": 1, "c2": 1})
	require.NoError(t, err)
	assert.Equal(t, "c2", cluster)

	// Both targets are full.
	s.clusterClient = newWorkloadClient(placeholder("p1", "c1"), placeholder("p2", "c2"))
	cluster, err = s.chooseReschedCluster(ctx, "default", "rc", map[string]int64{"c1": 1, "c2": 1})
	require.NoError(t, err)
	assert.Equal(t, EmptyClusterName, cluster)
}

// TestGetNovaWorkloadObjForPodEvent checks that a Luna pod event is traced to the pod's top-level,
// Nova-scheduled owner.
func TestGetNovaWorkloadObjForPodEvent(t *testing.T) {
	ctx := context.Background()
	// eventFor returns an events.k8s.io-style event about the pod named podName.
	eventFor := func(podName string) *unstructured.Unstructured {
		event := &unstructured.Unstructured{Object: map[string]interface{}{
			"regarding": map[string]interface{}{"name": podName},
		}}
		event.SetNamespace("default")
		return event
	}
	// ownedBy makes owner the controller of obj.
	ownedBy := func(obj, owner client.Object, kind string) {
		obj.SetOwnerReferences([]metav1.OwnerReference{{APIVersion: "apps/v1", Kind: kind, Name: owner.GetName()}})
	}

	deploy := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{
		Name: "web", Namespace: "default", Labels: map[string]string{ScheduleLabelKey: "policy"},
	}}
	rs := &appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{Name: "web-rs", Namespace: "default"}}
	ownedBy(rs, deploy, DeploymentKind)
	pod := testPod("web-pod", nil, "")
	ownedBy(pod, rs, "ReplicaSet")
	unscheduledPod := testPod("lonely-pod", nil, "")

	s := newPodStatusControllerWithFakeClient()
	s.clusterClient = newWorkloadClient(deploy, rs, pod, unscheduledPod)

	t.Run("returns the Nova-scheduled Deployment", func(t *testing.T) {
		obj, kind, err := s.getNovaWorkloadObjForPodEvent(ctx, eventFor("web-pod"))
		require.NoError(t, err)
		assert.Equal(t, DeploymentKind, kind)
		assert.Equal(t, "web", obj.GetName())
	})

	t.Run("errors when the top-level owner is not Nova-scheduled", func(t *testing.T) {
		_, kind, err := s.getNovaWorkloadObjForPodEvent(ctx, eventFor("lonely-pod"))
		assert.ErrorContains(t, err, "top-level owner unscheduled")
		assert.Equal(t, EventKind, kind)
	})

	t.Run("errors when the event names no pod", func(t *testing.T) {
		_, _, err := s.getNovaWorkloadObjForPodEvent(ctx, eventFor(""))
		assert.ErrorContains(t, err, "missing or invalid name")
	})

	t.Run("errors when the pod does not exist", func(t *testing.T) {
		_, _, err := s.getNovaWorkloadObjForPodEvent(ctx, eventFor("gone"))
		assert.Error(t, err)
	})
}
