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

	clusterv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/cluster/v1alpha1"
	"github.com/elotl-nova/elotl-nova/pkg/kubernetes"
	"github.com/stretchr/testify/assert"
	v1 "k8s.io/api/core/v1"
	resourcev1 "k8s.io/api/resource/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
)

func TestPodFitter_FitPodsOntoNodes(t *testing.T) {
	cases := []struct {
		name          string
		pods          []*PodRequest
		clusterStatus clusterv1alpha1.ClusterStatus
		expected      bool
		verify        func(t *testing.T, nodes []*NodeResource)
	}{
		{
			name: "node sorting - nodes should be sorted by CPU size",
			pods: []*PodRequest{},
			clusterStatus: clusterv1alpha1.ClusterStatus{
				AvailableResources: map[string]v1.ResourceList{
					"node-1": {
						v1.ResourceCPU: resource.MustParse("2000m"), // 2 CPU cores
					},
					"node-2": {
						v1.ResourceCPU: resource.MustParse("4000m"), // 4 CPU cores
					},
					"node-3": {
						v1.ResourceCPU: resource.MustParse("1000m"), // 1 CPU core
					},
				},
			},
			expected: true,
		},
		{
			name: "cpu sorting test - verifies nodes are sorted by CPU",
			pods: []*PodRequest{}, // No pods needed for this test
			clusterStatus: clusterv1alpha1.ClusterStatus{
				AvailableResources: map[string]v1.ResourceList{
					"node1": {
						v1.ResourceCPU:    resource.MustParse("1000m"),
						v1.ResourceMemory: resource.MustParse("8Gi"),
					},
					"node2": {
						v1.ResourceCPU:    resource.MustParse("2000m"),
						v1.ResourceMemory: resource.MustParse("8Gi"),
					},
					"node3": {
						v1.ResourceCPU:    resource.MustParse("4000m"),
						v1.ResourceMemory: resource.MustParse("8Gi"),
					},
				},
			},
			expected: true,
			verify: func(t *testing.T, nodes []*NodeResource) {
				actual := make([]int64, len(nodes))
				for i, node := range nodes {
					actual[i] = node.cpu
				}
				expected := []int64{4000, 2000, 1000} // Should be sorted by CPU (highest first)
				assert.Equal(t, expected, actual, "Nodes should be sorted by CPU cores (4000 > 2000 > 1000)")
			},
		},
		{
			name: "empty resource req",
			pods: []*PodRequest{
				{
					PodSpec: &v1.PodSpec{
						Containers: []v1.Container{
							{
								Resources: v1.ResourceRequirements{
									Limits:   v1.ResourceList{},
									Requests: v1.ResourceList{},
								},
							},
						},
					},
					Replicas: 100,
				},
			},
			clusterStatus: clusterv1alpha1.ClusterStatus{
				AvailableResources: map[string]v1.ResourceList{
					"nodeA": {
						kubernetes.NvidiaGPULabel: resource.MustParse("2"),
						v1.ResourceCPU:            resource.MustParse("5000Mi"),
						v1.ResourceMemory:         resource.MustParse("16Gi"),
					},
					"nodeB": {
						v1.ResourceCPU:    resource.MustParse("5000Mi"),
						v1.ResourceMemory: resource.MustParse("16Gi"),
					},
				},
				NodeTaints: map[string][]v1.Taint{
					"nodeB": {
						{
							Key:    "key1",
							Value:  "val1",
							Effect: v1.TaintEffectNoSchedule,
						},
					},
				},
			},
			expected: true,
		},
		{
			name: "empty resource req empty nodes resources should not fit",
			pods: []*PodRequest{
				{
					PodSpec: &v1.PodSpec{
						Containers: []v1.Container{
							{
								Resources: v1.ResourceRequirements{
									Limits:   v1.ResourceList{},
									Requests: v1.ResourceList{},
								},
							},
						},
					},
					Replicas: 100,
				},
			},
			clusterStatus: clusterv1alpha1.ClusterStatus{
				AvailableResources: map[string]v1.ResourceList{
					"nodeA": {},
					"nodeB": {},
				},
				NodeTaints: map[string][]v1.Taint{
					"nodeB": {
						{
							Key:    "key1",
							Value:  "val1",
							Effect: v1.TaintEffectNoSchedule,
						},
					},
				},
			},
			expected: false,
		},
		{
			name: "empty resource req, nodeSelector matches one node",
			pods: []*PodRequest{
				{
					PodSpec: &v1.PodSpec{
						NodeSelector: map[string]string{"nvidia.com/gpu.product": "Tesla-T4"},
						Containers: []v1.Container{
							{
								Resources: v1.ResourceRequirements{
									Limits:   v1.ResourceList{},
									Requests: v1.ResourceList{},
								},
							},
						},
					},
					Replicas: 100,
				},
			},
			clusterStatus: clusterv1alpha1.ClusterStatus{
				AvailableResources: map[string]v1.ResourceList{
					"nodeA": {
						kubernetes.NvidiaGPULabel: resource.MustParse("2"),
						v1.ResourceCPU:            resource.MustParse("5000Mi"),
						v1.ResourceMemory:         resource.MustParse("16Gi"),
					},
					"nodeB": {
						v1.ResourceCPU:    resource.MustParse("5000Mi"),
						v1.ResourceMemory: resource.MustParse("16Gi"),
					},
				},
				NodeLabels: map[string]map[string]string{
					"nodeA": map[string]string{"nvidia.com/gpu.product": "Tesla-T4"},
				},
			},
			expected: true,
		},
		{
			name: "empty resource req, nodeSelector does not match any node",
			pods: []*PodRequest{
				{
					PodSpec: &v1.PodSpec{
						NodeSelector: map[string]string{"nvidia.com/gpu.product": "Tesla-T4"},
						Containers: []v1.Container{
							{
								Resources: v1.ResourceRequirements{
									Limits:   v1.ResourceList{},
									Requests: v1.ResourceList{},
								},
							},
						},
					},
					Replicas: 100,
				},
			},
			clusterStatus: clusterv1alpha1.ClusterStatus{
				AvailableResources: map[string]v1.ResourceList{
					"nodeA": {
						kubernetes.NvidiaGPULabel: resource.MustParse("2"),
						v1.ResourceCPU:            resource.MustParse("5000Mi"),
						v1.ResourceMemory:         resource.MustParse("16Gi"),
					},
					"nodeB": {
						v1.ResourceCPU:    resource.MustParse("5000Mi"),
						v1.ResourceMemory: resource.MustParse("16Gi"),
					},
				},
			},
			expected: false,
		},
		{
			name: "required node affinity restricts pods to a node too small for them",
			pods: []*PodRequest{
				{
					PodSpec: &v1.PodSpec{
						Affinity: &v1.Affinity{NodeAffinity: &v1.NodeAffinity{
							RequiredDuringSchedulingIgnoredDuringExecution: &v1.NodeSelector{
								NodeSelectorTerms: []v1.NodeSelectorTerm{{
									MatchExpressions: []v1.NodeSelectorRequirement{
										{Key: "zone", Operator: v1.NodeSelectorOpIn, Values: []string{"a"}},
									},
								}},
							},
						}},
						Containers: []v1.Container{
							{
								Resources: v1.ResourceRequirements{
									Requests: v1.ResourceList{v1.ResourceCPU: resource.MustParse("1")},
								},
							},
						},
					},
					Replicas: 4,
				},
			},
			clusterStatus: clusterv1alpha1.ClusterStatus{
				AvailableResources: map[string]v1.ResourceList{
					"nodeA": {
						v1.ResourceCPU:    resource.MustParse("2"),
						v1.ResourceMemory: resource.MustParse("16Gi"),
					},
					"nodeB": {
						v1.ResourceCPU:    resource.MustParse("4"),
						v1.ResourceMemory: resource.MustParse("16Gi"),
					},
				},
				NodeLabels: map[string]map[string]string{
					"nodeA": {"zone": "a"},
					"nodeB": {"zone": "b"},
				},
			},
			expected: false,
		},
		{
			name: "required node affinity matching both nodes lets pods fit",
			pods: []*PodRequest{
				{
					PodSpec: &v1.PodSpec{
						Affinity: &v1.Affinity{NodeAffinity: &v1.NodeAffinity{
							RequiredDuringSchedulingIgnoredDuringExecution: &v1.NodeSelector{
								NodeSelectorTerms: []v1.NodeSelectorTerm{{
									MatchExpressions: []v1.NodeSelectorRequirement{
										{Key: "zone", Operator: v1.NodeSelectorOpIn, Values: []string{"a", "b"}},
									},
								}},
							},
						}},
						Containers: []v1.Container{
							{
								Resources: v1.ResourceRequirements{
									Requests: v1.ResourceList{v1.ResourceCPU: resource.MustParse("1")},
								},
							},
						},
					},
					Replicas: 4,
				},
			},
			clusterStatus: clusterv1alpha1.ClusterStatus{
				AvailableResources: map[string]v1.ResourceList{
					"nodeA": {
						v1.ResourceCPU:    resource.MustParse("2"),
						v1.ResourceMemory: resource.MustParse("16Gi"),
					},
					"nodeB": {
						v1.ResourceCPU:    resource.MustParse("4"),
						v1.ResourceMemory: resource.MustParse("16Gi"),
					},
				},
				NodeLabels: map[string]map[string]string{
					"nodeA": {"zone": "a"},
					"nodeB": {"zone": "b"},
				},
			},
			expected: true,
		},
		{
			name: "required node affinity NotIn excludes the small node",
			pods: []*PodRequest{
				{
					PodSpec: &v1.PodSpec{
						Affinity: &v1.Affinity{NodeAffinity: &v1.NodeAffinity{
							RequiredDuringSchedulingIgnoredDuringExecution: &v1.NodeSelector{
								NodeSelectorTerms: []v1.NodeSelectorTerm{{
									MatchExpressions: []v1.NodeSelectorRequirement{
										{Key: "zone", Operator: v1.NodeSelectorOpNotIn, Values: []string{"a"}},
									},
								}},
							},
						}},
						Containers: []v1.Container{
							{
								Resources: v1.ResourceRequirements{
									Requests: v1.ResourceList{v1.ResourceCPU: resource.MustParse("1")},
								},
							},
						},
					},
					Replicas: 4,
				},
			},
			clusterStatus: clusterv1alpha1.ClusterStatus{
				AvailableResources: map[string]v1.ResourceList{
					"nodeA": {
						v1.ResourceCPU:    resource.MustParse("2"),
						v1.ResourceMemory: resource.MustParse("16Gi"),
					},
					"nodeB": {
						v1.ResourceCPU:    resource.MustParse("4"),
						v1.ResourceMemory: resource.MustParse("16Gi"),
					},
				},
				NodeLabels: map[string]map[string]string{
					"nodeA": {"zone": "a"},
					"nodeB": {"zone": "b"},
				},
			},
			expected: true,
		},
		{
			name: "one big pod a lot of small pods a few of the same nodes",
			pods: []*PodRequest{
				{
					Name: "one_replica_pod",
					PodSpec: &v1.PodSpec{
						Containers: []v1.Container{
							{
								Resources: v1.ResourceRequirements{
									Limits: v1.ResourceList{},
									Requests: v1.ResourceList{
										v1.ResourceCPU:    resource.MustParse("129m"),
										v1.ResourceMemory: resource.MustParse("256Mi"),
									},
								},
							},
						},
					},
					Replicas: 1,
				},
				{
					Name: "three_replica_pod",
					PodSpec: &v1.PodSpec{
						Containers: []v1.Container{
							{
								Resources: v1.ResourceRequirements{
									Limits: v1.ResourceList{},
									Requests: v1.ResourceList{
										v1.ResourceCPU:    resource.MustParse("128m"),
										v1.ResourceMemory: resource.MustParse("64Mi"),
									},
								},
							},
						},
					},
					Replicas: 3,
				},
				{
					Name: "eleven_replica_pod",
					PodSpec: &v1.PodSpec{
						Containers: []v1.Container{
							{
								Resources: v1.ResourceRequirements{
									Limits: v1.ResourceList{},
									Requests: v1.ResourceList{
										v1.ResourceCPU:    resource.MustParse("64m"),
										v1.ResourceMemory: resource.MustParse("32Mi"),
									},
								},
							},
						},
					},
					Replicas: 11,
				},
				{
					Name: "seven_replica_pod",
					PodSpec: &v1.PodSpec{
						Containers: []v1.Container{
							{
								Resources: v1.ResourceRequirements{
									Limits: v1.ResourceList{},
									Requests: v1.ResourceList{
										v1.ResourceCPU:    resource.MustParse("127m"),
										v1.ResourceMemory: resource.MustParse("65Mi"),
									},
								},
							},
						},
					},
					Replicas: 7,
				},
				{
					Name: "BIG_one_replica_pod",
					PodSpec: &v1.PodSpec{
						Containers: []v1.Container{
							{
								Resources: v1.ResourceRequirements{
									Limits: v1.ResourceList{
										kubernetes.NvidiaGPULabel: resource.MustParse("1"),
									},
									Requests: v1.ResourceList{
										v1.ResourceCPU:    resource.MustParse("2048m"),
										v1.ResourceMemory: resource.MustParse("4Gi"),
									},
								},
							},
						},
					},
					Replicas: 1,
				},
			},
			clusterStatus: clusterv1alpha1.ClusterStatus{
				AvailableResources: map[string]v1.ResourceList{
					"nodeA": {
						kubernetes.NvidiaGPULabel: resource.MustParse("2"),
						v1.ResourceCPU:            resource.MustParse("5000m"),
						v1.ResourceMemory:         resource.MustParse("16Gi"),
					},
					"nodeB": {
						v1.ResourceCPU:    resource.MustParse("5000Mi"),
						v1.ResourceMemory: resource.MustParse("16Gi"),
					},
					"nodeC": {
						kubernetes.NvidiaGPULabel: resource.MustParse("2"),
						v1.ResourceCPU:            resource.MustParse("5000m"),
						v1.ResourceMemory:         resource.MustParse("16Gi"),
					},
					"nodeD": {
						kubernetes.NvidiaGPULabel: resource.MustParse("2"),
						v1.ResourceCPU:            resource.MustParse("5000m"),
						v1.ResourceMemory:         resource.MustParse("16Gi"),
					},
				},
				NodeTaints: map[string][]v1.Taint{
					"nodeB": {
						{
							Key:    "key1",
							Value:  "val1",
							Effect: v1.TaintEffectNoSchedule,
						},
					},
				},
			},
			expected: true,
		},
		{
			name: "one nvidia gpu pod no nvidia gpu nodes",
			pods: []*PodRequest{
				{
					PodSpec: &v1.PodSpec{
						Containers: []v1.Container{
							{
								Resources: v1.ResourceRequirements{
									Limits: v1.ResourceList{},
									Requests: v1.ResourceList{
										v1.ResourceCPU:    resource.MustParse("128m"),
										v1.ResourceMemory: resource.MustParse("256Mi"),
									},
								},
							},
						},
					},
					Replicas: 1,
				},
				{
					PodSpec: &v1.PodSpec{
						Containers: []v1.Container{
							{
								Resources: v1.ResourceRequirements{
									Limits: v1.ResourceList{},
									Requests: v1.ResourceList{
										v1.ResourceCPU:    resource.MustParse("128m"),
										v1.ResourceMemory: resource.MustParse("64Mi"),
									},
								},
							},
						},
					},
					Replicas: 3,
				},
				{
					PodSpec: &v1.PodSpec{
						Containers: []v1.Container{
							{
								Resources: v1.ResourceRequirements{
									Limits: v1.ResourceList{},
									Requests: v1.ResourceList{
										v1.ResourceCPU:    resource.MustParse("64m"),
										v1.ResourceMemory: resource.MustParse("32Mi"),
									},
								},
							},
						},
					},
					Replicas: 11,
				},
				{
					PodSpec: &v1.PodSpec{
						Containers: []v1.Container{
							{
								Resources: v1.ResourceRequirements{
									Limits: v1.ResourceList{},
									Requests: v1.ResourceList{
										v1.ResourceCPU:    resource.MustParse("128m"),
										v1.ResourceMemory: resource.MustParse("64Mi"),
									},
								},
							},
						},
					},
					Replicas: 7,
				},
				{
					PodSpec: &v1.PodSpec{
						Containers: []v1.Container{
							{
								Resources: v1.ResourceRequirements{
									Limits: v1.ResourceList{
										kubernetes.NvidiaGPULabel: resource.MustParse("1"),
									},
									Requests: v1.ResourceList{
										v1.ResourceCPU:    resource.MustParse("2048m"),
										v1.ResourceMemory: resource.MustParse("4Gi"),
									},
								},
							},
						},
					},
					Replicas: 1,
				},
			},
			clusterStatus: clusterv1alpha1.ClusterStatus{
				AvailableResources: map[string]v1.ResourceList{
					"nodeA": {
						v1.ResourceCPU:    resource.MustParse("5000m"),
						v1.ResourceMemory: resource.MustParse("16Gi"),
					},
					"nodeB": {
						v1.ResourceCPU:    resource.MustParse("5000Mi"),
						v1.ResourceMemory: resource.MustParse("16Gi"),
					},
					"nodeC": {
						v1.ResourceCPU:    resource.MustParse("5000m"),
						v1.ResourceMemory: resource.MustParse("16Gi"),
					},
					"nodeD": {
						v1.ResourceCPU:    resource.MustParse("5000m"),
						v1.ResourceMemory: resource.MustParse("16Gi"),
					},
				},
				NodeTaints: map[string][]v1.Taint{
					"nodeB": {
						{
							Key:    "key1",
							Value:  "val1",
							Effect: v1.TaintEffectNoSchedule,
						},
					},
				},
			},
			expected: false,
		},
		{
			name: "pod spec bigger than half of node multiple replicas",
			pods: []*PodRequest{
				{
					PodSpec: &v1.PodSpec{
						Containers: []v1.Container{
							{
								Resources: v1.ResourceRequirements{
									Limits: v1.ResourceList{},
									Requests: v1.ResourceList{
										v1.ResourceCPU:    resource.MustParse("3"),
										v1.ResourceMemory: resource.MustParse("256Mi"),
									},
								},
							},
						},
					},
					Replicas: 4,
				},
			},
			clusterStatus: clusterv1alpha1.ClusterStatus{
				AvailableResources: map[string]v1.ResourceList{
					"nodeA": {
						v1.ResourceCPU:    resource.MustParse("5000m"),
						v1.ResourceMemory: resource.MustParse("16Gi"),
					},
					"nodeB": {
						v1.ResourceCPU:    resource.MustParse("5000Mi"),
						v1.ResourceMemory: resource.MustParse("16Gi"),
					},
					"nodeC": {
						v1.ResourceCPU:    resource.MustParse("5000m"),
						v1.ResourceMemory: resource.MustParse("16Gi"),
					},
					"nodeD": {
						v1.ResourceCPU:    resource.MustParse("5000m"),
						v1.ResourceMemory: resource.MustParse("16Gi"),
					},
				},
				NodeTaints: map[string][]v1.Taint{
					"nodeB": {
						{
							Key:    "key1",
							Value:  "val1",
							Effect: v1.TaintEffectNoSchedule,
						},
					},
				},
			},
			expected: false,
		},
		{
			name: "one pod many replicas where one node can host only one replica",
			pods: []*PodRequest{
				{
					PodSpec: &v1.PodSpec{
						Containers: []v1.Container{
							{
								Resources: v1.ResourceRequirements{
									Limits: v1.ResourceList{},
									Requests: v1.ResourceList{
										v1.ResourceCPU:    resource.MustParse("2"),
										v1.ResourceMemory: resource.MustParse("1Gi"),
									},
								},
							},
						},
					},
					Replicas: 3,
				},
			},
			clusterStatus: clusterv1alpha1.ClusterStatus{
				AvailableResources: map[string]v1.ResourceList{
					"nodeA": {
						v1.ResourceCPU:    resource.MustParse("2.5"),
						v1.ResourceMemory: resource.MustParse("1.5Gi"),
					},
					"nodeB": {
						v1.ResourceCPU:    resource.MustParse("2.5"),
						v1.ResourceMemory: resource.MustParse("1.5Gi"),
					},
				},
				NodeTaints: map[string][]v1.Taint{},
			},
			expected: false,
		},
		{
			name: "works only if bigger_pod is scheduled on nodeB and smaller pod on nodeA",
			pods: []*PodRequest{
				{
					Name: "smaller_pod",
					PodSpec: &v1.PodSpec{
						Containers: []v1.Container{
							{
								Resources: v1.ResourceRequirements{
									Limits: v1.ResourceList{},
									Requests: v1.ResourceList{
										v1.ResourceCPU:    resource.MustParse("0.3"),
										v1.ResourceMemory: resource.MustParse("300Mi"),
									},
								},
							},
						},
					},
					Replicas: 3,
				},
				{
					Name: "bigger_pod",
					PodSpec: &v1.PodSpec{
						Containers: []v1.Container{
							{
								Resources: v1.ResourceRequirements{
									Limits: v1.ResourceList{},
									Requests: v1.ResourceList{
										v1.ResourceCPU:    resource.MustParse("700m"),
										v1.ResourceMemory: resource.MustParse("0.7Gi"),
									},
								},
							},
						},
					},
					Replicas: 1,
				},
			},
			clusterStatus: clusterv1alpha1.ClusterStatus{
				AvailableResources: map[string]v1.ResourceList{
					"nodeA": {
						v1.ResourceCPU:    resource.MustParse("1.0"),
						v1.ResourceMemory: resource.MustParse("1.0Gi"),
					},
					"nodeB": {
						v1.ResourceCPU:    resource.MustParse("0.75"),
						v1.ResourceMemory: resource.MustParse("0.75Gi"),
					},
				},
				NodeTaints: map[string][]v1.Taint{},
			},
			expected: true,
		},
		{
			name: "two replicas of one nvidia gpu pod and 2 one nvidia gpu hosts",
			pods: []*PodRequest{
				{
					PodSpec: &v1.PodSpec{
						Containers: []v1.Container{
							{
								Resources: v1.ResourceRequirements{
									Limits: v1.ResourceList{
										kubernetes.NvidiaGPULabel: resource.MustParse("1"),
									},
									Requests: v1.ResourceList{
										v1.ResourceCPU:    resource.MustParse("2048m"),
										v1.ResourceMemory: resource.MustParse("4Gi"),
									},
								},
							},
						},
					},
					Replicas: 2,
				},
			},
			clusterStatus: clusterv1alpha1.ClusterStatus{
				AvailableResources: map[string]v1.ResourceList{
					"nodeA": {
						kubernetes.NvidiaGPULabel: resource.MustParse("1"),
						v1.ResourceCPU:            resource.MustParse("5000m"),
						v1.ResourceMemory:         resource.MustParse("16Gi"),
					},
					"nodeB": {
						kubernetes.NvidiaGPULabel: resource.MustParse("1"),
						v1.ResourceCPU:            resource.MustParse("5000Mi"),
						v1.ResourceMemory:         resource.MustParse("16Gi"),
					},
				},
			},
			expected: true,
		},
		{
			name: "one amd gpu pod no amd gpu nodes",
			pods: []*PodRequest{
				{
					PodSpec: &v1.PodSpec{
						Containers: []v1.Container{
							{
								Resources: v1.ResourceRequirements{
									Limits: v1.ResourceList{},
									Requests: v1.ResourceList{
										v1.ResourceCPU:    resource.MustParse("128m"),
										v1.ResourceMemory: resource.MustParse("256Mi"),
									},
								},
							},
						},
					},
					Replicas: 1,
				},
				{
					PodSpec: &v1.PodSpec{
						Containers: []v1.Container{
							{
								Resources: v1.ResourceRequirements{
									Limits: v1.ResourceList{},
									Requests: v1.ResourceList{
										v1.ResourceCPU:    resource.MustParse("128m"),
										v1.ResourceMemory: resource.MustParse("64Mi"),
									},
								},
							},
						},
					},
					Replicas: 3,
				},
				{
					PodSpec: &v1.PodSpec{
						Containers: []v1.Container{
							{
								Resources: v1.ResourceRequirements{
									Limits: v1.ResourceList{},
									Requests: v1.ResourceList{
										v1.ResourceCPU:    resource.MustParse("64m"),
										v1.ResourceMemory: resource.MustParse("32Mi"),
									},
								},
							},
						},
					},
					Replicas: 11,
				},
				{
					PodSpec: &v1.PodSpec{
						Containers: []v1.Container{
							{
								Resources: v1.ResourceRequirements{
									Limits: v1.ResourceList{},
									Requests: v1.ResourceList{
										v1.ResourceCPU:    resource.MustParse("128m"),
										v1.ResourceMemory: resource.MustParse("64Mi"),
									},
								},
							},
						},
					},
					Replicas: 7,
				},
				{
					PodSpec: &v1.PodSpec{
						Containers: []v1.Container{
							{
								Resources: v1.ResourceRequirements{
									Limits: v1.ResourceList{
										kubernetes.AmdGPULabel: resource.MustParse("1"),
									},
									Requests: v1.ResourceList{
										v1.ResourceCPU:    resource.MustParse("2048m"),
										v1.ResourceMemory: resource.MustParse("4Gi"),
									},
								},
							},
						},
					},
					Replicas: 1,
				},
			},
			clusterStatus: clusterv1alpha1.ClusterStatus{
				AvailableResources: map[string]v1.ResourceList{
					"nodeA": {
						v1.ResourceCPU:    resource.MustParse("5000m"),
						v1.ResourceMemory: resource.MustParse("16Gi"),
					},
					"nodeB": {
						v1.ResourceCPU:    resource.MustParse("5000Mi"),
						v1.ResourceMemory: resource.MustParse("16Gi"),
					},
					"nodeC": {
						v1.ResourceCPU:    resource.MustParse("5000m"),
						v1.ResourceMemory: resource.MustParse("16Gi"),
					},
					"nodeD": {
						v1.ResourceCPU:    resource.MustParse("5000m"),
						v1.ResourceMemory: resource.MustParse("16Gi"),
					},
				},
				NodeTaints: map[string][]v1.Taint{
					"nodeB": {
						{
							Key:    "key1",
							Value:  "val1",
							Effect: v1.TaintEffectNoSchedule,
						},
					},
				},
			},
			expected: false,
		},
		{
			name: "one mig pod fits on mig node (mixed strategy)",
			pods: []*PodRequest{
				{
					PodSpec: &v1.PodSpec{
						Containers: []v1.Container{
							{
								Resources: v1.ResourceRequirements{
									Limits: v1.ResourceList{
										"nvidia.com/mig-1g.5gb": resource.MustParse("1"),
									},
									Requests: v1.ResourceList{
										v1.ResourceCPU:    resource.MustParse("500m"),
										v1.ResourceMemory: resource.MustParse("1Gi"),
									},
								},
							},
						},
					},
					Replicas: 1,
				},
			},
			clusterStatus: clusterv1alpha1.ClusterStatus{
				AvailableResources: map[string]v1.ResourceList{
					"nodeA": {
						"nvidia.com/mig-1g.5gb": resource.MustParse("4"),
						v1.ResourceCPU:          resource.MustParse("8000m"),
						v1.ResourceMemory:       resource.MustParse("32Gi"),
					},
				},
			},
			expected: true,
		},
		{
			name: "mig pod does not fit when no mig resources on node",
			pods: []*PodRequest{
				{
					PodSpec: &v1.PodSpec{
						Containers: []v1.Container{
							{
								Resources: v1.ResourceRequirements{
									Limits: v1.ResourceList{
										"nvidia.com/mig-1g.5gb": resource.MustParse("1"),
									},
									Requests: v1.ResourceList{
										v1.ResourceCPU:    resource.MustParse("500m"),
										v1.ResourceMemory: resource.MustParse("1Gi"),
									},
								},
							},
						},
					},
					Replicas: 1,
				},
			},
			clusterStatus: clusterv1alpha1.ClusterStatus{
				AvailableResources: map[string]v1.ResourceList{
					"nodeA": {
						kubernetes.NvidiaGPULabel: resource.MustParse("2"),
						v1.ResourceCPU:            resource.MustParse("8000m"),
						v1.ResourceMemory:         resource.MustParse("32Gi"),
					},
				},
			},
			expected: false,
		},
		{
			name: "multiple mig pod replicas fit across mig capacity",
			pods: []*PodRequest{
				{
					PodSpec: &v1.PodSpec{
						Containers: []v1.Container{
							{
								Resources: v1.ResourceRequirements{
									Limits: v1.ResourceList{
										"nvidia.com/mig-2g.10gb": resource.MustParse("1"),
									},
									Requests: v1.ResourceList{
										v1.ResourceCPU:    resource.MustParse("1000m"),
										v1.ResourceMemory: resource.MustParse("2Gi"),
									},
								},
							},
						},
					},
					Replicas: 3,
				},
			},
			clusterStatus: clusterv1alpha1.ClusterStatus{
				AvailableResources: map[string]v1.ResourceList{
					"nodeA": {
						"nvidia.com/mig-2g.10gb": resource.MustParse("2"),
						v1.ResourceCPU:           resource.MustParse("8000m"),
						v1.ResourceMemory:        resource.MustParse("32Gi"),
					},
					"nodeB": {
						"nvidia.com/mig-2g.10gb": resource.MustParse("2"),
						v1.ResourceCPU:           resource.MustParse("8000m"),
						v1.ResourceMemory:        resource.MustParse("32Gi"),
					},
				},
			},
			expected: true,
		},
		{
			name: "mig pod replicas exceed total mig capacity",
			pods: []*PodRequest{
				{
					PodSpec: &v1.PodSpec{
						Containers: []v1.Container{
							{
								Resources: v1.ResourceRequirements{
									Limits: v1.ResourceList{
										"nvidia.com/mig-1g.5gb": resource.MustParse("1"),
									},
									Requests: v1.ResourceList{
										v1.ResourceCPU:    resource.MustParse("500m"),
										v1.ResourceMemory: resource.MustParse("1Gi"),
									},
								},
							},
						},
					},
					Replicas: 5,
				},
			},
			clusterStatus: clusterv1alpha1.ClusterStatus{
				AvailableResources: map[string]v1.ResourceList{
					"nodeA": {
						"nvidia.com/mig-1g.5gb": resource.MustParse("4"),
						v1.ResourceCPU:          resource.MustParse("8000m"),
						v1.ResourceMemory:       resource.MustParse("32Gi"),
					},
				},
			},
			expected: false,
		},
		{
			name: "mig type mismatch - pod requests mig-1g.5gb but node has mig-2g.10gb",
			pods: []*PodRequest{
				{
					PodSpec: &v1.PodSpec{
						Containers: []v1.Container{
							{
								Resources: v1.ResourceRequirements{
									Limits: v1.ResourceList{
										"nvidia.com/mig-1g.5gb": resource.MustParse("1"),
									},
									Requests: v1.ResourceList{
										v1.ResourceCPU:    resource.MustParse("500m"),
										v1.ResourceMemory: resource.MustParse("1Gi"),
									},
								},
							},
						},
					},
					Replicas: 1,
				},
			},
			clusterStatus: clusterv1alpha1.ClusterStatus{
				AvailableResources: map[string]v1.ResourceList{
					"nodeA": {
						"nvidia.com/mig-2g.10gb": resource.MustParse("4"),
						v1.ResourceCPU:           resource.MustParse("8000m"),
						v1.ResourceMemory:        resource.MustParse("32Gi"),
					},
				},
			},
			expected: false,
		},
		{
			name: "pod requesting two different mig types fits on node with both",
			pods: []*PodRequest{
				{
					PodSpec: &v1.PodSpec{
						Containers: []v1.Container{
							{
								Resources: v1.ResourceRequirements{
									Limits: v1.ResourceList{
										"nvidia.com/mig-1g.5gb":  resource.MustParse("1"),
										"nvidia.com/mig-2g.10gb": resource.MustParse("1"),
									},
									Requests: v1.ResourceList{
										v1.ResourceCPU:    resource.MustParse("1000m"),
										v1.ResourceMemory: resource.MustParse("2Gi"),
									},
								},
							},
						},
					},
					Replicas: 1,
				},
			},
			clusterStatus: clusterv1alpha1.ClusterStatus{
				AvailableResources: map[string]v1.ResourceList{
					"nodeA": {
						"nvidia.com/mig-1g.5gb":  resource.MustParse("2"),
						"nvidia.com/mig-2g.10gb": resource.MustParse("2"),
						v1.ResourceCPU:           resource.MustParse("8000m"),
						v1.ResourceMemory:        resource.MustParse("32Gi"),
					},
				},
			},
			expected: true,
		},
		{
			name: "pod requesting two mig types but node only has one type",
			pods: []*PodRequest{
				{
					PodSpec: &v1.PodSpec{
						Containers: []v1.Container{
							{
								Resources: v1.ResourceRequirements{
									Limits: v1.ResourceList{
										"nvidia.com/mig-1g.5gb":  resource.MustParse("1"),
										"nvidia.com/mig-2g.10gb": resource.MustParse("1"),
									},
									Requests: v1.ResourceList{
										v1.ResourceCPU:    resource.MustParse("1000m"),
										v1.ResourceMemory: resource.MustParse("2Gi"),
									},
								},
							},
						},
					},
					Replicas: 1,
				},
			},
			clusterStatus: clusterv1alpha1.ClusterStatus{
				AvailableResources: map[string]v1.ResourceList{
					"nodeA": {
						"nvidia.com/mig-1g.5gb": resource.MustParse("4"),
						v1.ResourceCPU:          resource.MustParse("8000m"),
						v1.ResourceMemory:       resource.MustParse("32Gi"),
					},
				},
			},
			expected: false,
		},
		{
			name: "node has multiple mig types but pod requests only one",
			pods: []*PodRequest{
				{
					PodSpec: &v1.PodSpec{
						Containers: []v1.Container{
							{
								Resources: v1.ResourceRequirements{
									Limits: v1.ResourceList{
										"nvidia.com/mig-2g.10gb": resource.MustParse("1"),
									},
									Requests: v1.ResourceList{
										v1.ResourceCPU:    resource.MustParse("500m"),
										v1.ResourceMemory: resource.MustParse("1Gi"),
									},
								},
							},
						},
					},
					Replicas: 1,
				},
			},
			clusterStatus: clusterv1alpha1.ClusterStatus{
				AvailableResources: map[string]v1.ResourceList{
					"nodeA": {
						"nvidia.com/mig-1g.5gb":  resource.MustParse("4"),
						"nvidia.com/mig-2g.10gb": resource.MustParse("2"),
						v1.ResourceCPU:           resource.MustParse("8000m"),
						v1.ResourceMemory:        resource.MustParse("32Gi"),
					},
				},
			},
			expected: true,
		},
		{
			name: "mig pod with nodeSelector fits on matching labeled node",
			pods: []*PodRequest{
				{
					PodSpec: &v1.PodSpec{
						NodeSelector: map[string]string{"nvidia.com/gpu.product": "A100-SXM4-40GB-MIG-1g.5gb"},
						Containers: []v1.Container{
							{
								Resources: v1.ResourceRequirements{
									Limits: v1.ResourceList{
										"nvidia.com/mig-1g.5gb": resource.MustParse("1"),
									},
									Requests: v1.ResourceList{
										v1.ResourceCPU:    resource.MustParse("500m"),
										v1.ResourceMemory: resource.MustParse("1Gi"),
									},
								},
							},
						},
					},
					Replicas: 1,
				},
			},
			clusterStatus: clusterv1alpha1.ClusterStatus{
				AvailableResources: map[string]v1.ResourceList{
					"nodeA": {
						"nvidia.com/mig-1g.5gb": resource.MustParse("4"),
						v1.ResourceCPU:          resource.MustParse("8000m"),
						v1.ResourceMemory:       resource.MustParse("32Gi"),
					},
					"nodeB": {
						"nvidia.com/mig-1g.5gb": resource.MustParse("4"),
						v1.ResourceCPU:          resource.MustParse("8000m"),
						v1.ResourceMemory:       resource.MustParse("32Gi"),
					},
				},
				NodeLabels: map[string]map[string]string{
					"nodeA": {"nvidia.com/gpu.product": "A100-SXM4-40GB-MIG-1g.5gb"},
				},
			},
			expected: true,
		},
		{
			name: "mig pod with nodeSelector does not fit when no node has matching label",
			pods: []*PodRequest{
				{
					PodSpec: &v1.PodSpec{
						NodeSelector: map[string]string{"nvidia.com/gpu.product": "A100-SXM4-40GB-MIG-1g.5gb"},
						Containers: []v1.Container{
							{
								Resources: v1.ResourceRequirements{
									Limits: v1.ResourceList{
										"nvidia.com/mig-1g.5gb": resource.MustParse("1"),
									},
									Requests: v1.ResourceList{
										v1.ResourceCPU:    resource.MustParse("500m"),
										v1.ResourceMemory: resource.MustParse("1Gi"),
									},
								},
							},
						},
					},
					Replicas: 1,
				},
			},
			clusterStatus: clusterv1alpha1.ClusterStatus{
				AvailableResources: map[string]v1.ResourceList{
					"nodeA": {
						"nvidia.com/mig-1g.5gb": resource.MustParse("4"),
						v1.ResourceCPU:          resource.MustParse("8000m"),
						v1.ResourceMemory:       resource.MustParse("32Gi"),
					},
				},
			},
			expected: false,
		},
		{
			name: "two replicas of one amd gpu pod and 2 one amd gpu hosts",
			pods: []*PodRequest{
				{
					PodSpec: &v1.PodSpec{
						Containers: []v1.Container{
							{
								Resources: v1.ResourceRequirements{
									Limits: v1.ResourceList{
										kubernetes.AmdGPULabel: resource.MustParse("1"),
									},
									Requests: v1.ResourceList{
										v1.ResourceCPU:    resource.MustParse("2048m"),
										v1.ResourceMemory: resource.MustParse("4Gi"),
									},
								},
							},
						},
					},
					Replicas: 2,
				},
			},
			clusterStatus: clusterv1alpha1.ClusterStatus{
				AvailableResources: map[string]v1.ResourceList{
					"nodeA": {
						kubernetes.AmdGPULabel: resource.MustParse("1"),
						v1.ResourceCPU:         resource.MustParse("5000m"),
						v1.ResourceMemory:      resource.MustParse("16Gi"),
					},
					"nodeB": {
						kubernetes.AmdGPULabel: resource.MustParse("1"),
						v1.ResourceCPU:         resource.MustParse("5000Mi"),
						v1.ResourceMemory:      resource.MustParse("16Gi"),
					},
				},
			},
			expected: true,
		},
		{
			name: "DRA one replica pod with GPU resourceClaimTemplate and cluster with available GPU slice which can hold one replica",
			pods: []*PodRequest{
				{
					PodSpec: &v1.PodSpec{
						Containers: []v1.Container{
							{
								Resources: v1.ResourceRequirements{
									Limits:   v1.ResourceList{},
									Requests: v1.ResourceList{},
								},
							},
						},
					},
					Replicas: 1,
					Claims: &PodClaims{
						ResClaimTemplates: []resourcev1.ResourceClaimTemplate{
							{Spec: resourcev1.ResourceClaimTemplateSpec{
								Spec: resourcev1.ResourceClaimSpec{
									Devices: resourcev1.DeviceClaim{Requests: []resourcev1.DeviceRequest{
										{Exactly: &resourcev1.ExactDeviceRequest{
											DeviceClassName: "gpu.nvidia.com",
											AllocationMode:  "ExactCount",
											Count:           1,
										}}}}},
							},
							},
						},
					},
				},
			},
			clusterStatus: clusterv1alpha1.ClusterStatus{
				AvailableResources: map[string]v1.ResourceList{
					"nodeA": {
						v1.ResourceCPU:    resource.MustParse("2.5"),
						v1.ResourceMemory: resource.MustParse("1.5Gi"),
					},
					"nodeB": {
						v1.ResourceCPU:    resource.MustParse("2.5"),
						v1.ResourceMemory: resource.MustParse("1.5Gi"),
					},
				},
				AvailableResourceSlicesSpecs: map[string]map[string]resourcev1.ResourceSliceSpec{
					"nodeA": {"gpu.nvidia.com": resourcev1.ResourceSliceSpec{
						Driver:   "gpu.nvidia.com",
						NodeName: ptr.To("aks-gpudrat4-15141289-vmss000000"),
						Pool: resourcev1.ResourcePool{
							Name:               "aks-gpudrat4-15141289-vmss000000",
							Generation:         1,
							ResourceSliceCount: 1,
						},
						Devices: []resourcev1.Device{{
							Name: "gpu-0",
							Attributes: map[resourcev1.QualifiedName]resourcev1.DeviceAttribute{
								"type": {StringValue: ptr.To("gpu")},
							},
						}},
					},
					},
				}},
			expected: true,
		},
		{
			name: "DRA one replica pod with GPU resourceClaimTemplate and cluster without available GPU slice which can hold one replica",
			pods: []*PodRequest{
				{
					PodSpec: &v1.PodSpec{
						Containers: []v1.Container{
							{
								Resources: v1.ResourceRequirements{
									Limits:   v1.ResourceList{},
									Requests: v1.ResourceList{},
								},
							},
						},
					},
					Replicas: 1,
					Claims: &PodClaims{
						ResClaimTemplates: []resourcev1.ResourceClaimTemplate{
							{Spec: resourcev1.ResourceClaimTemplateSpec{
								Spec: resourcev1.ResourceClaimSpec{
									Devices: resourcev1.DeviceClaim{Requests: []resourcev1.DeviceRequest{
										{Exactly: &resourcev1.ExactDeviceRequest{
											DeviceClassName: "gpu.nvidia.com",
											AllocationMode:  "ExactCount",
											Count:           1,
										}}}}},
							},
							},
						},
					},
				},
			},
			clusterStatus: clusterv1alpha1.ClusterStatus{
				AvailableResources: map[string]v1.ResourceList{
					"nodeA": {
						v1.ResourceCPU:    resource.MustParse("2.5"),
						v1.ResourceMemory: resource.MustParse("1.5Gi"),
					},
					"nodeB": {
						v1.ResourceCPU:    resource.MustParse("2.5"),
						v1.ResourceMemory: resource.MustParse("1.5Gi"),
					},
				},
			},
			expected: false,
		},
		{
			name: "DRA two replica pod with GPU resourceClaimTemplate and cluster with available GPU slice which can hold only one replica",
			pods: []*PodRequest{
				{
					PodSpec: &v1.PodSpec{
						Containers: []v1.Container{
							{
								Resources: v1.ResourceRequirements{
									Limits:   v1.ResourceList{},
									Requests: v1.ResourceList{},
								},
							},
						},
					},
					Replicas: 2,
					Claims: &PodClaims{
						ResClaimTemplates: []resourcev1.ResourceClaimTemplate{
							{Spec: resourcev1.ResourceClaimTemplateSpec{
								Spec: resourcev1.ResourceClaimSpec{
									Devices: resourcev1.DeviceClaim{Requests: []resourcev1.DeviceRequest{
										{Exactly: &resourcev1.ExactDeviceRequest{
											DeviceClassName: "gpu.nvidia.com",
											AllocationMode:  "ExactCount",
											Count:           1,
										}}}}},
							},
							},
						},
					},
				},
			},
			clusterStatus: clusterv1alpha1.ClusterStatus{
				AvailableResources: map[string]v1.ResourceList{
					"nodeA": {
						v1.ResourceCPU:    resource.MustParse("2.5"),
						v1.ResourceMemory: resource.MustParse("1.5Gi"),
					},
					"nodeB": {
						v1.ResourceCPU:    resource.MustParse("2.5"),
						v1.ResourceMemory: resource.MustParse("1.5Gi"),
					},
				},
				AvailableResourceSlicesSpecs: map[string]map[string]resourcev1.ResourceSliceSpec{
					"nodeA": {"gpu.nvidia.com": resourcev1.ResourceSliceSpec{
						Driver:   "gpu.nvidia.com",
						NodeName: ptr.To("aks-gpudrat4-15141289-vmss000000"),
						Pool: resourcev1.ResourcePool{
							Name:               "aks-gpudrat4-15141289-vmss000000",
							Generation:         1,
							ResourceSliceCount: 1,
						},
						Devices: []resourcev1.Device{{
							Name: "gpu-0",
							Attributes: map[resourcev1.QualifiedName]resourcev1.DeviceAttribute{
								"type": {StringValue: ptr.To("gpu")},
							},
						}},
					},
					},
				}},
			expected: false,
		},
		{
			name: "DRA two replica pod with GPU resourceClaimTemplate and cluster with 2 available GPU slices",
			pods: []*PodRequest{
				{
					PodSpec: &v1.PodSpec{
						Containers: []v1.Container{
							{
								Resources: v1.ResourceRequirements{
									Limits:   v1.ResourceList{},
									Requests: v1.ResourceList{},
								},
							},
						},
					},
					Replicas: 2,
					Claims: &PodClaims{
						ResClaimTemplates: []resourcev1.ResourceClaimTemplate{
							{Spec: resourcev1.ResourceClaimTemplateSpec{
								Spec: resourcev1.ResourceClaimSpec{
									Devices: resourcev1.DeviceClaim{Requests: []resourcev1.DeviceRequest{
										{Exactly: &resourcev1.ExactDeviceRequest{
											DeviceClassName: "gpu.nvidia.com",
											AllocationMode:  "ExactCount",
											Count:           1,
										}}}}},
							},
							},
						},
					},
				},
			},
			clusterStatus: clusterv1alpha1.ClusterStatus{
				AvailableResources: map[string]v1.ResourceList{
					"nodeA": {
						v1.ResourceCPU:    resource.MustParse("2.5"),
						v1.ResourceMemory: resource.MustParse("1.5Gi"),
					},
					"nodeB": {
						v1.ResourceCPU:    resource.MustParse("2.5"),
						v1.ResourceMemory: resource.MustParse("1.5Gi"),
					},
				},
				AvailableResourceSlicesSpecs: map[string]map[string]resourcev1.ResourceSliceSpec{
					"nodeA": {"gpu.nvidia.com": resourcev1.ResourceSliceSpec{
						Driver:   "gpu.nvidia.com",
						NodeName: ptr.To("aks-gpudrat4-15141289-vmss000000"),
						Pool: resourcev1.ResourcePool{
							Name:               "aks-gpudrat4-15141289-vmss000000",
							Generation:         1,
							ResourceSliceCount: 1,
						},
						Devices: []resourcev1.Device{
							{
								Name: "gpu-0",
								Attributes: map[resourcev1.QualifiedName]resourcev1.DeviceAttribute{
									"type": {StringValue: ptr.To("gpu")},
								},
							},
							{
								Name: "gpu-1",
								Attributes: map[resourcev1.QualifiedName]resourcev1.DeviceAttribute{
									"type": {StringValue: ptr.To("gpu")},
								},
							},
						},
					},
					},
				}},
			expected: true,
		},
		{
			name: "DRA one replica pod with GPU resourceClaimTemplate with selector and cluster with available GPU slice which can hold one replica",
			pods: []*PodRequest{
				{
					PodSpec: &v1.PodSpec{
						Containers: []v1.Container{
							{
								Resources: v1.ResourceRequirements{
									Limits:   v1.ResourceList{},
									Requests: v1.ResourceList{},
								},
							},
						},
					},
					Replicas: 1,
					Claims: &PodClaims{
						ResClaimTemplates: []resourcev1.ResourceClaimTemplate{
							{Spec: resourcev1.ResourceClaimTemplateSpec{
								Spec: resourcev1.ResourceClaimSpec{
									Devices: resourcev1.DeviceClaim{Requests: []resourcev1.DeviceRequest{
										{Exactly: &resourcev1.ExactDeviceRequest{
											DeviceClassName: "gpu.nvidia.com",
											AllocationMode:  "ExactCount",
											Count:           1,
											Selectors: []resourcev1.DeviceSelector{
												{CEL: &resourcev1.CELDeviceSelector{
													Expression: "device.attributes[\"gpu.nvidia.com\"].productName == \"Tesla T4\""}},
											},
										}}}}},
							},
							},
						},
					},
				},
			},
			clusterStatus: clusterv1alpha1.ClusterStatus{
				AvailableResources: map[string]v1.ResourceList{
					"nodeA": {
						v1.ResourceCPU:    resource.MustParse("2.5"),
						v1.ResourceMemory: resource.MustParse("1.5Gi"),
					},
					"nodeB": {
						v1.ResourceCPU:    resource.MustParse("2.5"),
						v1.ResourceMemory: resource.MustParse("1.5Gi"),
					},
				},
				AvailableResourceSlicesSpecs: map[string]map[string]resourcev1.ResourceSliceSpec{
					"nodeA": {"gpu.nvidia.com": resourcev1.ResourceSliceSpec{
						Driver:   "gpu.nvidia.com",
						NodeName: ptr.To("aks-gpudrat4-15141289-vmss000000"),
						Pool: resourcev1.ResourcePool{
							Name:               "aks-gpudrat4-15141289-vmss000000",
							Generation:         1,
							ResourceSliceCount: 1,
						},
						Devices: []resourcev1.Device{{
							Name: "gpu-0",
							Attributes: map[resourcev1.QualifiedName]resourcev1.DeviceAttribute{
								"type":        {StringValue: ptr.To("gpu")},
								"productName": {StringValue: ptr.To("Tesla T4")},
							},
						}},
					},
					},
				}},
			expected: true,
		},
		{
			name: "DRA one replica pod with GPU resourceClaimTemplate with first available and selector and cluster with available GPU slice which can hold one replica",
			pods: []*PodRequest{
				{
					PodSpec: &v1.PodSpec{
						Containers: []v1.Container{
							{
								Resources: v1.ResourceRequirements{
									Limits:   v1.ResourceList{},
									Requests: v1.ResourceList{},
								},
							},
						},
					},
					Replicas: 1,
					Claims: &PodClaims{
						ResClaimTemplates: []resourcev1.ResourceClaimTemplate{
							{Spec: resourcev1.ResourceClaimTemplateSpec{
								Spec: resourcev1.ResourceClaimSpec{
									Devices: resourcev1.DeviceClaim{Requests: []resourcev1.DeviceRequest{
										{FirstAvailable: []resourcev1.DeviceSubRequest{
											{
												DeviceClassName: "gpu.nvidia.com",
												AllocationMode:  "ExactCount",
												Count:           1,
												Selectors: []resourcev1.DeviceSelector{
													{CEL: &resourcev1.CELDeviceSelector{
														Expression: "device.attributes[\"gpu.nvidia.com\"].productName == \"NVIDIA L4\""}},
												},
											},
											{
												DeviceClassName: "gpu.nvidia.com",
												AllocationMode:  "ExactCount",
												Count:           1,
												Selectors: []resourcev1.DeviceSelector{
													{CEL: &resourcev1.CELDeviceSelector{
														Expression: "device.attributes[\"gpu.nvidia.com\"].productName == \"Tesla T4\""}},
												},
											},
										}}}}},
							},
							},
						},
					},
				},
			},
			clusterStatus: clusterv1alpha1.ClusterStatus{
				AvailableResources: map[string]v1.ResourceList{
					"nodeA": {
						v1.ResourceCPU:    resource.MustParse("2.5"),
						v1.ResourceMemory: resource.MustParse("1.5Gi"),
					},
					"nodeB": {
						v1.ResourceCPU:    resource.MustParse("2.5"),
						v1.ResourceMemory: resource.MustParse("1.5Gi"),
					},
				},
				AvailableResourceSlicesSpecs: map[string]map[string]resourcev1.ResourceSliceSpec{
					"nodeA": {"gpu.nvidia.com": resourcev1.ResourceSliceSpec{
						Driver:   "gpu.nvidia.com",
						NodeName: ptr.To("aks-gpudrat4-15141289-vmss000000"),
						Pool: resourcev1.ResourcePool{
							Name:               "aks-gpudrat4-15141289-vmss000000",
							Generation:         1,
							ResourceSliceCount: 1,
						},
						Devices: []resourcev1.Device{{
							Name: "gpu-0",
							Attributes: map[resourcev1.QualifiedName]resourcev1.DeviceAttribute{
								"type":        {StringValue: ptr.To("gpu")},
								"productName": {StringValue: ptr.To("Tesla T4")},
							},
						}},
					},
					},
				}},
			expected: true,
		},
		{
			name: "DRA one replica pod with GPU resourceClaimTemplate with capacity selector and cluster with available GPU slice which can hold one replica",
			pods: []*PodRequest{
				{
					PodSpec: &v1.PodSpec{
						Containers: []v1.Container{
							{
								Resources: v1.ResourceRequirements{
									Limits:   v1.ResourceList{},
									Requests: v1.ResourceList{},
								},
							},
						},
					},
					Replicas: 1,
					Claims: &PodClaims{
						ResClaimTemplates: []resourcev1.ResourceClaimTemplate{
							{Spec: resourcev1.ResourceClaimTemplateSpec{
								Spec: resourcev1.ResourceClaimSpec{
									Devices: resourcev1.DeviceClaim{Requests: []resourcev1.DeviceRequest{
										{Exactly: &resourcev1.ExactDeviceRequest{
											DeviceClassName: "gpu.nvidia.com",
											AllocationMode:  "ExactCount",
											Count:           1,
											Selectors: []resourcev1.DeviceSelector{
												{CEL: &resourcev1.CELDeviceSelector{
													Expression: "device.capacity[\"gpu.nvidia.com\"].memory.isGreaterThan(quantity(\"10Gi\"))"}},
												{CEL: &resourcev1.CELDeviceSelector{
													Expression: "device.capacity[\"gpu.nvidia.com\"].memory.compareTo(quantity(\"10Gi\")) >= 0"}},
											},
										}}}}},
							},
							},
						},
					},
				},
			},
			clusterStatus: clusterv1alpha1.ClusterStatus{
				AvailableResources: map[string]v1.ResourceList{
					"nodeA": {
						v1.ResourceCPU:    resource.MustParse("2.5"),
						v1.ResourceMemory: resource.MustParse("1.5Gi"),
					},
					"nodeB": {
						v1.ResourceCPU:    resource.MustParse("2.5"),
						v1.ResourceMemory: resource.MustParse("1.5Gi"),
					},
				},
				AvailableResourceSlicesSpecs: map[string]map[string]resourcev1.ResourceSliceSpec{
					"nodeA": {"gpu.nvidia.com": resourcev1.ResourceSliceSpec{
						Driver:   "gpu.nvidia.com",
						NodeName: ptr.To("aks-gpudrat4-15141289-vmss000000"),
						Pool: resourcev1.ResourcePool{
							Name:               "aks-gpudrat4-15141289-vmss000000",
							Generation:         1,
							ResourceSliceCount: 1,
						},
						Devices: []resourcev1.Device{{
							Name: "gpu-0",
							Capacity: map[resourcev1.QualifiedName]resourcev1.DeviceCapacity{
								"memory": {Value: resource.MustParse("15Gi")},
							},
							Attributes: map[resourcev1.QualifiedName]resourcev1.DeviceAttribute{
								"type":        {StringValue: ptr.To("gpu")},
								"productName": {StringValue: ptr.To("Tesla T4")},
							},
						}},
					},
					},
				}},
			expected: true,
		},
		{
			name: "DRA one replica pod with GPU resourceClaimTemplate with capacity selector and cluster with available GPU slice which cannot hold one replica",
			pods: []*PodRequest{
				{
					PodSpec: &v1.PodSpec{
						Containers: []v1.Container{
							{
								Resources: v1.ResourceRequirements{
									Limits:   v1.ResourceList{},
									Requests: v1.ResourceList{},
								},
							},
						},
					},
					Replicas: 1,
					Claims: &PodClaims{
						ResClaimTemplates: []resourcev1.ResourceClaimTemplate{
							{Spec: resourcev1.ResourceClaimTemplateSpec{
								Spec: resourcev1.ResourceClaimSpec{
									Devices: resourcev1.DeviceClaim{Requests: []resourcev1.DeviceRequest{
										{Exactly: &resourcev1.ExactDeviceRequest{
											DeviceClassName: "gpu.nvidia.com",
											AllocationMode:  "ExactCount",
											Count:           1,
											Selectors: []resourcev1.DeviceSelector{
												{CEL: &resourcev1.CELDeviceSelector{
													Expression: "device.capacity[\"gpu.nvidia.com\"].memory.isGreaterThan(quantity(\"20Gi\"))"}},
												{CEL: &resourcev1.CELDeviceSelector{
													Expression: "device.capacity[\"gpu.nvidia.com\"].memory.compareTo(quantity(\"20Gi\")) >= 0"}},
											},
										}}}}},
							},
							},
						},
					},
				},
			},
			clusterStatus: clusterv1alpha1.ClusterStatus{
				AvailableResources: map[string]v1.ResourceList{
					"nodeA": {
						v1.ResourceCPU:    resource.MustParse("2.5"),
						v1.ResourceMemory: resource.MustParse("1.5Gi"),
					},
					"nodeB": {
						v1.ResourceCPU:    resource.MustParse("2.5"),
						v1.ResourceMemory: resource.MustParse("1.5Gi"),
					},
				},
				AvailableResourceSlicesSpecs: map[string]map[string]resourcev1.ResourceSliceSpec{
					"nodeA": {"gpu.nvidia.com": resourcev1.ResourceSliceSpec{
						Driver:   "gpu.nvidia.com",
						NodeName: ptr.To("aks-gpudrat4-15141289-vmss000000"),
						Pool: resourcev1.ResourcePool{
							Name:               "aks-gpudrat4-15141289-vmss000000",
							Generation:         1,
							ResourceSliceCount: 1,
						},
						Devices: []resourcev1.Device{{
							Name: "gpu-0",
							Capacity: map[resourcev1.QualifiedName]resourcev1.DeviceCapacity{
								"memory": {Value: resource.MustParse("15Gi")},
							},
							Attributes: map[resourcev1.QualifiedName]resourcev1.DeviceAttribute{
								"type":        {StringValue: ptr.To("gpu")},
								"productName": {StringValue: ptr.To("Tesla T4")},
							},
						}},
					},
					},
				}},
			expected: false,
		},
		{
			name: "DRA one replica pod with GPU resourceClaimTemplate with mig device class and cluster with available mig GPU slice",
			pods: []*PodRequest{
				{
					PodSpec: &v1.PodSpec{
						Containers: []v1.Container{
							{
								Resources: v1.ResourceRequirements{
									Limits:   v1.ResourceList{},
									Requests: v1.ResourceList{},
								},
							},
						},
					},
					Replicas: 1,
					Claims: &PodClaims{
						ResClaimTemplates: []resourcev1.ResourceClaimTemplate{
							{Spec: resourcev1.ResourceClaimTemplateSpec{
								Spec: resourcev1.ResourceClaimSpec{
									Devices: resourcev1.DeviceClaim{Requests: []resourcev1.DeviceRequest{
										{Exactly: &resourcev1.ExactDeviceRequest{
											DeviceClassName: "mig.nvidia.com",
											AllocationMode:  "ExactCount",
											Count:           1,
										}}}}},
							},
							},
						},
					},
				},
			},
			clusterStatus: clusterv1alpha1.ClusterStatus{
				AvailableResources: map[string]v1.ResourceList{
					"nodeA": {
						v1.ResourceCPU:    resource.MustParse("2.5"),
						v1.ResourceMemory: resource.MustParse("1.5Gi"),
					},
					"nodeB": {
						v1.ResourceCPU:    resource.MustParse("2.5"),
						v1.ResourceMemory: resource.MustParse("1.5Gi"),
					},
				},
				AvailableResourceSlicesSpecs: map[string]map[string]resourcev1.ResourceSliceSpec{
					"nodeA": {"gpu.nvidia.com": resourcev1.ResourceSliceSpec{
						Driver:   "gpu.nvidia.com",
						NodeName: ptr.To("aks-gpudrat4-15141289-vmss000000"),
						Pool: resourcev1.ResourcePool{
							Name:               "aks-gpudrat4-15141289-vmss000000",
							Generation:         1,
							ResourceSliceCount: 1,
						},
						Devices: []resourcev1.Device{{
							Name: "gpu-0",
							Attributes: map[resourcev1.QualifiedName]resourcev1.DeviceAttribute{
								"type": {StringValue: ptr.To("mig")},
							},
						}},
					},
					},
				}},
			expected: false,
		},
		{
			name: "DRA two replica pod with GPU resourceClaimTemplate with mig device class and cluster w/insufficient mig GPU slices",
			pods: []*PodRequest{
				{
					PodSpec: &v1.PodSpec{
						Containers: []v1.Container{
							{
								Resources: v1.ResourceRequirements{
									Limits:   v1.ResourceList{},
									Requests: v1.ResourceList{},
								},
							},
						},
					},
					Replicas: 2,
					Claims: &PodClaims{
						ResClaimTemplates: []resourcev1.ResourceClaimTemplate{
							{Spec: resourcev1.ResourceClaimTemplateSpec{
								Spec: resourcev1.ResourceClaimSpec{
									Devices: resourcev1.DeviceClaim{Requests: []resourcev1.DeviceRequest{
										{Exactly: &resourcev1.ExactDeviceRequest{
											DeviceClassName: "mig.nvidia.com",
											AllocationMode:  "ExactCount",
											Count:           1,
										}}}}},
							},
							},
						},
					},
				},
			},
			clusterStatus: clusterv1alpha1.ClusterStatus{
				AvailableResources: map[string]v1.ResourceList{
					"nodeA": {
						v1.ResourceCPU:    resource.MustParse("2.5"),
						v1.ResourceMemory: resource.MustParse("1.5Gi"),
					},
					"nodeB": {
						v1.ResourceCPU:    resource.MustParse("2.5"),
						v1.ResourceMemory: resource.MustParse("1.5Gi"),
					},
				},
				AvailableResourceSlicesSpecs: map[string]map[string]resourcev1.ResourceSliceSpec{
					"nodeA": {"gpu.nvidia.com": resourcev1.ResourceSliceSpec{
						Driver:   "gpu.nvidia.com",
						NodeName: ptr.To("aks-gpudrat4-15141289-vmss000000"),
						Pool: resourcev1.ResourcePool{
							Name:               "aks-gpudrat4-15141289-vmss000000",
							Generation:         1,
							ResourceSliceCount: 1,
						},
						Devices: []resourcev1.Device{{
							Name: "gpu-0",
							Attributes: map[resourcev1.QualifiedName]resourcev1.DeviceAttribute{
								"type": {StringValue: ptr.To("mig")},
							},
						}},
					},
					},
				}},
			expected: false,
		},
		{
			name: "DRA 2 replica pod with shared GPU resourceClaim and cluster with available GPU slice which can hold the resClaim",
			pods: []*PodRequest{
				{
					PodSpec: &v1.PodSpec{
						Containers: []v1.Container{
							{
								Resources: v1.ResourceRequirements{
									Limits:   v1.ResourceList{},
									Requests: v1.ResourceList{},
								},
							},
						},
					},
					Replicas: 2,
					Claims: &PodClaims{
						ResClaims: []resourcev1.ResourceClaim{{
							ObjectMeta: metav1.ObjectMeta{
								Namespace: "default",
								Name:      "myclaim",
							},
							Spec: resourcev1.ResourceClaimSpec{
								Devices: resourcev1.DeviceClaim{Requests: []resourcev1.DeviceRequest{
									{Exactly: &resourcev1.ExactDeviceRequest{
										DeviceClassName: "gpu.nvidia.com",
										AllocationMode:  "ExactCount",
										Count:           1,
									}}}}},
						},
						},
					},
				},
			},
			clusterStatus: clusterv1alpha1.ClusterStatus{
				AvailableResources: map[string]v1.ResourceList{
					"nodeA": {
						v1.ResourceCPU:    resource.MustParse("2.5"),
						v1.ResourceMemory: resource.MustParse("1.5Gi"),
					},
					"nodeB": {
						v1.ResourceCPU:    resource.MustParse("2.5"),
						v1.ResourceMemory: resource.MustParse("1.5Gi"),
					},
				},
				AvailableResourceSlicesSpecs: map[string]map[string]resourcev1.ResourceSliceSpec{
					"nodeA": {"gpu.nvidia.com": resourcev1.ResourceSliceSpec{
						Driver:   "gpu.nvidia.com",
						NodeName: ptr.To("aks-gpudrat4-15141289-vmss000000"),
						Pool: resourcev1.ResourcePool{
							Name:               "aks-gpudrat4-15141289-vmss000000",
							Generation:         1,
							ResourceSliceCount: 1,
						},
						Devices: []resourcev1.Device{{
							Name: "gpu-0",
							Attributes: map[resourcev1.QualifiedName]resourcev1.DeviceAttribute{
								"type": {StringValue: ptr.To("gpu")},
							},
						}},
					},
					},
				}},
			expected: true,
		},
		{
			name: "DRA 2 pods with different specs and shared GPU resourceClaim and cluster with available GPU slice which can hold the resClaim",
			pods: []*PodRequest{
				{
					PodSpec: &v1.PodSpec{
						Containers: []v1.Container{
							{
								Resources: v1.ResourceRequirements{
									Limits:   v1.ResourceList{},
									Requests: v1.ResourceList{},
								},
							},
						},
					},
					Replicas: 1,
					Claims: &PodClaims{
						ResClaims: []resourcev1.ResourceClaim{{
							ObjectMeta: metav1.ObjectMeta{
								Namespace: "default",
								Name:      "myclaim",
							},
							Spec: resourcev1.ResourceClaimSpec{
								Devices: resourcev1.DeviceClaim{Requests: []resourcev1.DeviceRequest{
									{Exactly: &resourcev1.ExactDeviceRequest{
										DeviceClassName: "gpu.nvidia.com",
										AllocationMode:  "ExactCount",
										Count:           1,
									}}}}},
						},
						},
					},
				},
				{
					PodSpec: &v1.PodSpec{
						Containers: []v1.Container{
							{
								Resources: v1.ResourceRequirements{
									Limits:   v1.ResourceList{},
									Requests: v1.ResourceList{},
								},
							},
						},
					},
					Replicas: 1,
					Claims: &PodClaims{
						ResClaims: []resourcev1.ResourceClaim{{
							ObjectMeta: metav1.ObjectMeta{
								Namespace: "default",
								Name:      "myclaim",
							},
							Spec: resourcev1.ResourceClaimSpec{
								Devices: resourcev1.DeviceClaim{Requests: []resourcev1.DeviceRequest{
									{Exactly: &resourcev1.ExactDeviceRequest{
										DeviceClassName: "gpu.nvidia.com",
										AllocationMode:  "ExactCount",
										Count:           1,
									}}}}},
						},
						},
					},
				},
			},
			clusterStatus: clusterv1alpha1.ClusterStatus{
				AvailableResources: map[string]v1.ResourceList{
					"nodeA": {
						v1.ResourceCPU:    resource.MustParse("2.5"),
						v1.ResourceMemory: resource.MustParse("1.5Gi"),
					},
					"nodeB": {
						v1.ResourceCPU:    resource.MustParse("2.5"),
						v1.ResourceMemory: resource.MustParse("1.5Gi"),
					},
				},
				AvailableResourceSlicesSpecs: map[string]map[string]resourcev1.ResourceSliceSpec{
					"nodeA": {"gpu.nvidia.com": resourcev1.ResourceSliceSpec{
						Driver:   "gpu.nvidia.com",
						NodeName: ptr.To("aks-gpudrat4-15141289-vmss000000"),
						Pool: resourcev1.ResourcePool{
							Name:               "aks-gpudrat4-15141289-vmss000000",
							Generation:         1,
							ResourceSliceCount: 1,
						},
						Devices: []resourcev1.Device{{
							Name: "gpu-0",
							Attributes: map[resourcev1.QualifiedName]resourcev1.DeviceAttribute{
								"type": {StringValue: ptr.To("gpu")},
							},
						}},
					},
					},
				}},
			expected: true,
		},
		{
			name: "DRA 2 pods each w/distinct GPU resourceClaim and cluster w/o sufficient GPU slices to hold both resClaims",
			pods: []*PodRequest{
				{
					PodSpec: &v1.PodSpec{
						Containers: []v1.Container{
							{
								Resources: v1.ResourceRequirements{
									Limits:   v1.ResourceList{},
									Requests: v1.ResourceList{},
								},
							},
						},
					},
					Replicas: 1,
					Claims: &PodClaims{
						ResClaims: []resourcev1.ResourceClaim{{
							ObjectMeta: metav1.ObjectMeta{
								Namespace: "default",
								Name:      "myclaim1",
							},
							Spec: resourcev1.ResourceClaimSpec{
								Devices: resourcev1.DeviceClaim{Requests: []resourcev1.DeviceRequest{
									{Exactly: &resourcev1.ExactDeviceRequest{
										DeviceClassName: "gpu.nvidia.com",
										AllocationMode:  "ExactCount",
										Count:           1,
									}}}}},
						},
						},
					},
				},
				{
					PodSpec: &v1.PodSpec{
						Containers: []v1.Container{
							{
								Resources: v1.ResourceRequirements{
									Limits:   v1.ResourceList{},
									Requests: v1.ResourceList{},
								},
							},
						},
					},
					Replicas: 1,
					Claims: &PodClaims{
						ResClaims: []resourcev1.ResourceClaim{{
							ObjectMeta: metav1.ObjectMeta{
								Namespace: "default",
								Name:      "myclaim2",
							},
							Spec: resourcev1.ResourceClaimSpec{
								Devices: resourcev1.DeviceClaim{Requests: []resourcev1.DeviceRequest{
									{Exactly: &resourcev1.ExactDeviceRequest{
										DeviceClassName: "gpu.nvidia.com",
										AllocationMode:  "ExactCount",
										Count:           1,
									}}}}},
						},
						},
					},
				},
			},
			clusterStatus: clusterv1alpha1.ClusterStatus{
				AvailableResources: map[string]v1.ResourceList{
					"nodeA": {
						v1.ResourceCPU:    resource.MustParse("2.5"),
						v1.ResourceMemory: resource.MustParse("1.5Gi"),
					},
					"nodeB": {
						v1.ResourceCPU:    resource.MustParse("2.5"),
						v1.ResourceMemory: resource.MustParse("1.5Gi"),
					},
				},
				AvailableResourceSlicesSpecs: map[string]map[string]resourcev1.ResourceSliceSpec{
					"nodeA": {"gpu.nvidia.com": resourcev1.ResourceSliceSpec{
						Driver:   "gpu.nvidia.com",
						NodeName: ptr.To("aks-gpudrat4-15141289-vmss000000"),
						Pool: resourcev1.ResourcePool{
							Name:               "aks-gpudrat4-15141289-vmss000000",
							Generation:         1,
							ResourceSliceCount: 1,
						},
						Devices: []resourcev1.Device{{
							Name: "gpu-0",
							Attributes: map[resourcev1.QualifiedName]resourcev1.DeviceAttribute{
								"type": {StringValue: ptr.To("gpu")},
							},
						}},
					},
					},
				}},
			expected: false,
		},
		{
			name: "DRA one replica pod with GPU resourceClaimTemplate with driverVersion selector and cluster with available GPU slice with compatible driver version",
			pods: []*PodRequest{
				{
					PodSpec: &v1.PodSpec{
						Containers: []v1.Container{
							{
								Resources: v1.ResourceRequirements{
									Limits:   v1.ResourceList{},
									Requests: v1.ResourceList{},
								},
							},
						},
					},
					Replicas: 1,
					Claims: &PodClaims{
						ResClaimTemplates: []resourcev1.ResourceClaimTemplate{
							{Spec: resourcev1.ResourceClaimTemplateSpec{
								Spec: resourcev1.ResourceClaimSpec{
									Devices: resourcev1.DeviceClaim{Requests: []resourcev1.DeviceRequest{
										{Exactly: &resourcev1.ExactDeviceRequest{
											DeviceClassName: "gpu.nvidia.com",
											AllocationMode:  "ExactCount",
											Count:           1,
											Selectors: []resourcev1.DeviceSelector{
												{CEL: &resourcev1.CELDeviceSelector{
													Expression: "device.attributes[\"gpu.nvidia.com\"].driverVersion.isGreaterThan(semver(\"550.127.8\"))"}},
											},
										}}}}},
							},
							},
						},
					},
				},
			},
			clusterStatus: clusterv1alpha1.ClusterStatus{
				AvailableResources: map[string]v1.ResourceList{
					"nodeA": {
						v1.ResourceCPU:    resource.MustParse("2.5"),
						v1.ResourceMemory: resource.MustParse("1.5Gi"),
					},
					"nodeB": {
						v1.ResourceCPU:    resource.MustParse("2.5"),
						v1.ResourceMemory: resource.MustParse("1.5Gi"),
					},
				},
				AvailableResourceSlicesSpecs: map[string]map[string]resourcev1.ResourceSliceSpec{
					"nodeA": {"gpu.nvidia.com": resourcev1.ResourceSliceSpec{
						Driver:   "gpu.nvidia.com",
						NodeName: ptr.To("aks-gpudrat4-15141289-vmss000000"),
						Pool: resourcev1.ResourcePool{
							Name:               "aks-gpudrat4-15141289-vmss000000",
							Generation:         1,
							ResourceSliceCount: 1,
						},
						Devices: []resourcev1.Device{{
							Name: "gpu-0",
							Attributes: map[resourcev1.QualifiedName]resourcev1.DeviceAttribute{
								"type":          {StringValue: ptr.To("gpu")},
								"driverVersion": {VersionValue: ptr.To("580.126.20")},
							},
						}},
					},
					},
				}},
			expected: true,
		},
		{
			name: "DRA one replica pod with GPU resourceClaimTemplate with driverVersion selector and cluster with available GPU slice with incompatible driver version",
			pods: []*PodRequest{
				{
					PodSpec: &v1.PodSpec{
						Containers: []v1.Container{
							{
								Resources: v1.ResourceRequirements{
									Limits:   v1.ResourceList{},
									Requests: v1.ResourceList{},
								},
							},
						},
					},
					Replicas: 1,
					Claims: &PodClaims{
						ResClaimTemplates: []resourcev1.ResourceClaimTemplate{
							{Spec: resourcev1.ResourceClaimTemplateSpec{
								Spec: resourcev1.ResourceClaimSpec{
									Devices: resourcev1.DeviceClaim{Requests: []resourcev1.DeviceRequest{
										{Exactly: &resourcev1.ExactDeviceRequest{
											DeviceClassName: "gpu.nvidia.com",
											AllocationMode:  "ExactCount",
											Count:           1,
											Selectors: []resourcev1.DeviceSelector{
												{CEL: &resourcev1.CELDeviceSelector{
													Expression: "device.attributes[\"gpu.nvidia.com\"].driverVersion.isGreaterThan(semver(\"550.127.8\"))"}},
											},
										}}}}},
							},
							},
						},
					},
				},
			},
			clusterStatus: clusterv1alpha1.ClusterStatus{
				AvailableResources: map[string]v1.ResourceList{
					"nodeA": {
						v1.ResourceCPU:    resource.MustParse("2.5"),
						v1.ResourceMemory: resource.MustParse("1.5Gi"),
					},
					"nodeB": {
						v1.ResourceCPU:    resource.MustParse("2.5"),
						v1.ResourceMemory: resource.MustParse("1.5Gi"),
					},
				},
				AvailableResourceSlicesSpecs: map[string]map[string]resourcev1.ResourceSliceSpec{
					"nodeA": {"gpu.nvidia.com": resourcev1.ResourceSliceSpec{
						Driver:   "gpu.nvidia.com",
						NodeName: ptr.To("aks-gpudrat4-15141289-vmss000000"),
						Pool: resourcev1.ResourcePool{
							Name:               "aks-gpudrat4-15141289-vmss000000",
							Generation:         1,
							ResourceSliceCount: 1,
						},
						Devices: []resourcev1.Device{{
							Name: "gpu-0",
							Attributes: map[resourcev1.QualifiedName]resourcev1.DeviceAttribute{
								"type":          {StringValue: ptr.To("gpu")},
								"driverVersion": {VersionValue: ptr.To("549.126.20")},
							},
						}},
					},
					},
				}},
			expected: false,
		},
		{
			name: "DRA 2 pods w/pod w/pod 2 having GPU resourceClaim and node 1 having resource slice; w/o sorting pods, placement will fail",
			pods: []*PodRequest{
				{
					PodSpec: &v1.PodSpec{
						Containers: []v1.Container{
							{
								Resources: v1.ResourceRequirements{
									Limits: v1.ResourceList{},
									Requests: v1.ResourceList{
										v1.ResourceCPU:    resource.MustParse("2"),
										v1.ResourceMemory: resource.MustParse("1Gi"),
									},
								},
							},
						},
					},
					Replicas: 1,
				},
				{
					PodSpec: &v1.PodSpec{
						Containers: []v1.Container{
							{
								Resources: v1.ResourceRequirements{
									Limits: v1.ResourceList{},
									Requests: v1.ResourceList{
										v1.ResourceCPU:    resource.MustParse("2"),
										v1.ResourceMemory: resource.MustParse("1Gi"),
									},
								},
							},
						},
					},
					Replicas: 1,
					Claims: &PodClaims{
						ResClaims: []resourcev1.ResourceClaim{{
							ObjectMeta: metav1.ObjectMeta{
								Namespace: "default",
								Name:      "myclaim2",
							},
							Spec: resourcev1.ResourceClaimSpec{
								Devices: resourcev1.DeviceClaim{Requests: []resourcev1.DeviceRequest{
									{Exactly: &resourcev1.ExactDeviceRequest{
										DeviceClassName: "gpu.nvidia.com",
										AllocationMode:  "ExactCount",
										Count:           1,
									}}}}},
						},
						},
					},
				},
			},
			clusterStatus: clusterv1alpha1.ClusterStatus{
				AvailableResources: map[string]v1.ResourceList{
					"nodeA": {
						v1.ResourceCPU:    resource.MustParse("2.5"),
						v1.ResourceMemory: resource.MustParse("1.5Gi"),
					},
					"nodeB": {
						v1.ResourceCPU:    resource.MustParse("2.5"),
						v1.ResourceMemory: resource.MustParse("1.5Gi"),
					},
				},
				AvailableResourceSlicesSpecs: map[string]map[string]resourcev1.ResourceSliceSpec{
					"nodeA": {"gpu.nvidia.com": resourcev1.ResourceSliceSpec{
						Driver:   "gpu.nvidia.com",
						NodeName: ptr.To("aks-gpudrat4-15141289-vmss000000"),
						Pool: resourcev1.ResourcePool{
							Name:               "aks-gpudrat4-15141289-vmss000000",
							Generation:         1,
							ResourceSliceCount: 1,
						},
						Devices: []resourcev1.Device{{
							Name: "gpu-0",
							Attributes: map[resourcev1.QualifiedName]resourcev1.DeviceAttribute{
								"type": {StringValue: ptr.To("gpu")},
							},
						}},
					},
					},
				}},
			expected: true,
		},
		{
			name: "DRA two separate pods each with two resourceClaimTemplates requesting 1 GPU each, node has 2 GPUs — second pod must not fit",
			pods: []*PodRequest{
				{
					Name: "owner:pod1:default",
					PodSpec: &v1.PodSpec{
						Containers: []v1.Container{
							{
								Resources: v1.ResourceRequirements{
									Limits:   v1.ResourceList{},
									Requests: v1.ResourceList{},
								},
							},
						},
					},
					Replicas: 1,
					Claims: &PodClaims{
						ResClaimTemplates: []resourcev1.ResourceClaimTemplate{
							{Spec: resourcev1.ResourceClaimTemplateSpec{
								Spec: resourcev1.ResourceClaimSpec{
									Devices: resourcev1.DeviceClaim{Requests: []resourcev1.DeviceRequest{
										{Exactly: &resourcev1.ExactDeviceRequest{
											DeviceClassName: "gpu.nvidia.com",
											AllocationMode:  "ExactCount",
											Count:           1,
										}}}}},
							},
							},
							{Spec: resourcev1.ResourceClaimTemplateSpec{
								Spec: resourcev1.ResourceClaimSpec{
									Devices: resourcev1.DeviceClaim{Requests: []resourcev1.DeviceRequest{
										{Exactly: &resourcev1.ExactDeviceRequest{
											DeviceClassName: "gpu.nvidia.com",
											AllocationMode:  "ExactCount",
											Count:           1,
										}}}}},
							},
							},
						},
					},
				},
				{
					Name: "owner:pod2:default",
					PodSpec: &v1.PodSpec{
						Containers: []v1.Container{
							{
								Resources: v1.ResourceRequirements{
									Limits:   v1.ResourceList{},
									Requests: v1.ResourceList{},
								},
							},
						},
					},
					Replicas: 1,
					Claims: &PodClaims{
						ResClaimTemplates: []resourcev1.ResourceClaimTemplate{
							{Spec: resourcev1.ResourceClaimTemplateSpec{
								Spec: resourcev1.ResourceClaimSpec{
									Devices: resourcev1.DeviceClaim{Requests: []resourcev1.DeviceRequest{
										{Exactly: &resourcev1.ExactDeviceRequest{
											DeviceClassName: "gpu.nvidia.com",
											AllocationMode:  "ExactCount",
											Count:           1,
										}}}}},
							},
							},
							{Spec: resourcev1.ResourceClaimTemplateSpec{
								Spec: resourcev1.ResourceClaimSpec{
									Devices: resourcev1.DeviceClaim{Requests: []resourcev1.DeviceRequest{
										{Exactly: &resourcev1.ExactDeviceRequest{
											DeviceClassName: "gpu.nvidia.com",
											AllocationMode:  "ExactCount",
											Count:           1,
										}}}}},
							},
							},
						},
					},
				},
			},
			clusterStatus: clusterv1alpha1.ClusterStatus{
				AvailableResources: map[string]v1.ResourceList{
					"nodeA": {
						v1.ResourceCPU:    resource.MustParse("10"),
						v1.ResourceMemory: resource.MustParse("10Gi"),
					},
				},
				AvailableResourceSlicesSpecs: map[string]map[string]resourcev1.ResourceSliceSpec{
					"nodeA": {"gpu.nvidia.com": resourcev1.ResourceSliceSpec{
						Driver:   "gpu.nvidia.com",
						NodeName: ptr.To("nodeA"),
						Pool: resourcev1.ResourcePool{
							Name:               "nodeA",
							Generation:         1,
							ResourceSliceCount: 1,
						},
						Devices: []resourcev1.Device{
							{Name: "gpu-0", Attributes: map[resourcev1.QualifiedName]resourcev1.DeviceAttribute{
								"type": {StringValue: ptr.To("gpu")},
							}},
							{Name: "gpu-1", Attributes: map[resourcev1.QualifiedName]resourcev1.DeviceAttribute{
								"type": {StringValue: ptr.To("gpu")},
							}},
						},
					},
					},
				}},
			expected: false,
		},
		{
			name: "DRA one replica pod with GPU resourceClaimTemplate requesting 2 GPUs w/matchAttribute constraint and cluster where both GPUs share the same NVLink domain",
			pods: []*PodRequest{
				{
					PodSpec: &v1.PodSpec{
						Containers: []v1.Container{
							{
								Resources: v1.ResourceRequirements{
									Limits:   v1.ResourceList{},
									Requests: v1.ResourceList{},
								},
							},
						},
					},
					Replicas: 1,
					Claims: &PodClaims{
						ResClaimTemplates: []resourcev1.ResourceClaimTemplate{
							{Spec: resourcev1.ResourceClaimTemplateSpec{
								Spec: resourcev1.ResourceClaimSpec{
									Devices: resourcev1.DeviceClaim{
										Requests: []resourcev1.DeviceRequest{
											{Name: "gpus", Exactly: &resourcev1.ExactDeviceRequest{
												DeviceClassName: "gpu.nvidia.com",
												AllocationMode:  "ExactCount",
												Count:           2,
											}}},
										Constraints: []resourcev1.DeviceConstraint{
											{MatchAttribute: ptr.To(resourcev1.FullyQualifiedName("gpu.nvidia.com/nvlinkDomain"))},
										},
									},
								},
							},
							},
						},
					},
				},
			},
			clusterStatus: clusterv1alpha1.ClusterStatus{
				AvailableResources: map[string]v1.ResourceList{
					"nodeA": {
						v1.ResourceCPU:    resource.MustParse("2.5"),
						v1.ResourceMemory: resource.MustParse("1.5Gi"),
					},
				},
				AvailableResourceSlicesSpecs: map[string]map[string]resourcev1.ResourceSliceSpec{
					"nodeA": {"gpu.nvidia.com": resourcev1.ResourceSliceSpec{
						Driver:   "gpu.nvidia.com",
						NodeName: ptr.To("nodeA"),
						Pool: resourcev1.ResourcePool{
							Name:               "nodeA",
							Generation:         1,
							ResourceSliceCount: 1,
						},
						Devices: []resourcev1.Device{
							{Name: "gpu-0", Attributes: map[resourcev1.QualifiedName]resourcev1.DeviceAttribute{
								"type":         {StringValue: ptr.To("gpu")},
								"nvlinkDomain": {StringValue: ptr.To("domain-0")},
							}},
							{Name: "gpu-1", Attributes: map[resourcev1.QualifiedName]resourcev1.DeviceAttribute{
								"type":         {StringValue: ptr.To("gpu")},
								"nvlinkDomain": {StringValue: ptr.To("domain-0")},
							}},
						},
					},
					},
				}},
			expected: true,
		},
		{
			name: "DRA one replica pod with GPU resourceClaimTemplate requesting 2 GPUs w/matchAttribute constraint and cluster where the 2 GPUs are on different NVLink domains",
			pods: []*PodRequest{
				{
					PodSpec: &v1.PodSpec{
						Containers: []v1.Container{
							{
								Resources: v1.ResourceRequirements{
									Limits:   v1.ResourceList{},
									Requests: v1.ResourceList{},
								},
							},
						},
					},
					Replicas: 1,
					Claims: &PodClaims{
						ResClaimTemplates: []resourcev1.ResourceClaimTemplate{
							{Spec: resourcev1.ResourceClaimTemplateSpec{
								Spec: resourcev1.ResourceClaimSpec{
									Devices: resourcev1.DeviceClaim{
										Requests: []resourcev1.DeviceRequest{
											{Name: "gpus", Exactly: &resourcev1.ExactDeviceRequest{
												DeviceClassName: "gpu.nvidia.com",
												AllocationMode:  "ExactCount",
												Count:           2,
											}}},
										Constraints: []resourcev1.DeviceConstraint{
											{MatchAttribute: ptr.To(resourcev1.FullyQualifiedName("gpu.nvidia.com/nvlinkDomain"))},
										},
									},
								},
							},
							},
						},
					},
				},
			},
			clusterStatus: clusterv1alpha1.ClusterStatus{
				AvailableResources: map[string]v1.ResourceList{
					"nodeA": {
						v1.ResourceCPU:    resource.MustParse("2.5"),
						v1.ResourceMemory: resource.MustParse("1.5Gi"),
					},
				},
				AvailableResourceSlicesSpecs: map[string]map[string]resourcev1.ResourceSliceSpec{
					"nodeA": {"gpu.nvidia.com": resourcev1.ResourceSliceSpec{
						Driver:   "gpu.nvidia.com",
						NodeName: ptr.To("nodeA"),
						Pool: resourcev1.ResourcePool{
							Name:               "nodeA",
							Generation:         1,
							ResourceSliceCount: 1,
						},
						Devices: []resourcev1.Device{
							{Name: "gpu-0", Attributes: map[resourcev1.QualifiedName]resourcev1.DeviceAttribute{
								"type":         {StringValue: ptr.To("gpu")},
								"nvlinkDomain": {StringValue: ptr.To("domain-0")},
							}},
							{Name: "gpu-1", Attributes: map[resourcev1.QualifiedName]resourcev1.DeviceAttribute{
								"type":         {StringValue: ptr.To("gpu")},
								"nvlinkDomain": {StringValue: ptr.To("domain-1")},
							}},
						},
					},
					},
				}},
			expected: false,
		},
		{
			name: "DRA one replica pod with GPU resourceClaimTemplate w/2 named requests and matchAttribute constraint across both, cluster has enough devices sharing one NVLink domain",
			pods: []*PodRequest{
				{
					PodSpec: &v1.PodSpec{
						Containers: []v1.Container{
							{
								Resources: v1.ResourceRequirements{
									Limits:   v1.ResourceList{},
									Requests: v1.ResourceList{},
								},
							},
						},
					},
					Replicas: 1,
					Claims: &PodClaims{
						ResClaimTemplates: []resourcev1.ResourceClaimTemplate{
							{Spec: resourcev1.ResourceClaimTemplateSpec{
								Spec: resourcev1.ResourceClaimSpec{
									Devices: resourcev1.DeviceClaim{
										Requests: []resourcev1.DeviceRequest{
											{Name: "gpu1", Exactly: &resourcev1.ExactDeviceRequest{
												DeviceClassName: "gpu.nvidia.com",
												AllocationMode:  "ExactCount",
												Count:           1,
											}},
											{Name: "gpu2", Exactly: &resourcev1.ExactDeviceRequest{
												DeviceClassName: "gpu.nvidia.com",
												AllocationMode:  "ExactCount",
												Count:           1,
											}},
										},
										Constraints: []resourcev1.DeviceConstraint{
											{
												Requests:       []string{"gpu1", "gpu2"},
												MatchAttribute: ptr.To(resourcev1.FullyQualifiedName("gpu.nvidia.com/nvlinkDomain")),
											},
										},
									},
								},
							},
							},
						},
					},
				},
			},
			clusterStatus: clusterv1alpha1.ClusterStatus{
				AvailableResources: map[string]v1.ResourceList{
					"nodeA": {
						v1.ResourceCPU:    resource.MustParse("2.5"),
						v1.ResourceMemory: resource.MustParse("1.5Gi"),
					},
				},
				AvailableResourceSlicesSpecs: map[string]map[string]resourcev1.ResourceSliceSpec{
					"nodeA": {"gpu.nvidia.com": resourcev1.ResourceSliceSpec{
						Driver:   "gpu.nvidia.com",
						NodeName: ptr.To("nodeA"),
						Pool: resourcev1.ResourcePool{
							Name:               "nodeA",
							Generation:         1,
							ResourceSliceCount: 1,
						},
						Devices: []resourcev1.Device{
							{Name: "gpu-0", Attributes: map[resourcev1.QualifiedName]resourcev1.DeviceAttribute{
								"type":         {StringValue: ptr.To("gpu")},
								"nvlinkDomain": {StringValue: ptr.To("domain-0")},
							}},
							{Name: "gpu-1", Attributes: map[resourcev1.QualifiedName]resourcev1.DeviceAttribute{
								"type":         {StringValue: ptr.To("gpu")},
								"nvlinkDomain": {StringValue: ptr.To("domain-0")},
							}},
							{Name: "gpu-2", Attributes: map[resourcev1.QualifiedName]resourcev1.DeviceAttribute{
								"type":         {StringValue: ptr.To("gpu")},
								"nvlinkDomain": {StringValue: ptr.To("domain-1")},
							}},
						},
					},
					},
				}},
			expected: true,
		},
		{
			name: "DRA one replica pod with GPU resourceClaimTemplate requesting 2 GPUs w/two overlapping matchAttribute constraints (NVLink domain and driver version) and cluster with exactly enough devices satisfying both",
			pods: []*PodRequest{
				{
					PodSpec: &v1.PodSpec{
						Containers: []v1.Container{
							{
								Resources: v1.ResourceRequirements{
									Limits:   v1.ResourceList{},
									Requests: v1.ResourceList{},
								},
							},
						},
					},
					Replicas: 1,
					Claims: &PodClaims{
						ResClaimTemplates: []resourcev1.ResourceClaimTemplate{
							{Spec: resourcev1.ResourceClaimTemplateSpec{
								Spec: resourcev1.ResourceClaimSpec{
									Devices: resourcev1.DeviceClaim{
										Requests: []resourcev1.DeviceRequest{
											{Name: "gpus", Exactly: &resourcev1.ExactDeviceRequest{
												DeviceClassName: "gpu.nvidia.com",
												AllocationMode:  "ExactCount",
												Count:           2,
											}}},
										Constraints: []resourcev1.DeviceConstraint{
											{MatchAttribute: ptr.To(resourcev1.FullyQualifiedName("gpu.nvidia.com/nvlinkDomain"))},
											{MatchAttribute: ptr.To(resourcev1.FullyQualifiedName("gpu.nvidia.com/driverVersion"))},
										},
									},
								},
							},
							},
						},
					},
				},
			},
			clusterStatus: clusterv1alpha1.ClusterStatus{
				AvailableResources: map[string]v1.ResourceList{
					"nodeA": {
						v1.ResourceCPU:    resource.MustParse("2.5"),
						v1.ResourceMemory: resource.MustParse("1.5Gi"),
					},
				},
				AvailableResourceSlicesSpecs: map[string]map[string]resourcev1.ResourceSliceSpec{
					"nodeA": {"gpu.nvidia.com": resourcev1.ResourceSliceSpec{
						Driver:   "gpu.nvidia.com",
						NodeName: ptr.To("nodeA"),
						Pool: resourcev1.ResourcePool{
							Name:               "nodeA",
							Generation:         1,
							ResourceSliceCount: 1,
						},
						// Exactly 2 devices in the pool: if the two matchAttribute constraints were
						// (incorrectly) resolved independently rather than jointly, the second
						// constraint would try to consume 2 more devices out of what the first left
						// behind (none), and this case would wrongly fail to fit.
						Devices: []resourcev1.Device{
							{Name: "gpu-0", Attributes: map[resourcev1.QualifiedName]resourcev1.DeviceAttribute{
								"type":          {StringValue: ptr.To("gpu")},
								"nvlinkDomain":  {StringValue: ptr.To("domain-0")},
								"driverVersion": {StringValue: ptr.To("580.126.20")},
							}},
							{Name: "gpu-1", Attributes: map[resourcev1.QualifiedName]resourcev1.DeviceAttribute{
								"type":          {StringValue: ptr.To("gpu")},
								"nvlinkDomain":  {StringValue: ptr.To("domain-0")},
								"driverVersion": {StringValue: ptr.To("580.126.20")},
							}},
						},
					},
					},
				}},
			expected: true,
		},
		{
			name: "DRA one replica pod with GPU resourceClaimTemplate requesting 2 GPUs w/two overlapping matchAttribute constraints (NVLink domain and driver version) and cluster where no 2 devices share both",
			pods: []*PodRequest{
				{
					PodSpec: &v1.PodSpec{
						Containers: []v1.Container{
							{
								Resources: v1.ResourceRequirements{
									Limits:   v1.ResourceList{},
									Requests: v1.ResourceList{},
								},
							},
						},
					},
					Replicas: 1,
					Claims: &PodClaims{
						ResClaimTemplates: []resourcev1.ResourceClaimTemplate{
							{Spec: resourcev1.ResourceClaimTemplateSpec{
								Spec: resourcev1.ResourceClaimSpec{
									Devices: resourcev1.DeviceClaim{
										Requests: []resourcev1.DeviceRequest{
											{Name: "gpus", Exactly: &resourcev1.ExactDeviceRequest{
												DeviceClassName: "gpu.nvidia.com",
												AllocationMode:  "ExactCount",
												Count:           2,
											}}},
										Constraints: []resourcev1.DeviceConstraint{
											{MatchAttribute: ptr.To(resourcev1.FullyQualifiedName("gpu.nvidia.com/nvlinkDomain"))},
											{MatchAttribute: ptr.To(resourcev1.FullyQualifiedName("gpu.nvidia.com/driverVersion"))},
										},
									},
								},
							},
							},
						},
					},
				},
			},
			clusterStatus: clusterv1alpha1.ClusterStatus{
				AvailableResources: map[string]v1.ResourceList{
					"nodeA": {
						v1.ResourceCPU:    resource.MustParse("2.5"),
						v1.ResourceMemory: resource.MustParse("1.5Gi"),
					},
				},
				AvailableResourceSlicesSpecs: map[string]map[string]resourcev1.ResourceSliceSpec{
					"nodeA": {"gpu.nvidia.com": resourcev1.ResourceSliceSpec{
						Driver:   "gpu.nvidia.com",
						NodeName: ptr.To("nodeA"),
						Pool: resourcev1.ResourcePool{
							Name:               "nodeA",
							Generation:         1,
							ResourceSliceCount: 1,
						},
						// All 3 devices share the same NVLink domain, but no 2 of them share the
						// same driver version, so the joint constraint can't be satisfied.
						Devices: []resourcev1.Device{
							{Name: "gpu-0", Attributes: map[resourcev1.QualifiedName]resourcev1.DeviceAttribute{
								"type":          {StringValue: ptr.To("gpu")},
								"nvlinkDomain":  {StringValue: ptr.To("domain-0")},
								"driverVersion": {StringValue: ptr.To("580.126.20")},
							}},
							{Name: "gpu-1", Attributes: map[resourcev1.QualifiedName]resourcev1.DeviceAttribute{
								"type":          {StringValue: ptr.To("gpu")},
								"nvlinkDomain":  {StringValue: ptr.To("domain-0")},
								"driverVersion": {StringValue: ptr.To("550.90.7")},
							}},
							{Name: "gpu-2", Attributes: map[resourcev1.QualifiedName]resourcev1.DeviceAttribute{
								"type":          {StringValue: ptr.To("gpu")},
								"nvlinkDomain":  {StringValue: ptr.To("domain-0")},
								"driverVersion": {StringValue: ptr.To("470.10.1")},
							}},
						},
					},
					},
				}},
			expected: false,
		},
		{
			name: "DRA one replica pod with GPU resourceClaimTemplate w/3 named requests and 2 matchAttribute constraints chained through a shared request (gpu2), cluster has exactly the matching devices",
			pods: []*PodRequest{
				{
					PodSpec: &v1.PodSpec{
						Containers: []v1.Container{
							{
								Resources: v1.ResourceRequirements{
									Limits:   v1.ResourceList{},
									Requests: v1.ResourceList{},
								},
							},
						},
					},
					Replicas: 1,
					Claims: &PodClaims{
						ResClaimTemplates: []resourcev1.ResourceClaimTemplate{
							{Spec: resourcev1.ResourceClaimTemplateSpec{
								Spec: resourcev1.ResourceClaimSpec{
									Devices: resourcev1.DeviceClaim{
										Requests: []resourcev1.DeviceRequest{
											{Name: "gpu1", Exactly: &resourcev1.ExactDeviceRequest{
												DeviceClassName: "gpu.nvidia.com",
												AllocationMode:  "ExactCount",
												Count:           1,
											}},
											{Name: "gpu2", Exactly: &resourcev1.ExactDeviceRequest{
												DeviceClassName: "gpu.nvidia.com",
												AllocationMode:  "ExactCount",
												Count:           1,
											}},
											{Name: "gpu3", Exactly: &resourcev1.ExactDeviceRequest{
												DeviceClassName: "gpu.nvidia.com",
												AllocationMode:  "ExactCount",
												Count:           1,
											}},
										},
										Constraints: []resourcev1.DeviceConstraint{
											{
												Requests:       []string{"gpu1", "gpu2"},
												MatchAttribute: ptr.To(resourcev1.FullyQualifiedName("gpu.nvidia.com/nvlinkDomain")),
											},
											{
												Requests:       []string{"gpu2", "gpu3"},
												MatchAttribute: ptr.To(resourcev1.FullyQualifiedName("gpu.nvidia.com/driverVersion")),
											},
										},
									},
								},
							},
							},
						},
					},
				},
			},
			clusterStatus: clusterv1alpha1.ClusterStatus{
				AvailableResources: map[string]v1.ResourceList{
					"nodeA": {
						v1.ResourceCPU:    resource.MustParse("2.5"),
						v1.ResourceMemory: resource.MustParse("1.5Gi"),
					},
				},
				AvailableResourceSlicesSpecs: map[string]map[string]resourcev1.ResourceSliceSpec{
					"nodeA": {"gpu.nvidia.com": resourcev1.ResourceSliceSpec{
						Driver:   "gpu.nvidia.com",
						NodeName: ptr.To("nodeA"),
						Pool: resourcev1.ResourcePool{
							Name:               "nodeA",
							Generation:         1,
							ResourceSliceCount: 1,
						},
						// Exactly 3 devices for exactly 3 requests: gpu-a & gpu-b share an NVLink
						// domain (for gpu1/gpu2); gpu-b & gpu-c share a driver version (for
						// gpu2/gpu3). Only satisfiable via a single joint assignment across both
						// constraints, since gpu2's one device (gpu-b) must satisfy both at once.
						Devices: []resourcev1.Device{
							{Name: "gpu-a", Attributes: map[resourcev1.QualifiedName]resourcev1.DeviceAttribute{
								"type":          {StringValue: ptr.To("gpu")},
								"nvlinkDomain":  {StringValue: ptr.To("domain-0")},
								"driverVersion": {StringValue: ptr.To("470.10.1")},
							}},
							{Name: "gpu-b", Attributes: map[resourcev1.QualifiedName]resourcev1.DeviceAttribute{
								"type":          {StringValue: ptr.To("gpu")},
								"nvlinkDomain":  {StringValue: ptr.To("domain-0")},
								"driverVersion": {StringValue: ptr.To("580.126.20")},
							}},
							{Name: "gpu-c", Attributes: map[resourcev1.QualifiedName]resourcev1.DeviceAttribute{
								"type":          {StringValue: ptr.To("gpu")},
								"nvlinkDomain":  {StringValue: ptr.To("domain-1")},
								"driverVersion": {StringValue: ptr.To("580.126.20")},
							}},
						},
					},
					},
				}},
			expected: true,
		},
		{
			name: "MNNVL clique: 3 replicas fit across exactly 3 distinct nodes sharing one gpu.clique value",
			pods: []*PodRequest{
				{
					PodSpec: &v1.PodSpec{
						Affinity: &v1.Affinity{
							PodAffinity: &v1.PodAffinity{
								RequiredDuringSchedulingIgnoredDuringExecution: []v1.PodAffinityTerm{
									{
										TopologyKey: GPUCliqueTopologyKey,
										LabelSelector: &metav1.LabelSelector{
											MatchLabels: map[string]string{"job": "mnnvl-ex1"},
										},
									},
								},
							},
						},
						Containers: []v1.Container{
							{
								Resources: v1.ResourceRequirements{
									Limits: v1.ResourceList{
										kubernetes.NvidiaGPULabel: resource.MustParse("4"),
									},
									Requests: v1.ResourceList{
										v1.ResourceCPU:    resource.MustParse("1000m"),
										v1.ResourceMemory: resource.MustParse("1Gi"),
									},
								},
							},
						},
					},
					Replicas: 3,
				},
			},
			clusterStatus: clusterv1alpha1.ClusterStatus{
				AvailableResources: map[string]v1.ResourceList{
					"clique-a-node1": {
						kubernetes.NvidiaGPULabel: resource.MustParse("4"),
						v1.ResourceCPU:            resource.MustParse("8"),
						v1.ResourceMemory:         resource.MustParse("16Gi"),
					},
					"clique-a-node2": {
						kubernetes.NvidiaGPULabel: resource.MustParse("4"),
						v1.ResourceCPU:            resource.MustParse("8"),
						v1.ResourceMemory:         resource.MustParse("16Gi"),
					},
					"clique-a-node3": {
						kubernetes.NvidiaGPULabel: resource.MustParse("4"),
						v1.ResourceCPU:            resource.MustParse("8"),
						v1.ResourceMemory:         resource.MustParse("16Gi"),
					},
				},
				NodeLabels: map[string]map[string]string{
					"clique-a-node1": {GPUCliqueTopologyKey: "clique-a"},
					"clique-a-node2": {GPUCliqueTopologyKey: "clique-a"},
					"clique-a-node3": {GPUCliqueTopologyKey: "clique-a"},
				},
			},
			expected: true,
			verify: func(t *testing.T, nodes []*NodeResource) {
				for _, node := range nodes {
					assert.Equalf(t, int64(0), node.gpuNvidia, "node %s should have all GPUs consumed", node.name)
				}
			},
		},
		{
			name: "MNNVL clique: no single clique has enough distinct nodes, even though two cliques combined would",
			pods: []*PodRequest{
				{
					PodSpec: &v1.PodSpec{
						Affinity: &v1.Affinity{
							PodAffinity: &v1.PodAffinity{
								RequiredDuringSchedulingIgnoredDuringExecution: []v1.PodAffinityTerm{
									{TopologyKey: GPUCliqueTopologyKey},
								},
							},
						},
						Containers: []v1.Container{
							{
								Resources: v1.ResourceRequirements{
									Limits: v1.ResourceList{
										kubernetes.NvidiaGPULabel: resource.MustParse("4"),
									},
									Requests: v1.ResourceList{
										v1.ResourceCPU:    resource.MustParse("1000m"),
										v1.ResourceMemory: resource.MustParse("1Gi"),
									},
								},
							},
						},
					},
					Replicas: 3,
				},
			},
			clusterStatus: clusterv1alpha1.ClusterStatus{
				AvailableResources: map[string]v1.ResourceList{
					"clique-a-node1": {
						kubernetes.NvidiaGPULabel: resource.MustParse("4"),
						v1.ResourceCPU:            resource.MustParse("8"),
						v1.ResourceMemory:         resource.MustParse("16Gi"),
					},
					"clique-a-node2": {
						kubernetes.NvidiaGPULabel: resource.MustParse("4"),
						v1.ResourceCPU:            resource.MustParse("8"),
						v1.ResourceMemory:         resource.MustParse("16Gi"),
					},
					"clique-b-node1": {
						kubernetes.NvidiaGPULabel: resource.MustParse("4"),
						v1.ResourceCPU:            resource.MustParse("8"),
						v1.ResourceMemory:         resource.MustParse("16Gi"),
					},
					"clique-b-node2": {
						kubernetes.NvidiaGPULabel: resource.MustParse("4"),
						v1.ResourceCPU:            resource.MustParse("8"),
						v1.ResourceMemory:         resource.MustParse("16Gi"),
					},
				},
				NodeLabels: map[string]map[string]string{
					"clique-a-node1": {GPUCliqueTopologyKey: "clique-a"},
					"clique-a-node2": {GPUCliqueTopologyKey: "clique-a"},
					"clique-b-node1": {GPUCliqueTopologyKey: "clique-b"},
					"clique-b-node2": {GPUCliqueTopologyKey: "clique-b"},
				},
			},
			expected: false,
		},
		{
			name: "MNNVL clique: one pod per node enforced -- a single roomy node cannot cover 2 replicas alone",
			pods: []*PodRequest{
				{
					PodSpec: &v1.PodSpec{
						Affinity: &v1.Affinity{
							PodAffinity: &v1.PodAffinity{
								RequiredDuringSchedulingIgnoredDuringExecution: []v1.PodAffinityTerm{
									{TopologyKey: GPUCliqueTopologyKey},
								},
							},
						},
						Containers: []v1.Container{
							{
								Resources: v1.ResourceRequirements{
									Limits: v1.ResourceList{
										kubernetes.NvidiaGPULabel: resource.MustParse("4"),
									},
									Requests: v1.ResourceList{
										v1.ResourceCPU:    resource.MustParse("1000m"),
										v1.ResourceMemory: resource.MustParse("1Gi"),
									},
								},
							},
						},
					},
					Replicas: 2,
				},
			},
			clusterStatus: clusterv1alpha1.ClusterStatus{
				AvailableResources: map[string]v1.ResourceList{
					// enough GPU capacity for both replicas, but on one node only
					"clique-a-node1": {
						kubernetes.NvidiaGPULabel: resource.MustParse("8"),
						v1.ResourceCPU:            resource.MustParse("8"),
						v1.ResourceMemory:         resource.MustParse("16Gi"),
					},
					// second node in the same clique, but with no GPUs to offer
					"clique-a-node2": {
						v1.ResourceCPU:    resource.MustParse("8"),
						v1.ResourceMemory: resource.MustParse("16Gi"),
					},
				},
				NodeLabels: map[string]map[string]string{
					"clique-a-node1": {GPUCliqueTopologyKey: "clique-a"},
					"clique-a-node2": {GPUCliqueTopologyKey: "clique-a"},
				},
			},
			expected: false,
		},
		{
			name: "MNNVL clique: clique-affine podReq and an ordinary podReq both fit without interfering",
			pods: []*PodRequest{
				{
					PodSpec: &v1.PodSpec{
						Affinity: &v1.Affinity{
							PodAffinity: &v1.PodAffinity{
								RequiredDuringSchedulingIgnoredDuringExecution: []v1.PodAffinityTerm{
									{TopologyKey: GPUCliqueTopologyKey},
								},
							},
						},
						Containers: []v1.Container{
							{
								Resources: v1.ResourceRequirements{
									Limits: v1.ResourceList{
										kubernetes.NvidiaGPULabel: resource.MustParse("4"),
									},
									Requests: v1.ResourceList{
										v1.ResourceCPU:    resource.MustParse("1000m"),
										v1.ResourceMemory: resource.MustParse("1Gi"),
									},
								},
							},
						},
					},
					Replicas: 2,
				},
				{
					PodSpec: &v1.PodSpec{
						Containers: []v1.Container{
							{
								Resources: v1.ResourceRequirements{
									Requests: v1.ResourceList{
										v1.ResourceCPU:    resource.MustParse("500m"),
										v1.ResourceMemory: resource.MustParse("512Mi"),
									},
								},
							},
						},
					},
					Replicas: 1,
				},
			},
			clusterStatus: clusterv1alpha1.ClusterStatus{
				AvailableResources: map[string]v1.ResourceList{
					"clique-a-node1": {
						kubernetes.NvidiaGPULabel: resource.MustParse("4"),
						v1.ResourceCPU:            resource.MustParse("8"),
						v1.ResourceMemory:         resource.MustParse("16Gi"),
					},
					"clique-a-node2": {
						kubernetes.NvidiaGPULabel: resource.MustParse("4"),
						v1.ResourceCPU:            resource.MustParse("8"),
						v1.ResourceMemory:         resource.MustParse("16Gi"),
					},
				},
				NodeLabels: map[string]map[string]string{
					"clique-a-node1": {GPUCliqueTopologyKey: "clique-a"},
					"clique-a-node2": {GPUCliqueTopologyKey: "clique-a"},
				},
			},
			expected: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			nodeResources := Transform(tc.clusterStatus.AvailableResources, tc.clusterStatus.NodeTaints,
				tc.clusterStatus.NodeLabels, tc.clusterStatus.AvailableResourceSlicesSpecs,
				tc.clusterStatus.CapacityResourceSlicesSpecs)
			fit, _ := FitPodsOntoNodes(tc.pods, nodeResources, false)
			if tc.verify != nil {
				tc.verify(t, nodeResources)
			}
			assert.Equal(t, tc.expected, fit)
		})
	}
}

func cliqueAffinity() *v1.Affinity {
	return &v1.Affinity{PodAffinity: &v1.PodAffinity{
		RequiredDuringSchedulingIgnoredDuringExecution: []v1.PodAffinityTerm{{TopologyKey: GPUCliqueTopologyKey}},
	}}
}

func nodeNames(nodes []*NodeResource) []string {
	names := make([]string, 0, len(nodes))
	for _, n := range nodes {
		names = append(names, n.name)
	}
	return names
}

func TestGroupNodesByClique(t *testing.T) {
	cliqueLabels := func(v string) map[string]string { return map[string]string{GPUCliqueTopologyKey: v} }
	gpuTaint := v1.Taint{Key: "gpu", Value: "true", Effect: v1.TaintEffectNoSchedule}

	t.Run("unlabeled and empty-labeled nodes are excluded", func(t *testing.T) {
		podReq := &PodRequest{PodSpec: &v1.PodSpec{Affinity: cliqueAffinity()}}
		nodes := []*NodeResource{
			{name: "a1", labels: cliqueLabels("a")},
			{name: "unlabeled"},
			{name: "other-label", labels: map[string]string{"foo": "bar"}},
			{name: "empty", labels: cliqueLabels("")},
			{name: "a2", labels: cliqueLabels("a")},
		}
		groups := groupNodesByClique(podReq, nodes)
		assert.Len(t, groups, 1)
		assert.Equal(t, []string{"a1", "a2"}, nodeNames(groups[0]))
	})

	t.Run("taints and nodeSelector filter nodes out of groups", func(t *testing.T) {
		podReq := &PodRequest{PodSpec: &v1.PodSpec{
			Affinity:     cliqueAffinity(),
			NodeSelector: map[string]string{"pool": "gpu"},
		}}
		nodes := []*NodeResource{
			{name: "a-ok", labels: map[string]string{GPUCliqueTopologyKey: "a", "pool": "gpu"}},
			{name: "a-wrong-pool", labels: map[string]string{GPUCliqueTopologyKey: "a", "pool": "cpu"}},
			{name: "a-tainted", labels: map[string]string{GPUCliqueTopologyKey: "a", "pool": "gpu"},
				taints: []v1.Taint{gpuTaint}},
			{name: "b-tainted", labels: map[string]string{GPUCliqueTopologyKey: "b", "pool": "gpu"},
				taints: []v1.Taint{gpuTaint}},
		}
		groups := groupNodesByClique(podReq, nodes)
		// clique b has no eligible nodes, so it must not appear as an (empty) group
		assert.Len(t, groups, 1)
		assert.Equal(t, []string{"a-ok"}, nodeNames(groups[0]))

		// once the pod tolerates the taint, the tainted node rejoins its group
		podReq.PodSpec.Tolerations = []v1.Toleration{{Key: "gpu", Operator: v1.TolerationOpExists}}
		groups = groupNodesByClique(podReq, nodes)
		assert.Len(t, groups, 2)
		assert.Equal(t, []string{"a-ok", "a-tainted"}, nodeNames(groups[0]))
		assert.Equal(t, []string{"b-tainted"}, nodeNames(groups[1]))
	})

	t.Run("groups are ordered largest-first with ties broken by clique value", func(t *testing.T) {
		podReq := &PodRequest{PodSpec: &v1.PodSpec{Affinity: cliqueAffinity()}}
		nodes := []*NodeResource{
			{name: "d1", labels: cliqueLabels("d")},
			{name: "c1", labels: cliqueLabels("c")},
			{name: "c2", labels: cliqueLabels("c")},
			{name: "b1", labels: cliqueLabels("b")},
			{name: "a1", labels: cliqueLabels("a")},
			{name: "a2", labels: cliqueLabels("a")},
		}
		// Map iteration order is random, so repeat to make a nondeterministic sort likely to show.
		for i := 0; i < 50; i++ {
			groups := groupNodesByClique(podReq, nodes)
			got := make([][]string, 0, len(groups))
			for _, g := range groups {
				got = append(got, nodeNames(g))
			}
			assert.Equal(t, [][]string{{"a1", "a2"}, {"c1", "c2"}, {"b1"}, {"d1"}}, got)
		}
	})
}

func gpuDeviceSlice(nodeName string, devices ...string) map[string]resourcev1.ResourceSliceSpec {
	devs := make([]resourcev1.Device, 0, len(devices))
	for _, d := range devices {
		devs = append(devs, resourcev1.Device{Name: d, Attributes: map[resourcev1.QualifiedName]resourcev1.DeviceAttribute{
			"type": {StringValue: ptr.To("gpu")},
		}})
	}
	return map[string]resourcev1.ResourceSliceSpec{"gpu.nvidia.com": {
		Driver:   "gpu.nvidia.com",
		NodeName: ptr.To(nodeName),
		Pool:     resourcev1.ResourcePool{Name: nodeName, Generation: 1, ResourceSliceCount: 1},
		Devices:  devs,
	}}
}

func oneGPUDeviceRequest() []resourcev1.DeviceRequest {
	return []resourcev1.DeviceRequest{{Exactly: &resourcev1.ExactDeviceRequest{
		DeviceClassName: "gpu.nvidia.com", AllocationMode: "ExactCount", Count: 1,
	}}}
}

func TestPodFitter_FitPodsOntoNodes_CliqueDRA(t *testing.T) {
	nodeRes := func() v1.ResourceList {
		return v1.ResourceList{v1.ResourceCPU: resource.MustParse("2"), v1.ResourceMemory: resource.MustParse("4Gi")}
	}
	cliqueLabel := map[string]string{GPUCliqueTopologyKey: "clique-a"}
	newPodReq := func(claims *PodClaims) []*PodRequest {
		return []*PodRequest{{
			PodSpec: &v1.PodSpec{
				Affinity: cliqueAffinity(),
				Containers: []v1.Container{{Resources: v1.ResourceRequirements{
					Requests: v1.ResourceList{v1.ResourceCPU: resource.MustParse("500m")},
				}}},
			},
			Replicas: 2,
			Claims:   claims,
		}}
	}
	status := func(slices map[string]map[string]resourcev1.ResourceSliceSpec) clusterv1alpha1.ClusterStatus {
		return clusterv1alpha1.ClusterStatus{
			AvailableResources:           map[string]v1.ResourceList{"n1": nodeRes(), "n2": nodeRes()},
			NodeLabels:                   map[string]map[string]string{"n1": cliqueLabel, "n2": cliqueLabel},
			AvailableResourceSlicesSpecs: slices,
		}
	}
	fits := func(pods []*PodRequest, cs clusterv1alpha1.ClusterStatus) bool {
		nodes := Transform(cs.AvailableResources, cs.NodeTaints, cs.NodeLabels, cs.AvailableResourceSlicesSpecs, nil)
		fit, _ := FitPodsOntoNodes(pods, nodes, false)
		return fit
	}

	template := resourcev1.ResourceClaimTemplate{Spec: resourcev1.ResourceClaimTemplateSpec{
		Spec: resourcev1.ResourceClaimSpec{Devices: resourcev1.DeviceClaim{Requests: oneGPUDeviceRequest()}},
	}}
	sharedClaim := resourcev1.ResourceClaim{
		ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: "shared"},
		Spec:       resourcev1.ResourceClaimSpec{Devices: resourcev1.DeviceClaim{Requests: oneGPUDeviceRequest()}},
	}

	t.Run("per-pod claim template fits when every node in the clique has a device", func(t *testing.T) {
		claims := &PodClaims{ResClaimTemplates: []resourcev1.ResourceClaimTemplate{template}}
		cs := status(map[string]map[string]resourcev1.ResourceSliceSpec{
			"n1": gpuDeviceSlice("n1", "gpu-0"), "n2": gpuDeviceSlice("n2", "gpu-0"),
		})
		assert.True(t, fits(newPodReq(claims), cs))
	})

	t.Run("per-pod claim template does not fit when one node in the clique lacks a device", func(t *testing.T) {
		claims := &PodClaims{ResClaimTemplates: []resourcev1.ResourceClaimTemplate{template}}
		cs := status(map[string]map[string]resourcev1.ResourceSliceSpec{
			"n1": gpuDeviceSlice("n1", "gpu-0"), "n2": gpuDeviceSlice("n2"),
		})
		assert.False(t, fits(newPodReq(claims), cs))
	})

	t.Run("shared claim is counted once across the clique's nodes, not once per node", func(t *testing.T) {
		claims := &PodClaims{ResClaims: []resourcev1.ResourceClaim{sharedClaim}}
		// Only n1 has a device: the shared claim is satisfied there once, so n2 must not be
		// required to satisfy it again.
		cs := status(map[string]map[string]resourcev1.ResourceSliceSpec{
			"n1": gpuDeviceSlice("n1", "gpu-0"), "n2": gpuDeviceSlice("n2"),
		})
		assert.True(t, fits(newPodReq(claims), cs))
	})
}

func podRequestWithLimits(name string, limits v1.ResourceList) *PodRequest {
	return &PodRequest{
		Name: name,
		PodSpec: &v1.PodSpec{Containers: []v1.Container{{
			Resources: v1.ResourceRequirements{Limits: limits, Requests: limits},
		}}},
		Replicas: 1,
	}
}

func TestNodeResourceLess_IsConsistent(t *testing.T) {
	gpuNode := &NodeResource{name: "gpu", gpuNvidia: 8, cpu: 4000, mem: 16 << 30}
	cpuNode := &NodeResource{name: "cpu", cpu: 64000, mem: 256 << 30}

	assert.True(t, nodeResourceLess(gpuNode, cpuNode))
	assert.False(t, nodeResourceLess(cpuNode, gpuNode))

	for _, nodes := range [][]*NodeResource{{gpuNode, cpuNode}, {cpuNode, gpuNode}} {
		_, _ = FitPodsOntoNodes(nil, nodes, false)
		assert.Equal(t, []string{"gpu", "cpu"}, nodeNames(nodes))
	}
}

func TestPodRequestLess_IsConsistent(t *testing.T) {
	gpuPod := podRequestWithLimits("gpu", v1.ResourceList{
		kubernetes.NvidiaGPULabel: resource.MustParse("8"),
		v1.ResourceCPU:            resource.MustParse("2"),
	})
	cpuPod := podRequestWithLimits("cpu", v1.ResourceList{
		v1.ResourceCPU: resource.MustParse("32"),
	})

	assert.True(t, podRequestLess(gpuPod, cpuPod))
	assert.False(t, podRequestLess(cpuPod, gpuPod))
}

// With an inconsistent sort, some input orders pack the CPU pod onto the GPU node first,
// leaving too little CPU there for the GPU pod.
func TestFitPodsOntoNodes_OrderIndependentOfInput(t *testing.T) {
	for _, swapPods := range []bool{false, true} {
		for _, swapNodes := range []bool{false, true} {
			gpuPod := podRequestWithLimits("gpu", v1.ResourceList{
				kubernetes.NvidiaGPULabel: resource.MustParse("8"),
				v1.ResourceCPU:            resource.MustParse("2"),
			})
			cpuPod := podRequestWithLimits("cpu", v1.ResourceList{
				v1.ResourceCPU: resource.MustParse("3"),
			})
			gpuNode := &NodeResource{name: "gpu", gpuNvidia: 8, cpu: 4000, mem: 16 << 30}
			cpuNode := &NodeResource{name: "cpu", cpu: 64000, mem: 256 << 30}

			pods := []*PodRequest{gpuPod, cpuPod}
			if swapPods {
				pods = []*PodRequest{cpuPod, gpuPod}
			}
			nodes := []*NodeResource{gpuNode, cpuNode}
			if swapNodes {
				nodes = []*NodeResource{cpuNode, gpuNode}
			}
			fit, _ := FitPodsOntoNodes(pods, nodes, false)
			assert.True(t, fit, "swapPods=%v swapNodes=%v", swapPods, swapNodes)
		}
	}
}

func TestCompileDeviceSelector_CachesProgramsAndErrors(t *testing.T) {
	const valid = `device.attributes["gpu.nvidia.com"].productName == "Tesla T4"`
	const invalid = `device.attributes[`
	t.Cleanup(func() {
		compiledDeviceSelectors.Remove(valid)
		compiledDeviceSelectors.Remove(invalid)
	})

	prg, err := compileDeviceSelector(valid)
	assert.NoError(t, err)
	assert.NotNil(t, prg)
	cached, ok := compiledDeviceSelectors.Get(valid)
	assert.True(t, ok)
	assert.Equal(t, prg, cached.(compiledDeviceSelector).program)

	_, err = compileDeviceSelector(invalid)
	assert.ErrorContains(t, err, "expression compile error")
	_, ok = compiledDeviceSelectors.Get(invalid)
	assert.True(t, ok, "compile errors are cached too")

	// An expression that can't be compiled leaves the devices unfiltered, as before caching.
	devices := gpuDeviceSlice("n1", "gpu-0", "gpu-1")[NvidiaDRAGPUDeviceClass].Devices
	selected := GetDevicesMatchingSelector(NvidiaDRAGPUDriver, devices,
		[]resourcev1.DeviceSelector{{CEL: &resourcev1.CELDeviceSelector{Expression: invalid}}})
	assert.Len(t, selected, 2)
}
