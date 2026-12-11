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

package kubernetes

import (
	"testing"

	"github.com/stretchr/testify/assert"
	apiv1 "k8s.io/api/core/v1"
)

func TestPodToleratesNodeTaints(t *testing.T) {
	testCases := []struct {
		name           string
		nodeTaints     []apiv1.Taint
		podTolerations []apiv1.Toleration
		expected       bool
	}{
		{
			name:           "no taints no tolerations",
			nodeTaints:     []apiv1.Taint{},
			podTolerations: []apiv1.Toleration{},
			expected:       true,
		},
		{
			name: "node has taint pod has no tolerations",
			nodeTaints: []apiv1.Taint{
				{
					Key:    "key1",
					Value:  "val1",
					Effect: apiv1.TaintEffectNoSchedule,
				},
			},
			podTolerations: []apiv1.Toleration{},
			expected:       false,
		},
		{
			name: "node has taint pod different toleration",
			nodeTaints: []apiv1.Taint{
				{
					Key:    "key1",
					Value:  "val1",
					Effect: apiv1.TaintEffectNoSchedule,
				},
			},
			podTolerations: []apiv1.Toleration{
				{
					Key:      "key2",
					Operator: apiv1.TolerationOpEqual,
					Value:    "val2",
					Effect:   apiv1.TaintEffectNoSchedule,
				},
			},
			expected: false,
		},
		{
			name: "node has taint pod has the same toleration",
			nodeTaints: []apiv1.Taint{
				{
					Key:    "key1",
					Value:  "val1",
					Effect: apiv1.TaintEffectNoSchedule,
				},
			},
			podTolerations: []apiv1.Toleration{
				{
					Key:      "key1",
					Operator: apiv1.TolerationOpEqual,
					Value:    "val1",
					Effect:   apiv1.TaintEffectNoSchedule,
				},
			},
			expected: true,
		},
		{
			name: "node has taint pod has many tolerations",
			nodeTaints: []apiv1.Taint{
				{
					Key:    "key1",
					Value:  "val1",
					Effect: apiv1.TaintEffectNoSchedule,
				},
			},
			podTolerations: []apiv1.Toleration{
				{
					Key:      "key2",
					Operator: apiv1.TolerationOpEqual,
					Value:    "val2",
					Effect:   apiv1.TaintEffectNoSchedule,
				},
				{
					Key:      "key1",
					Operator: apiv1.TolerationOpEqual,
					Value:    "val1",
					Effect:   apiv1.TaintEffectNoSchedule,
				},
			},
			expected: true,
		},
		{
			name: "node has many taints pod tolerates only one of them",
			nodeTaints: []apiv1.Taint{
				{
					Key:    "key1",
					Value:  "val1",
					Effect: apiv1.TaintEffectNoSchedule,
				},
				{
					Key:    "key2",
					Value:  "val2",
					Effect: apiv1.TaintEffectNoSchedule,
				},
			},
			podTolerations: []apiv1.Toleration{
				{
					Key:      "key1",
					Operator: apiv1.TolerationOpEqual,
					Value:    "val1",
					Effect:   apiv1.TaintEffectNoSchedule,
				},
			},
			expected: false,
		},
		{
			name: "node has many taints pod tolerates all of them",
			nodeTaints: []apiv1.Taint{
				{
					Key:    "key1",
					Value:  "val1",
					Effect: apiv1.TaintEffectNoSchedule,
				},
				{
					Key:    "key2",
					Value:  "val2",
					Effect: apiv1.TaintEffectNoSchedule,
				},
			},
			podTolerations: []apiv1.Toleration{
				{
					Key:      "key2",
					Operator: apiv1.TolerationOpEqual,
					Value:    "val2",
					Effect:   apiv1.TaintEffectNoSchedule,
				},
				{
					Key:      "key1",
					Operator: apiv1.TolerationOpEqual,
					Value:    "val1",
					Effect:   apiv1.TaintEffectNoSchedule,
				},
			},
			expected: true,
		},
		{
			name: "prefer no schedule taint does not block pod without tolerations",
			nodeTaints: []apiv1.Taint{
				{
					Key:    "key1",
					Value:  "val1",
					Effect: apiv1.TaintEffectPreferNoSchedule,
				},
			},
			podTolerations: []apiv1.Toleration{},
			expected:       true,
		},
		{
			name: "no execute taint blocks pod without tolerations",
			nodeTaints: []apiv1.Taint{
				{
					Key:    "key1",
					Value:  "val1",
					Effect: apiv1.TaintEffectNoExecute,
				},
			},
			podTolerations: []apiv1.Toleration{},
			expected:       false,
		},
		{
			name: "single wildcard toleration tolerates many taints",
			nodeTaints: []apiv1.Taint{
				{
					Key:    "key1",
					Value:  "val1",
					Effect: apiv1.TaintEffectNoSchedule,
				},
				{
					Key:    "key2",
					Value:  "val2",
					Effect: apiv1.TaintEffectNoExecute,
				},
			},
			podTolerations: []apiv1.Toleration{
				{
					Operator: apiv1.TolerationOpExists,
				},
			},
			expected: true,
		},
		{
			name: "tolerated first taint does not mask untolerated second taint",
			nodeTaints: []apiv1.Taint{
				{
					Key:    "key1",
					Value:  "val1",
					Effect: apiv1.TaintEffectNoSchedule,
				},
				{
					Key:    "key2",
					Value:  "val2",
					Effect: apiv1.TaintEffectNoSchedule,
				},
			},
			podTolerations: []apiv1.Toleration{
				{
					Key:      "key1",
					Operator: apiv1.TolerationOpEqual,
					Value:    "val1",
					Effect:   apiv1.TaintEffectNoSchedule,
				},
				{
					Key:      "key3",
					Operator: apiv1.TolerationOpEqual,
					Value:    "val3",
					Effect:   apiv1.TaintEffectNoSchedule,
				},
			},
			expected: false,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.expected, PodToleratesNodeTaints(
				&apiv1.PodSpec{
					Tolerations: tc.podTolerations,
				}, tc.nodeTaints))
		})
	}
}

func TestPodSelectsNodeLabels(t *testing.T) {
	testCases := []struct {
		name            string
		nodeLabels      map[string]string
		podNodeSelector map[string]string
		expected        bool
	}{
		{
			name:            "no node labels, no pod node selector",
			nodeLabels:      map[string]string{},
			podNodeSelector: map[string]string{},
			expected:        true,
		},
		{
			name:            "no node labels, pod has node selector",
			nodeLabels:      map[string]string{},
			podNodeSelector: map[string]string{"nvidia.com/gpu.product": "Tesla-T4"},
			expected:        false,
		},
		{
			name:            "node has label that matches pod node selector",
			nodeLabels:      map[string]string{"nvidia.com/gpu.product": "Tesla-T4"},
			podNodeSelector: map[string]string{"nvidia.com/gpu.product": "Tesla-T4"},
			expected:        true,
		},
		{
			name:            "node has label that does not match pod node selector",
			nodeLabels:      map[string]string{"nvidia.com/gpu.product": "NVIDIA-A100-PCIE-40GB"},
			podNodeSelector: map[string]string{"nvidia.com/gpu.product": "Tesla-T4"},
			expected:        false,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.expected, PodSelectsNodeLabels(
				&apiv1.PodSpec{
					NodeSelector: tc.podNodeSelector,
				}, tc.nodeLabels))
		})
	}
}

func TestNodeMatchesAffinity(t *testing.T) {
	zoneTerm := func(op apiv1.NodeSelectorOperator, values ...string) apiv1.NodeSelectorTerm {
		return apiv1.NodeSelectorTerm{MatchExpressions: []apiv1.NodeSelectorRequirement{
			{Key: "zone", Operator: op, Values: values},
		}}
	}
	required := func(terms ...apiv1.NodeSelectorTerm) *apiv1.Affinity {
		return &apiv1.Affinity{NodeAffinity: &apiv1.NodeAffinity{
			RequiredDuringSchedulingIgnoredDuringExecution: &apiv1.NodeSelector{NodeSelectorTerms: terms},
		}}
	}
	testCases := []struct {
		name       string
		affinity   *apiv1.Affinity
		nodeName   string
		nodeLabels map[string]string
		expected   bool
	}{
		{
			name:       "no affinity",
			nodeLabels: map[string]string{"zone": "a"},
			expected:   true,
		},
		{
			name: "only preferred node affinity is ignored",
			affinity: &apiv1.Affinity{NodeAffinity: &apiv1.NodeAffinity{
				PreferredDuringSchedulingIgnoredDuringExecution: []apiv1.PreferredSchedulingTerm{
					{Weight: 1, Preference: zoneTerm(apiv1.NodeSelectorOpIn, "b")},
				},
			}},
			nodeLabels: map[string]string{"zone": "a"},
			expected:   true,
		},
		{
			name:       "In matches",
			affinity:   required(zoneTerm(apiv1.NodeSelectorOpIn, "a", "b")),
			nodeLabels: map[string]string{"zone": "a"},
			expected:   true,
		},
		{
			name:       "In does not match",
			affinity:   required(zoneTerm(apiv1.NodeSelectorOpIn, "b")),
			nodeLabels: map[string]string{"zone": "a"},
			expected:   false,
		},
		{
			name:       "In with missing label does not match",
			affinity:   required(zoneTerm(apiv1.NodeSelectorOpIn, "a")),
			nodeLabels: map[string]string{},
			expected:   false,
		},
		{
			name:       "NotIn matches node without the label",
			affinity:   required(zoneTerm(apiv1.NodeSelectorOpNotIn, "a")),
			nodeLabels: nil,
			expected:   true,
		},
		{
			name:       "DoesNotExist excludes labeled node",
			affinity:   required(zoneTerm(apiv1.NodeSelectorOpDoesNotExist)),
			nodeLabels: map[string]string{"zone": "a"},
			expected:   false,
		},
		{
			name: "Gt compares integer label value",
			affinity: required(apiv1.NodeSelectorTerm{MatchExpressions: []apiv1.NodeSelectorRequirement{
				{Key: "gpu-count", Operator: apiv1.NodeSelectorOpGt, Values: []string{"4"}},
			}}),
			nodeLabels: map[string]string{"gpu-count": "8"},
			expected:   true,
		},
		{
			name:       "terms are ORed",
			affinity:   required(zoneTerm(apiv1.NodeSelectorOpIn, "b"), zoneTerm(apiv1.NodeSelectorOpIn, "a")),
			nodeLabels: map[string]string{"zone": "a"},
			expected:   true,
		},
		{
			name: "expressions within a term are ANDed",
			affinity: required(apiv1.NodeSelectorTerm{MatchExpressions: []apiv1.NodeSelectorRequirement{
				{Key: "zone", Operator: apiv1.NodeSelectorOpIn, Values: []string{"a"}},
				{Key: "gpu", Operator: apiv1.NodeSelectorOpExists},
			}}),
			nodeLabels: map[string]string{"zone": "a"},
			expected:   false,
		},
		{
			name: "matchFields on metadata.name",
			affinity: required(apiv1.NodeSelectorTerm{MatchFields: []apiv1.NodeSelectorRequirement{
				{Key: "metadata.name", Operator: apiv1.NodeSelectorOpIn, Values: []string{"node-1"}},
			}}),
			nodeName: "node-1",
			expected: true,
		},
		{
			name: "matchFields on metadata.name does not match other node",
			affinity: required(apiv1.NodeSelectorTerm{MatchFields: []apiv1.NodeSelectorRequirement{
				{Key: "metadata.name", Operator: apiv1.NodeSelectorOpIn, Values: []string{"node-1"}},
			}}),
			nodeName: "node-2",
			expected: false,
		},
		{
			name:       "empty required node selector matches nothing",
			affinity:   required(),
			nodeLabels: map[string]string{"zone": "a"},
			expected:   false,
		},
		{
			name: "invalid term is treated as no match",
			affinity: required(apiv1.NodeSelectorTerm{MatchExpressions: []apiv1.NodeSelectorRequirement{
				{Key: "zone", Operator: apiv1.NodeSelectorOpIn},
			}}),
			nodeLabels: map[string]string{"zone": "a"},
			expected:   false,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			required := RequiredNodeAffinity(&apiv1.PodSpec{Affinity: tc.affinity})
			assert.Equal(t, tc.expected, NodeMatchesAffinity(required, tc.nodeName, tc.nodeLabels))
		})
	}
}
