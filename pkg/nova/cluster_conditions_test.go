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

	"k8s.io/client-go/kubernetes/fake"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"

	clusterv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/cluster/v1alpha1"
	fakeElotlclientset "github.com/elotl-nova/elotl-nova/pkg/generated/clientset/versioned/fake"
	"github.com/stretchr/testify/assert"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func newControlPlaneWithTestCluster(clusterName string) *fakeElotlclientset.Clientset {
	return fakeElotlclientset.NewSimpleClientset(&clusterv1alpha1.Cluster{
		Spec: clusterv1alpha1.ClusterSpec{
			Name: clusterName,
		},
		ObjectMeta: metav1.ObjectMeta{
			Name: clusterName,
		},
	})
}

func newWorkloadPlaneClientWithMasterNode() *fake.Clientset {
	return fake.NewClientset(
		&corev1.Node{
			ObjectMeta: metav1.ObjectMeta{
				Name: "master",
			},
			Status: corev1.NodeStatus{
				Allocatable: map[corev1.ResourceName]resource.Quantity{
					corev1.ResourceCPU:    resource.MustParse("10"),
					corev1.ResourceMemory: resource.MustParse("20Gi"),
				},
			},
		})
}

func TestSetClusterCondition(t *testing.T) {
	conditions := []clusterv1alpha1.ClusterCondition{}

	SetClusterCondition(&conditions, clusterv1alpha1.ClusterCondition{
		Type:   clusterv1alpha1.ClusterReady,
		Status: metav1.ConditionTrue,
		Reason: "Testing",
	})

	assert.Equal(t, conditions[0].Type, clusterv1alpha1.ClusterReady)
	assert.Equal(t, conditions[0].Reason, "Testing")
}

func TestFindClusterCondition(t *testing.T) {
	conditionReady := clusterv1alpha1.ClusterCondition{
		Type: clusterv1alpha1.ClusterReady,
	}

	conditionForTests := clusterv1alpha1.ClusterCondition{
		Type: "test-type",
	}

	testCases := []struct {
		conditions []clusterv1alpha1.ClusterCondition
		typeToFind clusterv1alpha1.ClusterConditionType
		result     *clusterv1alpha1.ClusterCondition
	}{
		{
			conditions: []clusterv1alpha1.ClusterCondition{
				conditionReady,
				conditionForTests,
			},
			typeToFind: clusterv1alpha1.ClusterReady,
			result:     &conditionReady,
		},
		{
			conditions: []clusterv1alpha1.ClusterCondition{
				conditionReady,
			},
			typeToFind: "not-existing",
			result:     nil,
		},
		{
			conditions: []clusterv1alpha1.ClusterCondition{
				conditionForTests,
			},
			typeToFind: clusterv1alpha1.ClusterReady,
			result:     nil,
		},
	}

	for _, testCase := range testCases {
		t.Run(t.Name(), func(t *testing.T) {
			result := FindClusterCondition(testCase.conditions, testCase.typeToFind)
			assert.Equal(t, testCase.result, result)
		})
	}
}
