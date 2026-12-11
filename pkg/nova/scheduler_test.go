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
	b64 "encoding/base64"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	runtimefake "sigs.k8s.io/controller-runtime/pkg/client/fake"

	clusterv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/cluster/v1alpha1"
	policy "github.com/elotl-nova/elotl-nova/pkg/apis/policy/v1alpha1"
	policylisters "github.com/elotl-nova/elotl-nova/pkg/generated/listers/policy/v1alpha1"
	elotlk8s "github.com/elotl-nova/elotl-nova/pkg/kubernetes"
	"github.com/elotl-nova/elotl-nova/pkg/nova/dynamicinformer"
	"github.com/elotl-nova/elotl-nova/pkg/nova/scheduler"
)

var defaultNamespace = &corev1.Namespace{
	ObjectMeta: metav1.ObjectMeta{
		Name:   "default",
		Labels: map[string]string{"kubernetes.io/metadata.name": "default"},
	},
}

func newFakeDynamicClient(objects ...runtime.Object) *dynamicfake.FakeDynamicClient {
	runtimeScheme := runtime.NewScheme()
	_ = scheme.AddToScheme(runtimeScheme)
	_ = apiextensionsv1.AddToScheme(runtimeScheme)
	_ = policy.Install(runtimeScheme)
	_ = clusterv1alpha1.Install(runtimeScheme)

	return dynamicfake.NewSimpleDynamicClient(runtimeScheme, objects...)
}

type eventMock struct {
	object    runtime.Object
	eventtype string
	reason    string
	message   string
}

type eventRecorderMock struct {
	events []eventMock
}

func (e *eventRecorderMock) Event(object runtime.Object, eventtype, reason, message string) {
	e.events = append(e.events, eventMock{
		object:    object,
		eventtype: eventtype,
		reason:    reason,
		message:   message,
	})
}

func (e *eventRecorderMock) Eventf(
	regarding runtime.Object,
	related runtime.Object,
	eventtype,
	reason,
	action,
	messageFmt string,
	args ...interface{},
) {
	message := fmt.Sprintf(messageFmt, args...)
	e.events = append(e.events, eventMock{
		object:    regarding,
		eventtype: eventtype,
		reason:    reason,
		message:   message,
	})
}

func (e *eventRecorderMock) AnnotatedEventf(object runtime.Object, annotations map[string]string, eventtype, reason, messageFmt string, args ...interface{}) {
	// TODO implement me
}

// fakePolicyLister implements policylisters.SchedulePolicyLister for testing.
type fakePolicyLister struct {
	client client.Client
}

func newFakePolicyLister(c client.Client) policylisters.SchedulePolicyLister {
	return &fakePolicyLister{client: c}
}

func (f *fakePolicyLister) List(selector labels.Selector) ([]*policy.SchedulePolicy, error) {
	list := &policy.SchedulePolicyList{}
	err := f.client.List(context.Background(), list)
	if err != nil {
		return nil, err
	}
	var res []*policy.SchedulePolicy
	for i := range list.Items {
		if selector.Matches(labels.Set(list.Items[i].Labels)) {
			res = append(res, &list.Items[i])
		}
	}
	return res, nil
}

func (f *fakePolicyLister) Get(name string) (*policy.SchedulePolicy, error) {
	sp := &policy.SchedulePolicy{}
	err := f.client.Get(context.Background(), types.NamespacedName{Name: name}, sp)
	if err != nil {
		if apierrors.IsNotFound(err) {
			return nil, apierrors.NewNotFound(policy.Resource("schedulepolicy"), name)
		}
		return nil, err
	}
	return sp, nil
}

// fakeNamespaceLister implements corelisters.NamespaceLister for testing.
type fakeNamespaceLister struct {
	client client.Client
}

func newFakeNamespaceLister(c client.Client) *fakeNamespaceLister {
	return &fakeNamespaceLister{client: c}
}

func (f *fakeNamespaceLister) List(selector labels.Selector) ([]*corev1.Namespace, error) {
	list := &corev1.NamespaceList{}
	err := f.client.List(context.Background(), list)
	if err != nil {
		return nil, err
	}
	var res []*corev1.Namespace
	for i := range list.Items {
		if selector.Matches(labels.Set(list.Items[i].Labels)) {
			res = append(res, &list.Items[i])
		}
	}
	return res, nil
}

func (f *fakeNamespaceLister) Get(name string) (*corev1.Namespace, error) {
	ns := &corev1.Namespace{}
	err := f.client.Get(context.Background(), types.NamespacedName{Name: name}, ns)
	if err != nil {
		if apierrors.IsNotFound(err) {
			return nil, apierrors.NewNotFound(corev1.Resource("namespace"), name)
		}
		return nil, err
	}
	return ns.DeepCopy(), nil
}

func newTestScheme() *runtime.Scheme {
	s := runtime.NewScheme()
	_ = scheme.AddToScheme(s)
	_ = clusterv1alpha1.Install(s)
	_ = policy.Install(s)
	return s
}

// initObjects will trigger scheduler's reconcile function
func newSchedulerWithFakeClient(initObjects ...runtime.Object) (*Scheduler, client.Client) {
	s := newTestScheme()

	fakeClient := runtimefake.NewClientBuilder().
		WithScheme(s).
		WithRuntimeObjects(initObjects...).Build()
	fakeDynamicClient := newFakeDynamicClient(initObjects...)

	configMap := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "nova-scheduling-exclusions",
			Namespace: "default",
		},
		Data: map[string]string{
			"namespaces":     "kube-*",
			"cluster-scoped": "",
			"labels":         "",
		},
	}

	if err := fakeClient.Create(context.TODO(), configMap); err != nil {
		klog.Fatalf("Error creating test config map: %v", err)
	}

	configManager := scheduler.NewSchedulerConfigManager(fakeClient, "default")

	testScheduler := &Scheduler{
		Client:         fakeClient,
		DynamicClient:  fakeDynamicClient,
		DiscoverClient: fake.NewClientset().Discovery(),
		ScheduleReconciler: &ScheduleReconciler{
			Client:        fakeClient,
			EventRecorder: &eventRecorderMock{},
			ClusterLister: newFakeClusterLister(fakeClient),
		},
		schedulePolicyLister: newFakePolicyLister(fakeClient),
		NamespaceLister:      newFakeNamespaceLister(fakeClient),
		EventRecorder:        &eventRecorderMock{},
		ConfigManager:        configManager,
	}
	return testScheduler, fakeClient
}

func TestSchedulerStart(t *testing.T) {

	testCases := []struct {
		name          string
		yamlFile      string
		targetCluster string
	}{
		{"pod_with_no_cluster_annotation", "testdata/pod_gpu_demo.yaml", ""},
		{"pod_with_cluster_annotation", "testdata/pod_with_cluster_annotation.yaml", "kind-workload-1"},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			obj := &unstructured.Unstructured{}
			elotlk8s.LoadResourceFromYaml(t, testCase.yamlFile, obj)
			scheduler, client := newSchedulerWithFakeClient(defaultNamespace, obj)
			ctx, cancel := context.WithTimeout(context.Background(), time.Second*2)
			defer cancel()
			err := scheduler.Start(ctx)
			assert.Nil(t, err)

			scheduleNamespacedName := types.NamespacedName{
				Namespace: clusterNamespace(testCase.targetCluster),
				Name:      scheduleName("pod", obj.GetNamespace(), obj.GetName()),
			}
			retrievedSchedule := &corev1.ConfigMap{}

			err = client.Get(context.TODO(), scheduleNamespacedName, retrievedSchedule)
			if testCase.targetCluster == "" {
				assert.True(t, apierrors.IsNotFound(err))
			} else {
				assert.Nil(t, err)
				assert.Equal(t, SchedulePending, retrievedSchedule.Data["status"])

				pod := &corev1.Pod{}
				err = client.Get(context.TODO(), types.NamespacedName{Namespace: obj.GetNamespace(), Name: obj.GetName()}, pod)
				assert.Nil(t, err)
				assert.Equal(t, testCase.targetCluster, pod.GetLabels()[TargetClusterLabelKey])
			}
		})
	}

}

func TestSchedulerReconcilePodScheduling(t *testing.T) {

	// create scheduler
	scheduler, client := newSchedulerWithFakeClient(defaultNamespace)

	// Test is not using policyController.onAdd to add ForceGroupByKey
	schedulePolicyFilename := "testdata/schedule_policy.yaml"
	p := &policy.SchedulePolicy{}
	elotlk8s.LoadResourceFromYaml(t, schedulePolicyFilename, p)
	if err := client.Create(context.TODO(), p); err != nil {
		klog.Fatalf("Error creating test policy: %v", err)
	}
	scheduler.schedulePolicyLister = newFakePolicyLister(client)
	targetCluster := "kind-workload-1"
	clusterDetails := &ClusterDetails{
		Provider:          "kind",
		KubernetesVersion: "v1.22.0",
		KubernetesCluster: targetCluster,
	}
	labels := createLabelSetFromClusterDetails(targetCluster, clusterDetails)
	clusterObj := &clusterv1alpha1.Cluster{
		Spec: clusterv1alpha1.ClusterSpec{
			Name:              targetCluster,
			KubernetesVersion: "v1.22.0",
			KubernetesCluster: targetCluster,
			Provider:          "kind",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:   targetCluster,
			Labels: labels,
		},
		Status: clusterv1alpha1.ClusterStatus{
			Conditions:     []clusterv1alpha1.ClusterCondition{},
			LastUpdateTime: metav1.Now(),
			AvailableResources: map[string]corev1.ResourceList{
				"node-1": {
					corev1.ResourceCPU:    resource.MustParse("2000m"), // 2 CPU cores
					corev1.ResourceMemory: resource.MustParse("10Gi"),  // 10 GB
				},
				"node-2": {
					corev1.ResourceCPU:    resource.MustParse("4000m"), // 4 CPU cores
					corev1.ResourceMemory: resource.MustParse("10Gi"),  // 10 GB
				},
				"node-3": {
					corev1.ResourceCPU:    resource.MustParse("1000m"), // 1 CPU core
					corev1.ResourceMemory: resource.MustParse("10Gi"),  // 10 GB
				},
			},
		},
	}
	assert.NoError(t, client.Create(context.TODO(), clusterObj))

	for _, podFilename := range []string{
		"testdata/pod_with_cluster_annotation.yaml",
	} {
		t.Run(podFilename, func(t *testing.T) {
			pod := &corev1.Pod{}
			pod.ResourceVersion = "1"
			elotlk8s.LoadResourceFromYaml(t, podFilename, pod)
			if pod.Annotations == nil {
				pod.Annotations = make(map[string]string)
			}
			if pod.Labels == nil {
				pod.Labels = make(map[string]string)
			}

			scheduleNamespacedName := types.NamespacedName{Namespace: clusterNamespace(targetCluster), Name: scheduleName("pod", pod.Namespace, pod.Name)}
			retrievedSchedule := &corev1.ConfigMap{}

			{
				err := client.Get(context.TODO(), scheduleNamespacedName, retrievedSchedule)
				assert.True(t, apierrors.IsNotFound(err), "the schedule should not exist")
			}

			// test creation
			{
				// Create the pod in the fake client first
				podToCreate := pod.DeepCopy()
				podToCreate.ResourceVersion = "" // Clear ResourceVersion before create
				err := client.Create(context.TODO(), podToCreate)
				assert.NoError(t, err, "should be able to create pod in fake client")

				// Test is not mocking pod update done by OnAdd to add TargetClusterLabelKey.
				// Add key in advance so label isn't empty after OnAdd call, which would imply placement failure.
				pod.Labels[TargetClusterLabelKey] = "whatever"

				scheduler.OnAdd(pod)
				err = client.Get(context.TODO(), scheduleNamespacedName, retrievedSchedule)
				assert.Nil(t, err, "reconciling on a new pod should result in a new schedule")
				assert.Equal(t, SchedulePending, retrievedSchedule.Data["status"], "new schedule's status should be pending")
			}

			originalHash := retrievedSchedule.Data["manifest-hash"]

			// test update on status field
			{
				newPod := pod.DeepCopy()
				newPod.Status.PodIP = "10.0.0.2"
				scheduler.OnUpdate(pod, newPod)
				err := client.Get(context.TODO(), scheduleNamespacedName, retrievedSchedule)
				assert.Nil(t, err, "the original schedule should still be there")
				assert.Equal(t, SchedulePending, retrievedSchedule.Data["status"], "schedule's status should be pending")
				assert.Equal(t, originalHash, retrievedSchedule.Data["manifest-hash"], "updating status field should not rewrite hash")
			}

			// test update on annotations
			{
				newPod := pod.DeepCopy()

				newPod.Annotations["test-annotation-key"] = "test-annotation-value"
				newPod.ResourceVersion = "2"
				scheduler.OnUpdate(pod, newPod)
				err := client.Get(context.TODO(), scheduleNamespacedName, retrievedSchedule)
				assert.Nil(t, err, "the original schedule should still be there")
				assert.Equal(t, SchedulePending, retrievedSchedule.Data["status"], "schedule's status should be pending")
				assert.NotEqual(t, originalHash, retrievedSchedule.Data["manifest-hash"], "updating annotation field should rewrite hash")
			}

			// test update on cluster annotations
			{
				newPod := pod.DeepCopy()
				newPod.Annotations[ClusterAnnotationKey] = "newcluster"
				scheduler.OnUpdate(pod, newPod)

				err := client.Get(context.TODO(), scheduleNamespacedName, retrievedSchedule)
				assert.NoError(t, err, "should be able to get the original schedule")
				assert.NotNil(t, retrievedSchedule.GetDeletionTimestamp(), "the original schedule should have a deletion timestamp set")

				newScheduleNamespacedName := types.NamespacedName{
					Namespace: clusterNamespace("newcluster"),
					Name:      scheduleName("pod", pod.Namespace, pod.Name),
				}
				newSchedule := &corev1.ConfigMap{}
				err = client.Get(context.TODO(), newScheduleNamespacedName, newSchedule)
				assert.Nil(t, err, "a new schedule was created")
				assert.Equal(
					t,
					SchedulePending,
					newSchedule.Data["status"],
					"the new schedule's status should be pending",
				)
				previousHash := retrievedSchedule.Data["manifest-hash"]
				assert.NotEqual(
					t,
					previousHash,
					newSchedule.Data["manifest-hash"],
					"the new schedule's hash should be different from the old one",
				)
			}

			// test deletion
			{
				scheduler.OnDelete(pod)
				err := client.Get(context.TODO(), scheduleNamespacedName, retrievedSchedule)
				assert.NoError(t, err, "should be able to get the schedule")
				assert.NotNil(t, retrievedSchedule.GetDeletionTimestamp(), "the schedule should have a deletion timestamp set")
			}
		})
	}
}

func TestSchedulerReconcile_ConfigMap_Data(t *testing.T) {

	// create scheduler
	scheduler, k8sClient := newSchedulerWithFakeClient(defaultNamespace)

	// Test is not using policyController.onAdd to add ForceGroupByKey
	schedulePolicyFilename := "testdata/schedule_policy.yaml"
	p := &policy.SchedulePolicy{}
	elotlk8s.LoadResourceFromYaml(t, schedulePolicyFilename, p)
	if err := k8sClient.Create(context.TODO(), p); err != nil {
		klog.Fatalf("Error creating test policy: %v", err)
	}
	scheduler.schedulePolicyLister = newFakePolicyLister(k8sClient)
	targetCluster := "kind-workload-1"
	clusterDetails := &ClusterDetails{
		Provider:          "kind",
		KubernetesVersion: "v1.22.0",
		KubernetesCluster: targetCluster,
	}
	labels := createLabelSetFromClusterDetails(targetCluster, clusterDetails)
	clusterObj := &clusterv1alpha1.Cluster{
		Spec: clusterv1alpha1.ClusterSpec{
			Name:              targetCluster,
			KubernetesVersion: "v1.22.0",
			KubernetesCluster: targetCluster,
			Provider:          "kind",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:   targetCluster,
			Labels: labels,
		},
		Status: clusterv1alpha1.ClusterStatus{
			Conditions:     []clusterv1alpha1.ClusterCondition{},
			LastUpdateTime: metav1.Now(),
		},
	}
	assert.NoError(t, k8sClient.Create(context.TODO(), clusterObj))

	// create a config map which will be the k8s object placed by Nova
	cm := &corev1.ConfigMap{}
	elotlk8s.LoadResourceFromYaml(t, "testdata/configmap_with_cluster_annotation.yaml", cm)

	scheduleNamespacedName := types.NamespacedName{
		Namespace: clusterNamespace(targetCluster),
		Name:      scheduleName("configmap", cm.Namespace, cm.Name),
	}

	// ensure that the Schedule CM has not yet been created
	retrievedSchedule := &corev1.ConfigMap{}
	{
		err := k8sClient.Get(context.TODO(), scheduleNamespacedName, retrievedSchedule)
		assert.True(t, apierrors.IsNotFound(err), "the schedule should not exist")
	}

	// test creation
	{
		cm.ResourceVersion = "123"

		// Create the sample workload (the haproxy ConfigMap)
		scheduler.OnAdd(cm)

		// Check if the Schedule CM corresponding to the HA proxy CM got created as expected
		err := k8sClient.Get(context.TODO(), scheduleNamespacedName, retrievedSchedule)
		configMapList := &corev1.ConfigMapList{}
		if err := k8sClient.List(context.Background(), configMapList, &client.ListOptions{}); err != nil {
			fmt.Println("Error listing ConfigMaps:", err)
		}

		klog.Infof("Schedule ConfigMap's Status is: %s", retrievedSchedule.Data["status"])

		assert.Nil(t, err, "reconciling on a new cm should result in a new schedule")
		assert.Equal(t, SchedulePending, retrievedSchedule.Data["status"], "new schedule's status should be pending")
	}

	originalHash := retrievedSchedule.Data["manifest-hash"]

	// test update on status field
	{
		newCm := cm.DeepCopy()
		newCm.ResourceVersion = "124" // Fake client does not bump resource version, so need to do it manually :p
		newData := `defaults
  mode tcp
  timeout connect 5000ms
  timeout client 50000ms
  timeout server 50000ms
frontend fe_main
  bind *:27017
  default_backend be_db_1
backend be_db_2
  server db2 xyz.eu-west-2.elb.amazonaws.com:27017 check`

		newCm.Data["haproxy.cfg"] = newData
		scheduler.OnUpdate(cm, newCm)
		err := k8sClient.Get(context.TODO(), scheduleNamespacedName, retrievedSchedule)
		assert.Nil(t, err, "the original schedule should still be there")
		assert.Equal(t, SchedulePending, retrievedSchedule.Data["status"], "schedule's status should be pending")
		assert.NotEqual(t, originalHash, retrievedSchedule.Data["manifest-hash"], "updating status field should not rewrite hash")

		manifest := retrievedSchedule.Data["manifest"]
		decodedManifest, err := b64.StdEncoding.DecodeString(manifest)
		assert.NoError(t, err)
		assert.Contains(t, string(decodedManifest), "xyz.eu-west-2.elb.amazonaws.com", "Scheduled manifest should contain changes")
	}
}

func TestFindTargetCluster(t *testing.T) {
	// Policy returned by scheduler.schedulePolicyLister
	mock := []*policy.SchedulePolicy{
		{
			ObjectMeta: metav1.ObjectMeta{
				Name: "2",
			},
			Spec: policy.SchedulePolicySpec{
				NamespaceSelector: metav1.LabelSelector{
					MatchLabels: map[string]string{
						"kubernetes.io/metadata.name": "default",
					},
				},
				ResourceSelectors: policy.ResourceSelectors{
					LabelSelectors: []metav1.LabelSelector{
						{
							MatchLabels: map[string]string{"label": "value"},
						},
					},
				},
				ClusterSelector: metav1.LabelSelector{
					MatchLabels: map[string]string{
						"kubernetes.io/metadata.name": "cluster2",
					},
				},
				// Test is not using policyController.onAdd to add ForceGroupByKey
				GroupBy: &policy.GroupBy{LabelKey: ForceGroupByKey},
			},
		},
		{
			ObjectMeta: metav1.ObjectMeta{
				Name: "1",
			},
			Spec: policy.SchedulePolicySpec{
				NamespaceSelector: metav1.LabelSelector{
					MatchLabels: map[string]string{
						"kubernetes.io/metadata.name": "default",
					},
				},
				ResourceSelectors: policy.ResourceSelectors{
					LabelSelectors: []metav1.LabelSelector{
						{
							MatchLabels: map[string]string{"label": "value"},
						},
					},
				},
				ClusterSelector: metav1.LabelSelector{
					MatchLabels: map[string]string{
						"kubernetes.io/metadata.name": "cluster1",
					},
				},
				// Test is not using policyController.onAdd to add ForceGroupByKey
				GroupBy: &policy.GroupBy{LabelKey: ForceGroupByKey},
			},
		},
		{
			ObjectMeta: metav1.ObjectMeta{
				Name: "policy-without-assignment",
			},
			Spec: policy.SchedulePolicySpec{
				NamespaceSelector: metav1.LabelSelector{
					MatchLabels: map[string]string{
						"kubernetes.io/metadata.name": "default",
					},
				},
				ResourceSelectors: policy.ResourceSelectors{
					LabelSelectors: []metav1.LabelSelector{
						{
							MatchLabels: map[string]string{"label": "value2"},
						},
					},
				},
				// Test is not using policyController.onAdd to add ForceGroupByKey
				GroupBy: &policy.GroupBy{LabelKey: ForceGroupByKey},
			},
		},
	}

	scheduler, client := newSchedulerWithFakeClient(defaultNamespace)
	for _, p := range mock {
		if err := client.Create(context.TODO(), p); err != nil {
			klog.Fatalf("Error creating test policy: %v", err)
		}
	}
	scheduler.schedulePolicyLister = newFakePolicyLister(client)

	var testCases = []struct {
		filename               string
		expectedTargetCluster  string
		expectedMatchingPolicy string
		skipGroupUpdate        bool
	}{
		{
			filename:               "testdata/pod_with_cluster_annotation.yaml",
			expectedTargetCluster:  "kind-workload-1",
			expectedMatchingPolicy: "",
			skipGroupUpdate:        false,
		},
		{
			filename:               "testdata/pod_no_annotation_no_label.yaml",
			expectedTargetCluster:  "",
			expectedMatchingPolicy: "",
			skipGroupUpdate:        false,
		},
		{
			filename:               "testdata/pod_no_annotation_cluster_label_and_resource_req.yaml",
			expectedTargetCluster:  "cluster-with-resources",
			expectedMatchingPolicy: "policy-without-assignment",
			skipGroupUpdate:        true, // test is not mocking group create/update
		},
		{
			// cluster does not have enough resources to host this pod
			filename:               "testdata/pod_no_annotation_cluster_label_and_large_resource_req.yaml",
			expectedTargetCluster:  "",
			expectedMatchingPolicy: "policy-without-assignment",
			skipGroupUpdate:        false,
		},
		{
			// should match neither policy nor cluster because object is not namespaced and doesn't have cluster annotation
			filename:               "testdata/namespace_no_cluster_annotation.yaml",
			expectedTargetCluster:  "",
			expectedMatchingPolicy: "",
			skipGroupUpdate:        false,
		},
		{
			// should match cluster despite not having namespace because of cluster annotation
			filename:               "testdata/namespace_with_cluster_annotation.yaml",
			expectedTargetCluster:  "cluster1",
			expectedMatchingPolicy: "",
			skipGroupUpdate:        false,
		},
		{
			filename:               "testdata/pod_with_cluster_labels.yaml",
			expectedTargetCluster:  "cluster1",
			expectedMatchingPolicy: "1",
			skipGroupUpdate:        true, // test is not mocking group create/update
		},
		{
			filename:               "testdata/pod_no_annotation_no_label.yaml",
			expectedTargetCluster:  "",
			expectedMatchingPolicy: "",
			skipGroupUpdate:        true,
		},
	}

	for _, c := range testCases {
		t.Run(c.filename, func(t *testing.T) {
			pod := &corev1.Pod{}
			pod.ResourceVersion = "1"
			elotlk8s.LoadResourceFromYaml(t, c.filename, pod)
			// Test is not mocking pod update to add ForceGroupByKey
			if pod.Labels == nil {
				pod.Labels = make(map[string]string)
			}
			pod.Labels[ForceGroupByKey] = "pod-" + pod.Namespace + "-" + pod.Name
			cluster := &clusterv1alpha1.Cluster{
				ObjectMeta: metav1.ObjectMeta{
					Name: "cluster-with-resources",
					Labels: map[string]string{
						clusterNameLabel:   "cluster-with-resources",
						k8sVersionLabel:    "v1.22.0",
						cloudProviderLabel: "kind",
					},
				},
				Spec: clusterv1alpha1.ClusterSpec{
					Name:              "cluster-with-resources",
					KubernetesVersion: "v1.22.0",
				},
				Status: clusterv1alpha1.ClusterStatus{
					Conditions: []clusterv1alpha1.ClusterCondition{
						{
							Type:   clusterv1alpha1.ClusterReady,
							Status: metav1.ConditionTrue,
							Reason: "ClusterReady",
						},
					},
					LastUpdateTime: metav1.Time{
						Time: time.Now(),
					},
					AvailableResources: map[string]corev1.ResourceList{
						"node-1": {
							corev1.ResourceCPU:    resource.MustParse("5000m"),
							corev1.ResourceMemory: resource.MustParse("10Gi"),
						},
					},
					NodeTaints: map[string][]corev1.Taint{},
				},
			}
			cluster1 := &clusterv1alpha1.Cluster{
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
				},
				Status: clusterv1alpha1.ClusterStatus{
					Conditions: []clusterv1alpha1.ClusterCondition{
						{
							Type:   clusterv1alpha1.ClusterReady,
							Status: metav1.ConditionTrue,
							Reason: "ClusterReady",
						},
					},
					AvailableResources: map[string]corev1.ResourceList{
						"node-1": {
							corev1.ResourceCPU:    resource.MustParse("2000m"), // 2 CPU cores
							corev1.ResourceMemory: resource.MustParse("10Gi"),  // 10 GB
						},
						"node-2": {
							corev1.ResourceCPU:    resource.MustParse("4000m"), // 4 CPU cores
							corev1.ResourceMemory: resource.MustParse("10Gi"),  // 10 GB
						},
						"node-3": {
							corev1.ResourceCPU:    resource.MustParse("1000m"), // 1 CPU core
							corev1.ResourceMemory: resource.MustParse("10Gi"),  // 10 GB
						},
					},
					LastUpdateTime: metav1.Time{
						Time: time.Now(),
					},
				},
			}
			scheduler.ScheduleReconciler.Client = runtimefake.NewClientBuilder().WithScheme(newTestScheme()).WithRuntimeObjects(cluster, cluster1).Build()
			scheduler.ScheduleReconciler.ClusterLister = newFakeClusterLister(scheduler.ScheduleReconciler.Client)
			upod, err := toUnstructured(pod)
			assert.Nil(t, err)
			policies, err := scheduler.listSchedulePolicies(upod)
			assert.NoError(t, err)
			targetCluster, matchingPolicy := scheduler.ScheduleReconciler.FindTargetCluster(upod, policies, c.skipGroupUpdate)
			var policyName = ""
			if matchingPolicy != nil {
				policyName = matchingPolicy.GetName()
			}
			assert.Equal(t, c.expectedTargetCluster, targetCluster)
			assert.Equal(t, c.expectedMatchingPolicy, policyName)
		})
	}
}

func TestWasTargetClusterInfoSet(t *testing.T) {
	unstrWithNoTargetClusterLabel := &unstructured.Unstructured{
		Object: map[string]interface{}{
			"metadata": map[string]interface{}{
				"labels": map[string]interface{}{},
			},
		},
	}

	unstrWithTargetClusterLabel1 := &unstructured.Unstructured{
		Object: map[string]interface{}{
			"metadata": map[string]interface{}{
				"labels": map[string]interface{}{
					TargetClusterLabelKey: "cluster1",
				},
			},
		},
	}

	unstrWithTargetClusterLabel2 := &unstructured.Unstructured{
		Object: map[string]interface{}{
			"metadata": map[string]interface{}{
				"labels": map[string]interface{}{
					TargetClusterLabelKey: "cluster2",
				},
			},
		},
	}

	var testCases = []struct {
		name     string
		oldUnstr *unstructured.Unstructured
		newUnstr *unstructured.Unstructured
		expected bool
	}{
		{
			name:     "target cluster set returns true",
			oldUnstr: unstrWithNoTargetClusterLabel,
			newUnstr: unstrWithTargetClusterLabel1,
			expected: true,
		},
		{
			name:     "target cluster changed returns true",
			oldUnstr: unstrWithTargetClusterLabel1,
			newUnstr: unstrWithTargetClusterLabel2,
			expected: true,
		},
		{
			name:     "target cluster not set returns false",
			oldUnstr: unstrWithNoTargetClusterLabel,
			newUnstr: unstrWithNoTargetClusterLabel,
			expected: false,
		},
		{
			name:     "target cluster not changed returns false",
			oldUnstr: unstrWithTargetClusterLabel1,
			newUnstr: unstrWithTargetClusterLabel1,
			expected: false,
		},
		{
			name: "target cluster empty in new and old",
			oldUnstr: &unstructured.Unstructured{
				Object: map[string]interface{}{
					"metadata": map[string]interface{}{
						"labels": map[string]interface{}{
							TargetClusterLabelKey: "",
						},
					},
				},
			},
			newUnstr: &unstructured.Unstructured{
				Object: map[string]interface{}{
					"metadata": map[string]interface{}{
						"labels": map[string]interface{}{
							TargetClusterLabelKey: "",
						},
					},
				},
			},
			expected: false,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			isAddedOrUpdated, _ := wasTargetClusterLabelUpdatedByScheduler(tc.oldUnstr, tc.newUnstr)
			assert.Equal(t, tc.expected, isAddedOrUpdated)
		})
	}
}

func TestCrdSpecChanged(t *testing.T) {
	newCrd := func(group string, versions []apiextensionsv1.CustomResourceDefinitionVersion, established bool) *apiextensionsv1.CustomResourceDefinition {
		crd := &apiextensionsv1.CustomResourceDefinition{
			ObjectMeta: metav1.ObjectMeta{Name: "test.example.com"},
			Spec: apiextensionsv1.CustomResourceDefinitionSpec{
				Group:    group,
				Versions: versions,
			},
		}
		if established {
			crd.Status.Conditions = []apiextensionsv1.CustomResourceDefinitionCondition{
				{Type: apiextensionsv1.Established, Status: apiextensionsv1.ConditionTrue},
			}
		}
		return crd
	}
	vers := []apiextensionsv1.CustomResourceDefinitionVersion{{Name: "v1", Served: true, Storage: true}}
	newVers := []apiextensionsv1.CustomResourceDefinitionVersion{
		{Name: "v1", Served: true, Storage: true},
		{Name: "v2", Served: true, Storage: false},
	}

	cases := []struct {
		name     string
		old      *apiextensionsv1.CustomResourceDefinition
		new      *apiextensionsv1.CustomResourceDefinition
		expected bool
	}{
		{
			name:     "group change",
			old:      newCrd("old.example.com", vers, true),
			new:      newCrd("new.example.com", vers, true),
			expected: true,
		},
		{
			name:     "version added",
			old:      newCrd("example.com", vers, true),
			new:      newCrd("example.com", newVers, true),
			expected: true,
		},
		{
			name:     "version removed",
			old:      newCrd("example.com", newVers, true),
			new:      newCrd("example.com", vers, true),
			expected: true,
		},
		{
			name:     "became established",
			old:      newCrd("example.com", vers, false),
			new:      newCrd("example.com", vers, true),
			expected: true,
		},
		{
			// Not established — hasMissingInformersForCRD not called.
			name:     "no change",
			old:      newCrd("example.com", vers, false),
			new:      newCrd("example.com", vers, false),
			expected: false,
		},
		{
			// Discovery lag: established CRD without informers triggers re-evaluation.
			name:     "established with missing informers",
			old:      newCrd("example.com", vers, true),
			new:      newCrd("example.com", vers, true),
			expected: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := newSchedulerWithFakeClient()
			s.informerFactory = dynamicinformer.NewFilteredDynamicSharedInformerFactory(s.DynamicClient, 0, metav1.NamespaceAll, nil)
			assert.Equal(t, tc.expected, s.crdSpecChanged(tc.old, tc.new))
		})
	}
}

// TestHandleCRDOnDelete_RemovesInformerRegardlessOfDiscovery guards against the
// informer leak where handleCRDOnDelete gated RemoveResource on a discovery check
// that can never see a GVR as "registered" once the owning CRD is already deleted
// (the apiserver's discovery document for it is gone by the time the DELETE event
// fires). Left ungated, this used to leave the reflector running forever, spamming
// "failed to list ... the server could not find the requested resource" errors.
func TestHandleCRDOnDelete_RemovesInformerRegardlessOfDiscovery(t *testing.T) {
	crd := &apiextensionsv1.CustomResourceDefinition{
		ObjectMeta: metav1.ObjectMeta{Name: "widgets.example.com"},
		Spec: apiextensionsv1.CustomResourceDefinitionSpec{
			Group:    "example.com",
			Versions: []apiextensionsv1.CustomResourceDefinitionVersion{{Name: "v1", Served: true, Storage: true}},
			Names:    apiextensionsv1.CustomResourceDefinitionNames{Plural: "widgets"},
		},
	}
	gvr := schema.GroupVersionResource{Group: "example.com", Version: "v1", Resource: "widgets"}

	s, _ := newSchedulerWithFakeClient()
	s.informerFactory = dynamicinformer.NewFilteredDynamicSharedInformerFactory(s.DynamicClient, 0, metav1.NamespaceAll, nil)

	// Simulate the informer having been started while the CRD still existed.
	_, _ = s.informerFactory.ForResource(gvr)
	require.True(t, s.informerFactory.HasResource(gvr))

	// s.DiscoverClient (from newSchedulerWithFakeClient) has no resources registered,
	// matching the real-world state right after the CRD is deleted.
	s.handleCRDOnDelete(crd)

	assert.False(t, s.informerFactory.HasResource(gvr), "informer for deleted CRD's GVR should be removed")
}

func TestVersionListsEqual(t *testing.T) {
	testCases := []struct {
		name     string
		a        []apiextensionsv1.CustomResourceDefinitionVersion
		b        []apiextensionsv1.CustomResourceDefinitionVersion
		expected bool
	}{
		{
			name:     "empty lists are equal",
			a:        []apiextensionsv1.CustomResourceDefinitionVersion{},
			b:        []apiextensionsv1.CustomResourceDefinitionVersion{},
			expected: true,
		},
		{
			name: "identical single version",
			a: []apiextensionsv1.CustomResourceDefinitionVersion{
				{Name: "v1", Served: true, Storage: true},
			},
			b: []apiextensionsv1.CustomResourceDefinitionVersion{
				{Name: "v1", Served: true, Storage: true},
			},
			expected: true,
		},
		{
			name: "identical multiple versions",
			a: []apiextensionsv1.CustomResourceDefinitionVersion{
				{Name: "v1", Served: true, Storage: true},
				{Name: "v1beta1", Served: true, Storage: false},
			},
			b: []apiextensionsv1.CustomResourceDefinitionVersion{
				{Name: "v1", Served: true, Storage: true},
				{Name: "v1beta1", Served: true, Storage: false},
			},
			expected: true,
		},
		{
			name: "different lengths",
			a: []apiextensionsv1.CustomResourceDefinitionVersion{
				{Name: "v1", Served: true, Storage: true},
			},
			b: []apiextensionsv1.CustomResourceDefinitionVersion{
				{Name: "v1", Served: true, Storage: true},
				{Name: "v1beta1", Served: true, Storage: false},
			},
			expected: false,
		},
		{
			name: "different version names",
			a: []apiextensionsv1.CustomResourceDefinitionVersion{
				{Name: "v1", Served: true, Storage: true},
			},
			b: []apiextensionsv1.CustomResourceDefinitionVersion{
				{Name: "v2", Served: true, Storage: true},
			},
			expected: false,
		},
		{
			name: "different served field",
			a: []apiextensionsv1.CustomResourceDefinitionVersion{
				{Name: "v1", Served: true, Storage: true},
			},
			b: []apiextensionsv1.CustomResourceDefinitionVersion{
				{Name: "v1", Served: false, Storage: true},
			},
			expected: false,
		},
		{
			name: "different storage field",
			a: []apiextensionsv1.CustomResourceDefinitionVersion{
				{Name: "v1", Served: true, Storage: true},
			},
			b: []apiextensionsv1.CustomResourceDefinitionVersion{
				{Name: "v1", Served: true, Storage: false},
			},
			expected: false,
		},
		{
			name: "version added",
			a: []apiextensionsv1.CustomResourceDefinitionVersion{
				{Name: "v1", Served: true, Storage: true},
			},
			b: []apiextensionsv1.CustomResourceDefinitionVersion{
				{Name: "v1", Served: true, Storage: true},
				{Name: "v2", Served: true, Storage: false},
			},
			expected: false,
		},
		{
			name: "version removed",
			a: []apiextensionsv1.CustomResourceDefinitionVersion{
				{Name: "v1", Served: true, Storage: true},
				{Name: "v1beta1", Served: true, Storage: false},
			},
			b: []apiextensionsv1.CustomResourceDefinitionVersion{
				{Name: "v1", Served: true, Storage: true},
			},
			expected: false,
		},
		{
			name:     "both nil",
			a:        nil,
			b:        nil,
			expected: true,
		},
		{
			name:     "one nil one empty",
			a:        nil,
			b:        []apiextensionsv1.CustomResourceDefinitionVersion{},
			expected: true,
		},
		{
			name: "schema changes are ignored",
			a: []apiextensionsv1.CustomResourceDefinitionVersion{
				{
					Name:    "v1",
					Served:  true,
					Storage: true,
					Schema: &apiextensionsv1.CustomResourceValidation{
						OpenAPIV3Schema: &apiextensionsv1.JSONSchemaProps{
							Type: "object",
						},
					},
				},
			},
			b: []apiextensionsv1.CustomResourceDefinitionVersion{
				{
					Name:    "v1",
					Served:  true,
					Storage: true,
					Schema: &apiextensionsv1.CustomResourceValidation{
						OpenAPIV3Schema: &apiextensionsv1.JSONSchemaProps{
							Type: "string",
						},
					},
				},
			},
			expected: true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.expected, versionListsEqual(tc.a, tc.b))
		})
	}
}

func TestSchedulingExclusions_ShouldExclude(t *testing.T) {
	testCases := []struct {
		name           string
		exclusions     *scheduler.SchedulingExclusions
		namespace      string
		kind           string
		resourceName   string
		resourceLabels map[string]string
		expect         bool
		expectReason   string
	}{
		{
			name:         "no exclusions",
			exclusions:   &scheduler.SchedulingExclusions{},
			namespace:    "default",
			kind:         "Pod",
			resourceName: "test-pod",
			expect:       false,
		},
		{
			name: "namespace exact match",
			exclusions: &scheduler.SchedulingExclusions{
				Namespaces: []string{"kube-system"},
			},
			namespace:    "kube-system",
			kind:         "Pod",
			resourceName: "test-pod",
			expect:       true,
			expectReason: "namespace matches pattern \"kube-system\"",
		},
		{
			name: "namespace pattern match",
			exclusions: &scheduler.SchedulingExclusions{
				Namespaces: []string{"kube-*"},
			},
			namespace:    "kube-public",
			kind:         "Pod",
			resourceName: "test-pod",
			expect:       true,
			expectReason: "namespace matches pattern \"kube-*\"",
		},
		{
			name: "namespace no match",
			exclusions: &scheduler.SchedulingExclusions{
				Namespaces: []string{"kube-*"},
			},
			namespace:    "default",
			kind:         "Pod",
			resourceName: "test-pod",
			expect:       false,
		},
		{
			name: "cluster-scoped resource match",
			exclusions: &scheduler.SchedulingExclusions{
				ClusterScope: []string{"Node/worker-*"},
			},
			namespace:    "",
			kind:         "Node",
			resourceName: "worker-1",
			expect:       true,
			expectReason: "cluster resource matches pattern \"Node/worker-*\"",
		},
		{
			name: "cluster-scoped resource no match",
			exclusions: &scheduler.SchedulingExclusions{
				ClusterScope: []string{"Node/worker-*"},
			},
			namespace:    "",
			kind:         "Node",
			resourceName: "master-1",
			expect:       false,
		},
		{
			name: "cluster-scoped with namespace should not match",
			exclusions: &scheduler.SchedulingExclusions{
				ClusterScope: []string{"Node/*"},
			},
			namespace:    "default", // Has namespace, so not cluster-scoped
			kind:         "Node",
			resourceName: "test-node",
			expect:       false,
		},
		{
			name: "label selector match",
			exclusions: &scheduler.SchedulingExclusions{
				Labels: []string{"app=nginx"},
			},
			namespace:    "default",
			kind:         "Pod",
			resourceName: "test-pod",
			resourceLabels: map[string]string{
				"app": "nginx",
			},
			expect:       true,
			expectReason: "labels match selector \"app=nginx\"",
		},
		{
			name: "label selector no match",
			exclusions: &scheduler.SchedulingExclusions{
				Labels: []string{"app=nginx"},
			},
			namespace:    "default",
			kind:         "Pod",
			resourceName: "test-pod",
			resourceLabels: map[string]string{
				"app": "apache",
			},
			expect: false,
		},
		{
			name: "multiple label selectors",
			exclusions: &scheduler.SchedulingExclusions{
				Labels: []string{"app=nginx", "env=prod"},
			},
			namespace:    "default",
			kind:         "Pod",
			resourceName: "test-pod",
			resourceLabels: map[string]string{
				"env": "prod",
			},
			expect:       true,
			expectReason: "labels match selector \"env=prod\"",
		},
		{
			name: "invalid label selector should be skipped",
			exclusions: &scheduler.SchedulingExclusions{
				Labels: []string{"invalid=selector=", "app=nginx"},
			},
			namespace:    "default",
			kind:         "Pod",
			resourceName: "test-pod",
			resourceLabels: map[string]string{
				"app": "nginx",
			},
			expect:       true,
			expectReason: "labels match selector \"app=nginx\"",
		},
		{
			name: "empty resource labels should not trigger label matching",
			exclusions: &scheduler.SchedulingExclusions{
				Labels: []string{"app=nginx"},
			},
			namespace:      "default",
			kind:           "Pod",
			resourceName:   "test-pod",
			resourceLabels: map[string]string{},
			expect:         false,
		},
		{
			name: "nil resource labels should not trigger label matching",
			exclusions: &scheduler.SchedulingExclusions{
				Labels: []string{"app=nginx"},
			},
			namespace:      "default",
			kind:           "Pod",
			resourceName:   "test-pod",
			resourceLabels: nil,
			expect:         false,
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			shouldExclude, reason := testCase.exclusions.ShouldExclude(
				"elotl",
				testCase.namespace,
				testCase.kind,
				testCase.resourceName,
				testCase.resourceLabels,
			)

			assert.Equal(t, testCase.expect, shouldExclude)
			if testCase.expect {
				assert.Equal(t, testCase.expectReason, reason)
			} else {
				assert.Empty(t, reason)
			}
		})
	}
}

func TestGroupingEnabledTransition(t *testing.T) {
	policyWithGroupBy := func() *policy.SchedulePolicy {
		return &policy.SchedulePolicy{
			Spec: policy.SchedulePolicySpec{
				GroupBy: &policy.GroupBy{LabelKey: ForceGroupByKey},
			},
		}
	}
	policyWithoutGroupBy := func() *policy.SchedulePolicy {
		return &policy.SchedulePolicy{}
	}

	testCases := []struct {
		name      string
		oldPolicy *policy.SchedulePolicy
		newPolicy *policy.SchedulePolicy
		expect    bool
	}{
		{
			name:      "grouping enabled",
			oldPolicy: policyWithoutGroupBy(),
			newPolicy: policyWithGroupBy(),
			expect:    true,
		},
		{
			name:      "grouping unchanged (unset)",
			oldPolicy: policyWithoutGroupBy(),
			newPolicy: policyWithoutGroupBy(),
			expect:    false,
		},
		{
			name:      "grouping unchanged (set)",
			oldPolicy: policyWithGroupBy(),
			newPolicy: policyWithGroupBy(),
			expect:    false,
		},
		{
			name:      "grouping disabled",
			oldPolicy: policyWithGroupBy(),
			newPolicy: policyWithoutGroupBy(),
			expect:    false,
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			assert.Equal(t, testCase.expect,
				groupingEnabledTransition(testCase.oldPolicy, testCase.newPolicy))
		})
	}
}

// newSpreadTestScheduler returns a scheduler with two workload clusters, cluster-1 and cluster-2.
func newSpreadTestScheduler(t *testing.T) (*Scheduler, client.Client) {
	t.Helper()
	s, k8sClient := newSchedulerWithFakeClient(defaultNamespace)
	for _, name := range []string{"cluster-1", "cluster-2"} {
		require.NoError(t, k8sClient.Create(context.Background(), &clusterv1alpha1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: name}}))
	}
	return s, k8sClient
}

// newSpreadDeployment returns a Deployment with the given replicas and spread annotation.
func newSpreadDeployment(replicas int64, spreadOnto string) *unstructured.Unstructured {
	u := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "apps/v1",
		"kind":       DeploymentKind,
		"spec":       map[string]interface{}{"replicas": replicas},
	}}
	u.SetNamespace("default")
	u.SetName("web")
	u.SetAnnotations(map[string]string{SpreadAcrossAnnotation: spreadOnto})
	return u
}

// getSchedule returns the schedule of the "web" Deployment for the given cluster.
func getSchedule(t *testing.T, k8sClient client.Client, cluster string) *corev1.ConfigMap {
	t.Helper()
	schedule := &corev1.ConfigMap{}
	key := types.NamespacedName{Namespace: clusterNamespace(cluster), Name: scheduleName(DeploymentKind, "default", "web")}
	require.NoError(t, k8sClient.Get(context.Background(), key, schedule))
	return schedule
}

// scheduledReplicas returns the replicas of the Deployment in the given cluster's schedule.
func scheduledReplicas(t *testing.T, k8sClient client.Client, cluster string) int64 {
	t.Helper()
	manifest, err := b64.StdEncoding.DecodeString(getSchedule(t, k8sClient, cluster).Data["manifest"])
	require.NoError(t, err)
	deployment := &unstructured.Unstructured{}
	require.NoError(t, deployment.UnmarshalJSON(manifest))
	replicas, _, _ := unstructured.NestedInt64(deployment.Object, "spec", "replicas")
	return replicas
}

// spreadOntoClusters writes a schedule for each cluster in the spread annotation. In Divide
// mode, each schedule holds that cluster's share of the replicas.
func TestSpreadOntoClusters(t *testing.T) {
	s, k8sClient := newSpreadTestScheduler(t)

	s.spreadOntoClusters(newSpreadDeployment(3, "cluster-1=2,cluster-2=1::Divide"), "cluster-1=2,cluster-2=1::Divide", false, nil)

	assert.Equal(t, int64(2), scheduledReplicas(t, k8sClient, "cluster-1"))
	assert.Equal(t, int64(1), scheduledReplicas(t, k8sClient, "cluster-2"))
}

// When a cluster is removed from an object's spread annotation, handleSpreadDeletionIfNeeded
// deletes the object's schedule for that cluster and keeps the others. A schedule has a
// finalizer that the agent removes, so here a deleted schedule only gets a deletion timestamp.
func TestHandleSpreadDeletionIfNeeded(t *testing.T) {
	s, k8sClient := newSpreadTestScheduler(t)
	oldDeployment := newSpreadDeployment(2, "cluster-1=1,cluster-2=1::Divide")
	s.spreadOntoClusters(oldDeployment, "cluster-1=1,cluster-2=1::Divide", false, nil)
	newDeployment := newSpreadDeployment(2, "cluster-1=2::Divide")

	s.handleSpreadDeletionIfNeeded(oldDeployment, newDeployment)

	assert.Nil(t, getSchedule(t, k8sClient, "cluster-1").DeletionTimestamp)
	assert.NotNil(t, getSchedule(t, k8sClient, "cluster-2").DeletionTimestamp)
}

// crdWithTypeMeta adds the kind and apiVersion that informers strip from CRDs, without
// changing the original.
func TestCrdWithTypeMeta(t *testing.T) {
	crd := &apiextensionsv1.CustomResourceDefinition{ObjectMeta: metav1.ObjectMeta{Name: "widgets.example.com"}}

	got := crdWithTypeMeta(crd)

	assert.Equal(t, "CustomResourceDefinition", got.Kind)
	assert.Equal(t, "apiextensions.k8s.io/v1", got.APIVersion)
	assert.Equal(t, "widgets.example.com", got.Name)
	assert.Empty(t, crd.Kind)
}
