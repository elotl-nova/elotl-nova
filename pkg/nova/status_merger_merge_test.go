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
	"encoding/base64"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// newReplicaSetStatusCM builds a status ConfigMap like the agent creates in
// the SpecialNamespaceForStatusCMs namespace: the ReplicaSetStatus is
// JSON-marshalled and base64-encoded under Data["status"], and the cluster
// origin is stored in the MergeStatusClusterOrigin label.
func newReplicaSetStatusCM(cluster string, status appsv1.ReplicaSetStatus) corev1.ConfigMap {
	encoded, err := json.Marshal(status)
	if err != nil {
		panic(err)
	}
	return corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Labels: map[string]string{
				MergeStatusClusterOrigin: cluster,
			},
		},
		Data: map[string]string{
			"status": base64.StdEncoding.EncodeToString(encoded),
		},
	}
}

func newReplicaSetUnstructured() *unstructured.Unstructured {
	u := newEmptyUnstructured(schema.GroupVersionKind{
		Group:   appsv1.GroupName,
		Version: appsv1.SchemeGroupVersion.Version,
		Kind:    ReplicaSetKind,
	})
	// generation defaults to 0 so the ArgoCD cap in mergeReplicaSetStatus
	// (managedObj.GetGeneration() > ObservedGeneration) does not mask the
	// max-selection logic under test.
	return u
}

// TestMergeReplicaSetStatus_ObservedGenerationIsMax reproduces the bug where
// maxGeneration is never updated inside the loop, so the last cluster visited
// (in randomized map iteration order) wins instead of the maximum. With
// differing ObservedGeneration values across clusters, the merged result must
// always be the maximum; the bug makes it non-deterministic.
func TestMergeReplicaSetStatus_ObservedGenerationIsMax(t *testing.T) {
	statusList := &corev1.ConfigMapList{
		Items: []corev1.ConfigMap{
			newReplicaSetStatusCM("cluster-a", appsv1.ReplicaSetStatus{ObservedGeneration: 2}),
			newReplicaSetStatusCM("cluster-b", appsv1.ReplicaSetStatus{ObservedGeneration: 5}),
			newReplicaSetStatusCM("cluster-c", appsv1.ReplicaSetStatus{ObservedGeneration: 10}),
		},
	}

	const iterations = 20
	for i := 0; i < iterations; i++ {
		managedObj := newReplicaSetUnstructured()
		merged := mergeReplicaSetStatus(statusList, managedObj)
		if !assert.NotNil(t, merged, "iteration %d", i) {
			continue
		}
		got, found, err := unstructured.NestedInt64(merged.Object, "status", "observedGeneration")
		if !assert.NoError(t, err, "iteration %d", i) || !assert.True(t, found, "iteration %d", i) {
			continue
		}
		assert.Equal(t, int64(10), got, "iteration %d: expected max observedGeneration 10", i)
	}
}
