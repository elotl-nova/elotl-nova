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

package webhook

import (
	"testing"

	"github.com/elotl-nova/elotl-nova/pkg/apis/policy/v1alpha1"
	"github.com/stretchr/testify/assert"
	v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestValidateSpreadConstraints(t *testing.T) {
	cases := []struct {
		name    string
		spec    v1alpha1.SchedulePolicySpec
		errBody string
	}{
		{
			name: "split percentage over 100",
			spec: v1alpha1.SchedulePolicySpec{
				GroupBy: &v1alpha1.GroupBy{LabelKey: "foo"},
				SpreadConstraints: &v1alpha1.SpreadConstraints{
					TopologyKey: "foo",
					PercentageSplit: []v1alpha1.SpreadPercentage{
						{
							Percentage:    10,
							TopologyValue: "a",
						},
						{
							Percentage:    95,
							TopologyValue: "b",
						},
					},
				},
			},
			errBody: "spec.spreadConstraints.percentageSplit.percentage: " +
				"Invalid value: [{\"topologyValue\":\"a\",\"percentage\":10},{\"topologyValue\":\"b\",\"percentage\":95}]: " +
				"percentageSplit sum is 105 but it should be 100",
		},
		{
			name: "split percentage under 100",
			spec: v1alpha1.SchedulePolicySpec{
				GroupBy: &v1alpha1.GroupBy{LabelKey: "foo"},
				SpreadConstraints: &v1alpha1.SpreadConstraints{
					TopologyKey: "foo",
					PercentageSplit: []v1alpha1.SpreadPercentage{
						{
							Percentage:    10,
							TopologyValue: "a",
						},
						{
							Percentage:    85,
							TopologyValue: "b",
						},
					},
				},
			},
			errBody: "spec.spreadConstraints.percentageSplit.percentage: " +
				"Invalid value: [{\"topologyValue\":\"a\",\"percentage\":10},{\"topologyValue\":\"b\",\"percentage\":85}]: " +
				"percentageSplit sum is 95 but it should be 100",
		},
		{
			name: "split percentage topology value not unique",
			spec: v1alpha1.SchedulePolicySpec{
				GroupBy: &v1alpha1.GroupBy{LabelKey: "foo"},
				SpreadConstraints: &v1alpha1.SpreadConstraints{
					TopologyKey: "foo",
					PercentageSplit: []v1alpha1.SpreadPercentage{
						{
							Percentage:    10,
							TopologyValue: "bar",
						},
						{
							Percentage:    90,
							TopologyValue: "bar",
						},
					},
				},
			},
			errBody: "spec.spreadConstraints.percentageSplit.topologyValue: " +
				"Invalid value: {\"topologyValue\":\"bar\",\"percentage\":90}: " +
				"topologyValue has to be unique",
		},
		{
			name: "override fieldpath in replicas",
			spec: v1alpha1.SchedulePolicySpec{
				GroupBy: &v1alpha1.GroupBy{LabelKey: "foo"},
				SpreadConstraints: &v1alpha1.SpreadConstraints{
					TopologyKey: "foo",
					Overrides: []v1alpha1.Override{
						{
							TopologyValue: "bar",
							Resources: []v1alpha1.OverrideResource{
								{
									ObjectRefWithAPIVersion: v1alpha1.ObjectRefWithAPIVersion{
										APIVersion: "apps/v1",
										Kind:       "Deployment",
										NamespacedName: v1alpha1.NamespacedName{
											Namespace: "default",
											Name:      "nginx",
										},
									},
									Override: []v1alpha1.OverrideInObj{
										{
											FieldPath: "spec.replicas",
											Value: v1alpha1.OverrideValue{
												StaticValue: "3",
											},
										},
									},
								},
							},
						},
					},
				},
			},
			errBody: "spec.spreadConstraints.overrides.resources.override.fieldPath: Forbidden: spec.replicas is not allowed to be override.fieldPath. Please use .spec.spreadConstraints.percentageSplit instead",
		},
		{
			name: "override fieldpath in parallelism",
			spec: v1alpha1.SchedulePolicySpec{
				GroupBy: &v1alpha1.GroupBy{LabelKey: "foo"},
				SpreadConstraints: &v1alpha1.SpreadConstraints{
					TopologyKey: "foo",
					Overrides: []v1alpha1.Override{
						{
							TopologyValue: "bar",
							Resources: []v1alpha1.OverrideResource{
								{
									ObjectRefWithAPIVersion: v1alpha1.ObjectRefWithAPIVersion{
										APIVersion: "batch/v1",
										Kind:       "Job",
										NamespacedName: v1alpha1.NamespacedName{
											Namespace: "default",
											Name:      "nginx",
										},
									},
									Override: []v1alpha1.OverrideInObj{
										{
											FieldPath: "spec.parallelism",
											Value: v1alpha1.OverrideValue{
												StaticValue: "3",
											},
										},
									},
								},
							},
						},
					},
				},
			},
			errBody: "spec.spreadConstraints.overrides.resources.override.fieldPath: Forbidden: spec.parallelism is not allowed to be override.fieldPath. Please use .spec.spreadConstraints.percentageSplit instead",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ValidateSpreadConstraints(tc.spec)
			assert.Equal(t, tc.errBody, got.ToAggregate().Error())
		})
	}
}

func TestClusterSelectorConstraints(t *testing.T) {
	cases := []struct {
		name    string
		spec    v1alpha1.SchedulePolicySpec
		errBody string
	}{
		{
			name: "check clusterSelector and orderedClusterSelector exclusivity",
			spec: v1alpha1.SchedulePolicySpec{
				GroupBy: &v1alpha1.GroupBy{LabelKey: "foo"},
				ClusterSelector: v1.LabelSelector{
					MatchExpressions: []v1.LabelSelectorRequirement{
						{
							Key:      "kubernetes.io/metadata.name",
							Operator: v1.LabelSelectorOpIn,
							Values:   []string{"workload-cluster-1", "workload-cluster-2"},
						},
					},
				},
				OrderedClusterSelector: v1.LabelSelector{
					MatchExpressions: []v1.LabelSelectorRequirement{
						{
							Key:      "kubernetes.io/metadata.name",
							Operator: v1.LabelSelectorOpIn,
							Values:   []string{"workload-cluster-1", "workload-cluster-2"},
						},
					},
				},
			},
			errBody: OrderedSelectorExclusiveErrMsg,
		},

		{
			name: "check that orderedClusterSelector has only one Match Expression",
			spec: v1alpha1.SchedulePolicySpec{
				GroupBy: &v1alpha1.GroupBy{LabelKey: "foo"},
				OrderedClusterSelector: v1.LabelSelector{
					MatchExpressions: []v1.LabelSelectorRequirement{
						{
							Key:      "kubernetes.io/metadata.name",
							Operator: v1.LabelSelectorOpIn,
							Values:   []string{"workload-cluster-1", "workload-cluster-2"},
						},
						{
							Key:      "env",
							Operator: v1.LabelSelectorOpIn,
							Values:   []string{"dev", "staging"},
						},
					},
				},
			},
			errBody: OrderedSelectorOneExprErrMsg,
		},
		{
			name: "check orderedClusterSelector does not accept Exists operator",
			spec: v1alpha1.SchedulePolicySpec{
				GroupBy: &v1alpha1.GroupBy{LabelKey: "foo"},
				OrderedClusterSelector: v1.LabelSelector{
					MatchExpressions: []v1.LabelSelectorRequirement{
						{
							Key:      "kubernetes.io/metadata.name",
							Operator: v1.LabelSelectorOpExists,
							Values:   []string{"workload-cluster-1", "workload-cluster-2"},
						},
					},
				},
			},
			errBody: OrderedSelectorInOperatorErrMsg,
		},
		{
			name: "check orderedClusterSelector does not accept Not In operator",
			spec: v1alpha1.SchedulePolicySpec{
				GroupBy: &v1alpha1.GroupBy{LabelKey: "foo"},
				OrderedClusterSelector: v1.LabelSelector{
					MatchExpressions: []v1.LabelSelectorRequirement{
						{
							Key:      "kubernetes.io/metadata.name",
							Operator: v1.LabelSelectorOpNotIn,
							Values:   []string{"workload-cluster-1", "workload-cluster-2"},
						},
					},
				},
			},
			errBody: OrderedSelectorInOperatorErrMsg,
		},
		{
			name: "check orderedClusterSelector does not accept Exists operator #2",
			spec: v1alpha1.SchedulePolicySpec{
				GroupBy: &v1alpha1.GroupBy{LabelKey: "foo"},
				OrderedClusterSelector: v1.LabelSelector{
					MatchExpressions: []v1.LabelSelectorRequirement{
						{
							Key:      "kubernetes.io/metadata.name",
							Operator: v1.LabelSelectorOpExists,
							Values:   []string{"workload-cluster-1", "workload-cluster-2"},
						},
					},
				},
			},
			errBody: OrderedSelectorInOperatorErrMsg,
		},
		{
			name: "check orderedClusterSelector does not accept DoesNotExist operator",
			spec: v1alpha1.SchedulePolicySpec{
				GroupBy: &v1alpha1.GroupBy{LabelKey: "foo"},
				OrderedClusterSelector: v1.LabelSelector{
					MatchExpressions: []v1.LabelSelectorRequirement{
						{
							Key:      "kubernetes.io/metadata.name",
							Operator: v1.LabelSelectorOpDoesNotExist,
							Values:   []string{"workload-cluster-1", "workload-cluster-2"},
						},
					},
				},
			},
			errBody: OrderedSelectorInOperatorErrMsg,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			errList := ValidateClusterSelectorConstraints(tc.spec)
			assert.ErrorContains(t, errList.ToAggregate(), tc.errBody)
		})
	}
}
