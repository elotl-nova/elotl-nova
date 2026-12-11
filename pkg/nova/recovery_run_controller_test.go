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

	"encoding/json"

	"github.com/elotl-nova/elotl-nova/pkg/apis/recovery/v1alpha1"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	"sigs.k8s.io/controller-runtime/pkg/client"
	runtimefake "sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRenderRecoveryTemplate(t *testing.T) {
	tests := []struct {
		name           string
		tmplString     string
		values         v1alpha1.RecoveryRunValues
		labels         map[string]string
		expectedOutput string
	}{
		{
			name:           "Template returned filled with passed values and labels",
			tmplString:     `This is a {{ .Values.Test }} template with a {{ .Labels.Test }} label`,
			values:         v1alpha1.RecoveryRunValues(map[string]string{"Test": "test"}),
			labels:         map[string]string{"Test": "test"},
			expectedOutput: "This is a test template with a test label",
		},
		{
			name:           "Plain string returned unchanged",
			tmplString:     "false",
			values:         v1alpha1.RecoveryRunValues(map[string]string{}),
			labels:         map[string]string{},
			expectedOutput: "false",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			output, err := renderRecoveryTemplate(test.tmplString, &test.values, test.labels)
			assert.NoError(t, err)
			assert.Equal(t, test.expectedOutput, output)
		})
	}
}

func TestExtractValueFromJSON(t *testing.T) {
	unstruct := createUnstructured()
	tests := []struct {
		name     string
		unstruct *unstructured.Unstructured
		path     string
		expected interface{}
	}{
		{
			name:     "Just using dots",
			unstruct: unstruct,
			path:     "spec.clusterIP",
			expected: "10.96.123.54",
		},
		{
			name:     "Choose element from list",
			unstruct: unstruct,
			path:     "status.loadBalancer.ingress[0].hostname",
			expected: "xyz.eu-west-2.elb.amazonaws.com",
		},
		{
			name:     "Choose element from dict",
			unstruct: unstruct,
			path:     "metadata.labels['nova.elotl.co/target-cluster']",
			expected: "cluster-2",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			result, err := extractValueFromJSON(tc.unstruct, tc.path)
			assert.NoError(t, err)
			assert.Equal(t, tc.expected, result)
		})
	}
}

func createUnstructured() *unstructured.Unstructured {
	jsonData := `{
		"apiVersion": "v1",
		"kind": "Service",
		"metadata": {
			"annotations": {
				"kubectl.kubernetes.io/last-applied-configuration": "{\"apiVersion\":\"v1\",\"kind\":\"Service\",\"metadata\":{\"annotations\":{},\"labels\":{\"psql-cluster\":\"cluster-2\"},\"name\":\"ferretdb-service-2\",\"namespace\":\"default\"},\"spec\":{\"ports\":[{\"name\":\"mongo\",\"port\":27017,\"protocol\":\"TCP\",\"targetPort\":27017}],\"selector\":{\"app\":\"ferretdb\"},\"type\":\"LoadBalancer\"}}"
			},
			"creationTimestamp": "2023-12-14T11:14:19Z",
			"labels": {
				"nova.elotl.co/target-cluster": "cluster-2",
				"psql-cluster": "cluster-2"
			},
			"name": "ferretdb-service-2",
			"namespace": "default",
			"resourceVersion": "68197",
			"uid": "e78a4705-6a0e-4a4d-af59-1590c364e549"
		},
		"spec": {
			"allocateLoadBalancerNodePorts": true,
			"clusterIP": "10.96.123.54",
			"clusterIPs": ["10.96.123.54"],
			"externalTrafficPolicy": "Cluster",
			"internalTrafficPolicy": "Cluster",
			"ipFamilies": ["IPv4"],
			"ipFamilyPolicy": "SingleStack",
			"ports": [
				{
					"name": "mongo",
					"nodePort": 30953,
					"port": 27017,
					"protocol": "TCP",
					"targetPort": 27017
				}
			],
			"selector": {
				"app": "ferretdb"
			},
			"sessionAffinity": "None",
			"type": "LoadBalancer"
		},
		"status": {
			"loadBalancer": {
				"ingress": [
					{
						"hostname": "xyz.eu-west-2.elb.amazonaws.com"
					}
				]
			}
		}
	}`

	var unstructuredObj map[string]interface{}
	_ = json.Unmarshal([]byte(jsonData), &unstructuredObj)

	return &unstructured.Unstructured{Object: unstructuredObj}
}

func TestProcessRecoveryRunIsIdempotent(t *testing.T) {
	const runName = "test-recovery-run"
	configMap := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "target-config",
			Namespace: "default",
		},
	}
	readStep := v1alpha1.RecoveryStep{
		Type: v1alpha1.ReadFieldStep,
		ReadField: &v1alpha1.ReadFieldSpec{
			ObjectRefWithAPIVersion: v1alpha1.ObjectRefWithAPIVersion{
				APIVersion: "v1",
				Resource:   "configmaps",
				NamespacedName: v1alpha1.NamespacedName{
					Namespace: "default",
					Name:      "target-config",
				},
			},
			FieldPath: "metadata.name",
			OutputKey: "source",
		},
	}

	run := &v1alpha1.RecoveryRun{
		ObjectMeta: metav1.ObjectMeta{Name: runName},
		Spec: v1alpha1.RecoveryRunSpec{
			Steps: []v1alpha1.RecoveryStep{readStep},
		},
		Status: v1alpha1.RecoveryRunStatus{
			Phase: v1alpha1.RecoveryCompleted,
			Conditions: []v1alpha1.RecoveryCondition{{
				Type:   v1alpha1.RecoveryRunSuccess,
				Status: "True",
			}},
		},
	}

	c, fakeClient := newRecoveryRunTestHarness(t, configMap)
	if err := fakeClient.Create(context.Background(), run); err != nil {
		t.Fatalf("failed to create recovery run: %v", err)
	}

	c.processRecoveryRun(&v1alpha1.RecoveryRun{ObjectMeta: metav1.ObjectMeta{Name: runName}})

	got := &v1alpha1.RecoveryRun{}
	if err := fakeClient.Get(context.Background(), types.NamespacedName{Name: runName}, got); err != nil {
		t.Fatalf("failed to get recovery run: %v", err)
	}

	if got.Status.Phase != v1alpha1.RecoveryCompleted {
		t.Errorf("expected phase to remain Completed, got %q", got.Status.Phase)
	}
	if len(got.Status.Conditions) != 1 {
		t.Errorf("expected completed run to not be reprocessed (1 condition), got %d conditions: %+v",
			len(got.Status.Conditions), got.Status.Conditions)
	}
	if len(got.Status.Values) != 0 {
		t.Errorf("expected Values to be untouched after replay, got %+v", got.Status.Values)
	}
}

func newRecoveryRunTestHarness(t *testing.T, dynamicObjects ...runtime.Object) (*RecoveryRunController, client.Client) {
	t.Helper()
	s := runtime.NewScheme()
	_ = corev1.AddToScheme(s)
	_ = v1alpha1.Install(s)
	ctrlClient := runtimefake.NewClientBuilder().
		WithScheme(s).
		WithStatusSubresource(&v1alpha1.RecoveryRun{}).
		Build()
	return &RecoveryRunController{
		Client:        ctrlClient,
		DynamicClient: dynamicfake.NewSimpleDynamicClient(s, dynamicObjects...),
		context:       context.Background(),
	}, ctrlClient
}

func TestProcessRecoveryRunProcessesNewRun(t *testing.T) {
	const runName = "fresh-recovery-run"
	configMap := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: "target-config", Namespace: "default"},
	}
	readStep := v1alpha1.RecoveryStep{
		Type: v1alpha1.ReadFieldStep,
		ReadField: &v1alpha1.ReadFieldSpec{
			ObjectRefWithAPIVersion: v1alpha1.ObjectRefWithAPIVersion{
				APIVersion: "v1",
				Resource:   "configmaps",
				NamespacedName: v1alpha1.NamespacedName{
					Namespace: "default",
					Name:      "target-config",
				},
			},
			FieldPath: "metadata.name",
			OutputKey: "source",
		},
	}

	c, fakeClient := newRecoveryRunTestHarness(t, configMap)
	run := &v1alpha1.RecoveryRun{
		ObjectMeta: metav1.ObjectMeta{Name: runName},
		Spec:       v1alpha1.RecoveryRunSpec{Steps: []v1alpha1.RecoveryStep{readStep}},
	}
	if err := fakeClient.Create(context.Background(), run); err != nil {
		t.Fatalf("failed to create recovery run: %v", err)
	}

	c.processRecoveryRun(&v1alpha1.RecoveryRun{ObjectMeta: metav1.ObjectMeta{Name: runName}})

	got := &v1alpha1.RecoveryRun{}
	if err := fakeClient.Get(context.Background(), types.NamespacedName{Name: runName}, got); err != nil {
		t.Fatalf("failed to get recovery run: %v", err)
	}
	if got.Status.Phase != v1alpha1.RecoveryCompleted {
		t.Errorf("expected fresh run to reach Completed, got %q", got.Status.Phase)
	}
	if len(got.Status.Conditions) != 1 {
		t.Errorf("expected exactly 1 success condition, got %d", len(got.Status.Conditions))
	}
	if got.Status.Values["source"] != "target-config" {
		t.Errorf("expected step to have executed, got Values %+v", got.Status.Values)
	}
}

// generatePatch turns a dotted field path and a value into a nested JSON merge patch.
func TestGeneratePatch(t *testing.T) {
	patch, err := generatePatch(&v1alpha1.OverrideInObj{FieldPath: "spec.standby.enabled"}, true)

	require.NoError(t, err)
	assert.JSONEq(t, `{"spec":{"standby":{"enabled":true}}}`, string(patch))
}

// A patch step renders its override value as a template and patches the target object with it.
func TestExecutePatchStep(t *testing.T) {
	newPatchStep := func(fieldPath, rawValue string) *v1alpha1.PatchSpec {
		return &v1alpha1.PatchSpec{
			ObjectRefWithAPIVersion: v1alpha1.ObjectRefWithAPIVersion{
				APIVersion:     "v1",
				Resource:       "configmaps",
				NamespacedName: v1alpha1.NamespacedName{Namespace: "default", Name: "app-config"},
			},
			Override: v1alpha1.OverrideInObj{
				FieldPath: fieldPath,
				Value:     &runtime.RawExtension{Raw: []byte(`{"raw":` + rawValue + `}`)},
			},
			PatchType: types.MergePatchType,
		}
	}
	run := &v1alpha1.RecoveryRun{Status: v1alpha1.RecoveryRunStatus{Values: v1alpha1.RecoveryRunValues{"host": "db-2"}}}
	configMapData := func(c *RecoveryRunController) map[string]string {
		obj, err := c.DynamicClient.Resource(corev1.SchemeGroupVersion.WithResource("configmaps")).
			Namespace("default").Get(context.Background(), "app-config", metav1.GetOptions{})
		require.NoError(t, err)
		data, _, _ := unstructured.NestedStringMap(obj.Object, "data")
		return data
	}

	t.Run("string value", func(t *testing.T) {
		c, _ := newRecoveryRunTestHarness(t, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "app-config", Namespace: "default"}})

		err := c.executePatchStep(newPatchStep("data.host", `"{{ .Values.host }}"`), run)

		require.NoError(t, err)
		assert.Equal(t, map[string]string{"host": "db-2"}, configMapData(c))
	})

	t.Run("object value", func(t *testing.T) {
		c, _ := newRecoveryRunTestHarness(t, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "app-config", Namespace: "default"}})

		err := c.executePatchStep(newPatchStep("data", `{"host":"{{ .Values.host }}"}`), run)

		require.NoError(t, err)
		assert.Equal(t, map[string]string{"host": "db-2"}, configMapData(c))
	})

	t.Run("missing target object", func(t *testing.T) {
		c, _ := newRecoveryRunTestHarness(t)

		assert.Error(t, c.executePatchStep(newPatchStep("data.host", `"db-2"`), run))
	})
}

// A job step creates a Job in the recovery run's namespace, named after the run.
func TestExecuteJobStep(t *testing.T) {
	s := runtime.NewScheme()
	_ = batchv1.AddToScheme(s)
	fakeClient := runtimefake.NewClientBuilder().WithScheme(s).Build()
	c := &RecoveryRunController{Client: fakeClient, context: context.Background()}
	run := &v1alpha1.RecoveryRun{ObjectMeta: metav1.ObjectMeta{Name: "failover", Namespace: "recovery"}}

	err := c.executeJobStep(&batchv1.JobSpec{}, run)

	require.NoError(t, err)
	jobs := &batchv1.JobList{}
	require.NoError(t, fakeClient.List(context.Background(), jobs))
	require.Len(t, jobs.Items, 1)
	assert.Equal(t, "recovery", jobs.Items[0].Namespace)
	assert.Equal(t, "failover-recovery-", jobs.Items[0].GenerateName)
}

// When a step fails, the run is marked completed with a failure condition.
func TestProcessRecoveryRunRecordsFailedStep(t *testing.T) {
	const runName = "failing-recovery-run"
	c, fakeClient := newRecoveryRunTestHarness(t)
	run := &v1alpha1.RecoveryRun{
		ObjectMeta: metav1.ObjectMeta{Name: runName},
		Spec:       v1alpha1.RecoveryRunSpec{Steps: []v1alpha1.RecoveryStep{{Type: "unknown"}}},
	}
	require.NoError(t, fakeClient.Create(context.Background(), run))

	c.processRecoveryRun(run)

	got := &v1alpha1.RecoveryRun{}
	require.NoError(t, fakeClient.Get(context.Background(), types.NamespacedName{Name: runName}, got))
	assert.Equal(t, v1alpha1.RecoveryCompleted, got.Status.Phase)
	require.Len(t, got.Status.Conditions, 1)
	assert.Equal(t, v1alpha1.RecoveryRunFailure, got.Status.Conditions[0].Type)
}

// toRecoveryRun converts an informer object to a RecoveryRun, and returns nil for anything else.
func TestToRecoveryRun(t *testing.T) {
	u := &unstructured.Unstructured{}
	u.SetName("run-1")

	assert.Equal(t, "run-1", toRecoveryRun(u).Name)
	assert.Nil(t, toRecoveryRun("not a recovery run"))
}
