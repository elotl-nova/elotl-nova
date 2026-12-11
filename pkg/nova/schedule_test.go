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
	"testing"

	elotlk8s "github.com/elotl-nova/elotl-nova/pkg/kubernetes"
	"github.com/stretchr/testify/assert"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	policyv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/policy/v1alpha1"
)

func TestNewScheduleForWorkload(t *testing.T) {
	testCases := []struct {
		name          string
		targetCluster string
		podFile       string
		expected      *corev1.ConfigMap
	}{
		{
			name:          "pod",
			targetCluster: "cluster1",
			podFile:       "testdata/pod_gpu_demo.yaml",
			expected: &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "pod-test-with-gpu-workload",
					Namespace: clusterNamespace("cluster1"),
					Annotations: map[string]string{
						"nova.elotl.co/workload-name":      "test-with-gpu-workload",
						"nova.elotl.co/workload-namespace": "",
						"nova.elotl.co/workload-kind":      PodKind,
					},
				},
				Data: map[string]string{
					"group":                "",
					"version":              "v1",
					"kind":                 PodKind,
					"namespace":            "",
					"name":                 "test-with-gpu-workload",
					"manifest":             "eyJhcGlWZXJzaW9uIjoidjEiLCJraW5kIjoiUG9kIiwibWV0YWRhdGEiOnsibGFiZWxzIjp7Im5vdmEuZWxvdGwuY28vc2NoZWR1bGUiOiJ0cnVlIn0sIm5hbWUiOiJ0ZXN0LXdpdGgtZ3B1LXdvcmtsb2FkIn0sInNwZWMiOnsiY29udGFpbmVycyI6W3siaW1hZ2UiOiJudmNyLmlvL252aWRpYS9rOHMvY3VkYS1zYW1wbGU6dmVjdG9yYWRkLWN1ZGExMi41LjAiLCJuYW1lIjoiY3VkYS12ZWN0b3ItYWRkIiwicmVzb3VyY2VzIjp7ImxpbWl0cyI6eyJudmlkaWEuY29tL2dwdSI6IjEifSwicmVxdWVzdHMiOnsiY3B1IjoiMTUwMG0iLCJtZW1vcnkiOiIxRyJ9fX1dLCJyZXN0YXJ0UG9saWN5IjoiT25GYWlsdXJlIn19Cg==",
					"manifest-hash":        "a70cba6dffe2716fd8b2e2c2a29cab4e",
					"resource-version":     "",
					"status":               SchedulePending,
					"matching-policy-name": "test",
					"matching-policy-id":   "",
				},
			}},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			pod := &corev1.Pod{}
			elotlk8s.LoadResourceFromYaml(t, testCase.podFile, pod)
			unstr, err := toUnstructured(pod)
			assert.Nil(t, err)
			schedule, err := newScheduleForWorkload(testCase.targetCluster, unstr, &policyv1alpha1.SchedulePolicy{
				ObjectMeta: metav1.ObjectMeta{
					Name: "test",
				},
			}, nil)
			assert.Nil(t, err)
			assert.Equal(t, testCase.expected, schedule)
		})
	}
}

func TestScheduleName(t *testing.T) {
	cases := []struct {
		ogName               string
		ogNamespace          string
		kind                 string
		expectedScheduleName string
	}{
		{
			ogName:               "my-pod",
			ogNamespace:          "default",
			kind:                 PodKind,
			expectedScheduleName: "pod-my-pod-default",
		},
		{
			ogName:               "system:controller:ttl-after-finished-controller",
			ogNamespace:          "",
			kind:                 ClusterRoleKind,
			expectedScheduleName: "clusterrole-756c056f72d16ae22197737652819387",
		},
		{
			ogName:               "system:controller:ttl-after-finished-controller-very-loooooooooooooooooooooooooooooooooooooooooooooooooooooooooooooooooooooooooooooooooooooooooooooooooooooooooooooooooooooonooooooooooooooooooooooooooooooooooooooooooooooooooooooooooooooooooooooooooog",
			ogNamespace:          "",
			kind:                 ClusterRoleKind,
			expectedScheduleName: "clusterrole-4b668f984c2757d52a8c4015c127a40d",
		},
	}

	for _, tc := range cases {
		t.Run(tc.expectedScheduleName, func(t *testing.T) {
			assert.Equal(t, tc.expectedScheduleName, scheduleName(tc.kind, tc.ogName, tc.ogNamespace))
		})
	}
}
