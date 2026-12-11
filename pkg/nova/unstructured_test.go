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

	appsv1 "k8s.io/api/apps/v1"

	elotlk8s "github.com/elotl-nova/elotl-nova/pkg/kubernetes"
	"github.com/elotl-nova/elotl-nova/pkg/nova/dynamicinformer"
	"github.com/stretchr/testify/assert"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestToUnstructured(t *testing.T) {
	testCases := []struct {
		name string
		pod  *corev1.Pod
		err  error
	}{
		{"good pod", &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "nginx"}}, nil},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			unstr, err := toUnstructured(testCase.pod)
			assert.Equal(t, testCase.err, err)
			assert.Equal(t, testCase.pod.GetName(), unstr.GetName())
		})
	}
}

func TestAddLabel(t *testing.T) {
	labelKey := "test_key"
	labelValue := "test_value"
	testCases := []struct {
		name string
		pod  *corev1.Pod
		err  error
	}{
		{"pod_with_no_label", &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "nginx"}}, nil},
		{"pod_with_label", &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{labelKey: labelValue}}}, nil},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			unstr, err := toUnstructured(testCase.pod)
			assert.Nil(t, err)
			addLabel(unstr, labelKey, labelValue)
			assert.Equal(t, labelValue, unstr.GetLabels()[labelKey])
		})
	}
}

func TestStripUnnecessaryField(t *testing.T) {
	// TODO:
	// (Pawel): I'm pretty sure this test is useless, as go fake client does not perform validation

	testCases := []struct {
		name           string
		objectListFile string
	}{
		{"configmaps", "testdata/configmaps_list.yaml"},
		{"namespaces", "testdata/namespaces_list.yaml"},
		{"nodes", "testdata/nodes_list.yaml"},
		{"pods", "testdata/pods_list.yaml"},
		{"secrets", "testdata/secrets_list.yaml"},
		{"serviceaccounts", "testdata/serviceaccounts_list.yaml"},
		{"services", "testdata/services_list.yaml"},
		{"jobs", "testdata/jobs_list.yaml"},
		{"daemonsets", "testdata/daemonsets_list.yaml"},
		{"deployments", "testdata/deployments_list.yaml"},
		{"replicasets", "testdata/replicasets_list.yaml"},
		{"statefulsets", "testdata/statefulsets_list.yaml"},
		{"ingressclasses", "testdata/ingressclasses_list.yaml"},
		{"ingresses", "testdata/ingresses_list.yaml"},
		{"networkpolicies", "testdata/networkpolicies_list.yaml"},
		{"clusterrolebindings", "testdata/clusterrolebindings_list.yaml"},
		{"clusterroles", "testdata/clusterroles_list.yaml"},
		{"rolebindings", "testdata/rolebindings_list.yaml"},
		{"roles", "testdata/roles_list.yaml"},
		{"priorityclasses", "testdata/priorityclasses_list.yaml"},
	}

	fakeClient := fake.NewClientBuilder().Build()

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			objList := unstructured.UnstructuredList{}

			elotlk8s.LoadResourceFromYaml(t, testCase.objectListFile, &objList)
			for _, obj := range objList.Items {
				workload := &obj
				stripUnnecessaryField(workload)
				err := fakeClient.Create(context.TODO(), workload)
				assert.Nil(t, err, "creation should succeed")
			}
		})
	}
}

func TestHasStatusChanged(t *testing.T) {
	testCases := []struct {
		name     string
		object1  runtime.Object
		object2  runtime.Object
		expected bool
	}{
		{
			name: "not changed",
			object1: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "nginx"},
				Status:     corev1.PodStatus{Phase: corev1.PodPending},
			},
			object2: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "nginx"},
				Status:     corev1.PodStatus{Phase: corev1.PodPending},
			},
			expected: false,
		},
		{
			name: "changed",
			object1: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "nginx"},
				Status:     corev1.PodStatus{Phase: corev1.PodPending},
			},
			object2: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "nginx"},
				Status:     corev1.PodStatus{Phase: corev1.PodRunning},
			},
			expected: true,
		},
		{
			name: "from empty to empty",
			object1: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "nginx"},
			},
			object2: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "nginx"},
			},
			expected: false,
		},
		{
			name: "from empty to running",
			object1: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "nginx"},
			},
			object2: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "nginx"},
				Status:     corev1.PodStatus{Phase: corev1.PodRunning},
			},
			expected: true,
		},

		{
			name: "two different objects",
			object1: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "nginx"},
				Status:     corev1.PodStatus{Phase: corev1.PodPending},
			},
			object2: &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "nginx"},
			},
			expected: true,
		},
		{
			name: "only conditions changed",
			object1: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "nginx"},
				Status:     corev1.PodStatus{Phase: corev1.PodPending},
			},
			object2: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "nginx"},
				Status: corev1.PodStatus{
					Phase: corev1.PodPending,
					Conditions: []corev1.PodCondition{
						{
							Type:   corev1.PodScheduled,
							Status: corev1.ConditionFalse,
							Reason: corev1.PodReasonUnschedulable,
						},
					},
				},
			},
			expected: true,
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			oldObj, _ := toUnstructured(testCase.object1)
			newObj, _ := toUnstructured(testCase.object2)
			assert.Equal(t, testCase.expected, hasStatusChanged(oldObj, newObj))
			assert.Equal(t, testCase.expected, hasStatusChanged(newObj, oldObj))
		})
	}
}

func TestMergeStatus(t *testing.T) {
	testCases := []struct {
		name    string
		object1 runtime.Object
		object2 runtime.Object
	}{
		{"not changed",
			&corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "nginx"},
				Status:     corev1.PodStatus{Phase: corev1.PodPending},
			},
			&corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "nginx"},
				Status:     corev1.PodStatus{Phase: corev1.PodPending},
			},
		},
		{"changed",
			&corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "nginx"},
				Status:     corev1.PodStatus{Phase: corev1.PodPending},
			},
			&corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "nginx"},
				Status:     corev1.PodStatus{Phase: corev1.PodRunning},
			},
		},

		{"not valid object",
			&corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "nginx"},
				Status:     corev1.PodStatus{Phase: corev1.PodPending},
			},
			&corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "nginx"},
			},
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			fromObj, _ := toUnstructured(testCase.object1)
			toObj, _ := toUnstructured(testCase.object2)
			copyStatus(fromObj, toObj)
			assert.False(t, hasStatusChanged(fromObj, toObj))

		})
	}

	t.Run("replicaset generation mismatch", func(t *testing.T) {
		fromObject := &appsv1.ReplicaSet{
			ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "nginx", Generation: 5},
			Status:     appsv1.ReplicaSetStatus{ObservedGeneration: 5},
		}
		toObject := &appsv1.ReplicaSet{
			ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "nginx", Generation: 6},
			Status:     appsv1.ReplicaSetStatus{ObservedGeneration: 5},
		}
		fromObj, _ := toUnstructured(fromObject)
		toObj, _ := toUnstructured(toObject)
		copyStatus(fromObj, toObj)
		got, _, _ := unstructured.NestedInt64(toObj.Object, "status", "observedGeneration")
		assert.Equal(t, int64(6), got)
	})

	// A terminal CP Job status (Complete=True or Failed=True) is immutable:
	// a re-created workload cluster Job must not overwrite it.
	for _, condType := range []string{"Complete", "Failed"} {
		t.Run("terminal job status not overwritten: "+condType, func(t *testing.T) {
			toObj := &unstructured.Unstructured{Object: map[string]interface{}{
				"apiVersion": "batch/v1",
				"kind":       "Job",
				"metadata":   map[string]interface{}{"namespace": "default", "name": "job"},
				"status": map[string]interface{}{
					"succeeded": int64(1),
					"conditions": []interface{}{
						map[string]interface{}{"type": condType, "status": "True"},
					},
				},
			}}
			fromObj := &unstructured.Unstructured{Object: map[string]interface{}{
				"apiVersion": "batch/v1",
				"kind":       "Job",
				"metadata":   map[string]interface{}{"namespace": "default", "name": "job"},
				"status": map[string]interface{}{
					"active":    int64(1),
					"succeeded": int64(0),
				},
			}}
			copyStatus(fromObj, toObj)
			succeeded, _, _ := unstructured.NestedInt64(toObj.Object, "status", "succeeded")
			assert.Equal(t, int64(1), succeeded, "terminal Job status must be preserved")
			conditions, _, _ := unstructured.NestedSlice(toObj.Object, "status", "conditions")
			assert.Len(t, conditions, 1, "terminal condition must be preserved")
		})
	}
}

func TestIsObjectNamespaced(t *testing.T) {
	testCases := []struct {
		name     string
		filepath string
		expected bool
	}{
		{
			"pod_is_namespaced",
			"testdata/pod_with_cluster_labels.yaml",
			true,
		},
		{
			"mutating_webhook_is_not_namespaced",
			"testdata/webhook.yaml",
			false,
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			obj := &unstructured.Unstructured{}
			elotlk8s.LoadResourceFromYaml(t, testCase.filepath, obj)
			result := isObjectNamespaced(obj)
			assert.Equal(t, testCase.expected, result)
		})
	}
}

func TestParseResourceList(t *testing.T) {
	tests := []struct {
		name string
		raw  map[string]interface{}
		want corev1.ResourceList
	}{
		{
			name: "cpu and memory",
			raw:  map[string]interface{}{"cpu": "2", "memory": "4Gi"},
			want: corev1.ResourceList{
				corev1.ResourceCPU:    resource.MustParse("2"),
				corev1.ResourceMemory: resource.MustParse("4Gi"),
			},
		},
		{
			name: "extended resource nvidia gpu",
			raw:  map[string]interface{}{"cpu": "4", "memory": "16Gi", "nvidia.com/gpu": "1"},
			want: corev1.ResourceList{
				corev1.ResourceCPU:                    resource.MustParse("4"),
				corev1.ResourceMemory:                 resource.MustParse("16Gi"),
				corev1.ResourceName("nvidia.com/gpu"): resource.MustParse("1"),
			},
		},
		{
			name: "invalid quantity ignored",
			raw:  map[string]interface{}{"cpu": "not-valid", "memory": "1Gi"},
			want: corev1.ResourceList{
				corev1.ResourceMemory: resource.MustParse("1Gi"),
			},
		},
		{
			name: "empty map",
			raw:  map[string]interface{}{},
			want: corev1.ResourceList{},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := parseResourceList(tt.raw)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestParseUnstructuredTolerations(t *testing.T) {
	sec := int64(300)
	tests := []struct {
		name string
		raw  []interface{}
		want []corev1.Toleration
	}{
		{
			name: "full toleration",
			raw: []interface{}{
				map[string]interface{}{
					"key":               "nvidia.com/gpu",
					"operator":          "Equal",
					"value":             "present",
					"effect":            "NoSchedule",
					"tolerationSeconds": int64(300),
				},
			},
			want: []corev1.Toleration{{
				Key:               "nvidia.com/gpu",
				Operator:          corev1.TolerationOpEqual,
				Value:             "present",
				Effect:            corev1.TaintEffectNoSchedule,
				TolerationSeconds: &sec,
			}},
		},
		{
			name: "Exists operator no value no effect",
			raw: []interface{}{
				map[string]interface{}{
					"key":      "node-role",
					"operator": "Exists",
				},
			},
			want: []corev1.Toleration{{
				Key:      "node-role",
				Operator: corev1.TolerationOpExists,
			}},
		},
		{
			name: "multiple tolerations",
			raw: []interface{}{
				map[string]interface{}{"key": "a", "operator": "Exists"},
				map[string]interface{}{"key": "b", "operator": "Equal", "value": "v", "effect": "NoExecute"},
			},
			want: []corev1.Toleration{
				{Key: "a", Operator: corev1.TolerationOpExists},
				{Key: "b", Operator: corev1.TolerationOpEqual, Value: "v", Effect: corev1.TaintEffectNoExecute},
			},
		},
		{
			name: "malformed entry skipped",
			raw:  []interface{}{"not-a-map", map[string]interface{}{"key": "valid", "operator": "Exists"}},
			want: []corev1.Toleration{{Key: "valid", Operator: corev1.TolerationOpExists}},
		},
		{
			name: "empty slice",
			raw:  []interface{}{},
			want: []corev1.Toleration{},
		},
		{
			name: "nil slice",
			raw:  nil,
			want: []corev1.Toleration{},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := parseUnstructuredTolerations(tt.raw)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestParseUnstructuredNodeAffinity(t *testing.T) {
	obj := map[string]interface{}{
		"spec": map[string]interface{}{
			"affinity": map[string]interface{}{
				"nodeAffinity": map[string]interface{}{
					"requiredDuringSchedulingIgnoredDuringExecution": map[string]interface{}{
						"nodeSelectorTerms": []interface{}{
							map[string]interface{}{
								"matchExpressions": []interface{}{
									map[string]interface{}{
										"key":      "zone",
										"operator": "In",
										"values":   []interface{}{"a"},
									},
								},
							},
						},
					},
				},
			},
		},
	}
	want := &corev1.Affinity{NodeAffinity: &corev1.NodeAffinity{
		RequiredDuringSchedulingIgnoredDuringExecution: &corev1.NodeSelector{
			NodeSelectorTerms: []corev1.NodeSelectorTerm{{
				MatchExpressions: []corev1.NodeSelectorRequirement{
					{Key: "zone", Operator: corev1.NodeSelectorOpIn, Values: []string{"a"}},
				},
			}},
		},
	}}
	assert.Equal(t, want, parseUnstructuredNodeAffinity(obj, "spec", "affinity", "nodeAffinity"))

	assert.Nil(t, parseUnstructuredNodeAffinity(map[string]interface{}{}, "spec", "affinity", "nodeAffinity"))

	malformed := map[string]interface{}{"spec": map[string]interface{}{"affinity": map[string]interface{}{
		"nodeAffinity": map[string]interface{}{"requiredDuringSchedulingIgnoredDuringExecution": "bogus"},
	}}}
	assert.Nil(t, parseUnstructuredNodeAffinity(malformed, "spec", "affinity", "nodeAffinity"))

	u := &unstructured.Unstructured{Object: obj}
	u.SetName("nim")
	u.SetNamespace("default")
	podReqs, _ := GetPodRequestsFromObject(context.Background(), u,
		schema.GroupVersionKind{Kind: NIMServiceKind}, "", false)
	if assert.Len(t, podReqs, 1) {
		assert.Equal(t, want, podReqs[0].PodSpec.Affinity)
	}
}

func TestNestedNoCopy(t *testing.T) {
	obj := map[string]interface{}{
		"spec": map[string]interface{}{
			"resources":   map[string]interface{}{"cpu": "1"},
			"tolerations": []interface{}{map[string]interface{}{"key": "gpu"}},
		},
	}
	for _, fields := range [][]string{{"spec", "resources"}, {"spec", "missing"}, {"spec", "tolerations"}} {
		wantMap, wantFound, wantErr := unstructured.NestedMap(obj, fields...)
		gotMap, gotFound, gotErr := nestedMapNoCopy(obj, fields...)
		assert.Equal(t, wantMap, gotMap, fields)
		assert.Equal(t, wantErr != nil, gotErr != nil, fields)
		assert.Equal(t, wantFound && wantErr == nil, gotFound, fields)

		wantSlice, wantFound, wantErr := unstructured.NestedSlice(obj, fields...)
		gotSlice, gotFound, gotErr := nestedSliceNoCopy(obj, fields...)
		assert.Equal(t, wantSlice, gotSlice, fields)
		assert.Equal(t, wantErr != nil, gotErr != nil, fields)
		assert.Equal(t, wantFound && wantErr == nil, gotFound, fields)
	}

	// The result aliases obj rather than copying it.
	m, _, _ := nestedMapNoCopy(obj, "spec", "resources")
	m["cpu"] = "2"
	cpu, _, _ := unstructured.NestedString(obj, "spec", "resources", "cpu")
	assert.Equal(t, "2", cpu)
}

// TestGetPodRequestsFromObject_SlimmedDeploymentKeepsAffinity guards the path native workloads take:
// the dynamic informer caches a slimmed spec, and the scheduler builds pod requests from it, so any
// affinity the scheduler reads must survive the slimming.
func TestGetPodRequestsFromObject_SlimmedDeploymentKeepsAffinity(t *testing.T) {
	dep := &appsv1.Deployment{
		TypeMeta:   metav1.TypeMeta{APIVersion: "apps/v1", Kind: DeploymentKind},
		ObjectMeta: metav1.ObjectMeta{Name: "imex", Namespace: "default"},
		Spec: appsv1.DeploymentSpec{
			Replicas: ptr.To(int32(2)),
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": "imex"}},
				Spec: corev1.PodSpec{
					Affinity: &corev1.Affinity{
						NodeAffinity: &corev1.NodeAffinity{
							RequiredDuringSchedulingIgnoredDuringExecution: &corev1.NodeSelector{
								NodeSelectorTerms: []corev1.NodeSelectorTerm{{
									MatchExpressions: []corev1.NodeSelectorRequirement{
										{Key: "zone", Operator: corev1.NodeSelectorOpIn, Values: []string{"a"}},
									},
								}},
							},
						},
						PodAffinity: &corev1.PodAffinity{
							RequiredDuringSchedulingIgnoredDuringExecution: []corev1.PodAffinityTerm{{
								LabelSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "imex"}},
								TopologyKey:   GPUCliqueTopologyKey,
							}},
						},
						PodAntiAffinity: &corev1.PodAntiAffinity{
							RequiredDuringSchedulingIgnoredDuringExecution: []corev1.PodAffinityTerm{{
								TopologyKey: "kubernetes.io/hostname",
							}},
						},
					},
					Containers: []corev1.Container{{Name: "c", Image: "busybox"}},
				},
			},
		},
	}
	obj, err := runtime.DefaultUnstructuredConverter.ToUnstructured(dep)
	assert.NoError(t, err)
	slimmed, err := dynamicinformer.StripCacheFields(&unstructured.Unstructured{Object: obj})
	assert.NoError(t, err)

	podReqs, _ := GetPodRequestsFromObject(context.Background(), slimmed.(*unstructured.Unstructured),
		appsv1.SchemeGroupVersion.WithKind(DeploymentKind), "", false)
	if !assert.Len(t, podReqs, 1) {
		return
	}
	affinity := podReqs[0].PodSpec.Affinity
	if !assert.NotNil(t, affinity) {
		return
	}
	assert.Equal(t, dep.Spec.Template.Spec.Affinity.NodeAffinity, affinity.NodeAffinity)
	assert.Equal(t, dep.Spec.Template.Spec.Affinity.PodAffinity, affinity.PodAffinity)
	assert.Equal(t, dep.Spec.Template.Spec.Affinity.PodAntiAffinity, affinity.PodAntiAffinity)
	assert.Equal(t, dep.Spec.Template.Labels, podReqs[0].Labels)
	assert.True(t, podRequestRequiresGPUClique(podReqs[0]))
}

func TestJobIsTerminal(t *testing.T) {
	cases := []struct {
		manifestPath string
		terminal     bool
	}{
		{manifestPath: "testdata/job_status_running.yaml", terminal: false},
		{manifestPath: "testdata/job_status_complete.yaml", terminal: true},
		{manifestPath: "testdata/job_status_failed.yaml", terminal: true},
	}
	for _, tc := range cases {
		t.Run(tc.manifestPath, func(t *testing.T) {
			obj := &unstructured.Unstructured{}
			elotlk8s.LoadResourceFromYaml(t, tc.manifestPath, obj)
			assert.Equal(t, tc.terminal, jobIsTerminal(obj))
		})
	}
}
