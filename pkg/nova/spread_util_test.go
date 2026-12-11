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
	"fmt"
	"testing"

	"encoding/json"

	"github.com/elotl-nova/elotl-nova/pkg/apis/cluster/v1alpha1"
	policyv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/policy/v1alpha1"
	elotlk8s "github.com/elotl-nova/elotl-nova/pkg/kubernetes"
	"github.com/stretchr/testify/assert"
	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
)

func TestSpreadConstraintsToAnnotation(t *testing.T) {
	cases := []struct {
		clusters           []v1alpha1.Cluster
		spreadConstraints  *policyv1alpha1.SpreadConstraints
		expectedAnnotation string
	}{
		{
			clusters: []v1alpha1.Cluster{
				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kind-workload-1",
						Labels: map[string]string{
							"topologyKey": "blue",
						},
					},
				},
				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kind-workload-2",
						Labels: map[string]string{
							"topologyKey": "blue",
						},
					},
				},
				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kind-workload-3",
						Labels: map[string]string{
							"topologyKey": "red",
						},
					},
				},
				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kind-workload-4",
						Labels: map[string]string{
							"topologyKey": "green",
						},
					},
				},
			},
			spreadConstraints: &policyv1alpha1.SpreadConstraints{
				TopologyKey: "topologyKey",
				SpreadMode:  policyv1alpha1.SpreadModeDivide,
				PercentageSplit: []policyv1alpha1.SpreadPercentage{
					{
						TopologyValue: "blue",
						Percentage:    33,
					},
					{
						TopologyValue: "red",
						Percentage:    33,
					},
					{
						TopologyValue: "green",
						Percentage:    34,
					},
				},
			},
			expectedAnnotation: "kind-workload-1=33%,kind-workload-3=33%,kind-workload-4=34%::Divide",
		},
		{
			clusters: []v1alpha1.Cluster{
				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kind-workload-1",
						Labels: map[string]string{
							"topologyKey": "blue",
						},
					},
				},
				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kind-workload-2",
						Labels: map[string]string{
							"topologyKey": "blue",
						},
					},
				},
				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kind-workload-3",
						Labels: map[string]string{
							"topologyKey": "red",
						},
					},
				},
				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kind-workload-4",
						Labels: map[string]string{
							"topologyKey": "green",
						},
					},
				},
			},
			spreadConstraints: &policyv1alpha1.SpreadConstraints{
				TopologyKey: "topologyKey",
				SpreadMode:  policyv1alpha1.SpreadModeDuplicate,
			},
			expectedAnnotation: "kind-workload-1,kind-workload-2,kind-workload-3,kind-workload-4::Duplicate",
		},
		{
			clusters: []v1alpha1.Cluster{
				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kind-workload-1",
						Labels: map[string]string{
							"topologyKey": "blue",
						},
					},
				},
				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kind-workload-2",
						Labels: map[string]string{
							"topologyKey": "blue",
						},
					},
				},
				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kind-workload-3",
						Labels: map[string]string{
							"topologyKey": "red",
						},
					},
				},
				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kind-workload-4",
						Labels: map[string]string{
							"topologyKey": "green",
						},
					},
				},
			},
			spreadConstraints: &policyv1alpha1.SpreadConstraints{
				TopologyKey: "topologyKey",
				SpreadMode:  policyv1alpha1.SpreadModeDivide,
			},
			expectedAnnotation: "kind-workload-1,kind-workload-2,kind-workload-3,kind-workload-4::Divide",
		},
	}

	for _, tc := range cases {
		t.Run(tc.expectedAnnotation, func(t *testing.T) {
			clusterList := &v1alpha1.ClusterList{Items: tc.clusters}
			gotAnnotation, _ := spreadConstraintsToAnnotation(clusterList, tc.spreadConstraints)
			assert.Equal(t, tc.expectedAnnotation, gotAnnotation)
		})
	}
}

func TestGetTargetClusterNameFromAnnotation(t *testing.T) {
	cases := [][2]string{
		// annotation,          expected
		{"kind-workload-1=35%", "kind-workload-1"},
		{"kind-workload-1", "kind-workload-1"},
	}
	for _, tc := range cases {
		t.Run(tc[0], func(t *testing.T) {
			assert.Equal(t, tc[1], getTargetClusterNameFromAnnotation(tc[0]))
		})
	}
}

func TestGetReplicasNameCount(t *testing.T) {
	cases := []struct {
		name       string
		annotation string
		replicas   int64
		rayKind    string
		cname      string
		count      int64
	}{
		{
			name:       "spread percentage",
			annotation: "kind-workload-1=20%",
			replicas:   10,
			rayKind:    "",
			cname:      "kind-workload-1",
			count:      2,
		},
		{
			name:       "spread count",
			annotation: "kind-workload-1=4",
			replicas:   10,
			rayKind:    "",
			cname:      "kind-workload-1",
			count:      4,
		},
		{
			name:       "spread ray head",
			annotation: "cluster2=1@RayHeadGroupSpec:text-summarizer:serving",
			replicas:   1,
			rayKind:    "RayHeadGroupSpec",
			cname:      "cluster2",
			count:      1,
		},
		{
			name:       "spread ray worker",
			annotation: "cluster2=2@RayWorkerGroupSpec:text-summarizer:serving",
			replicas:   1,
			rayKind:    "RayWorkerGroupSpec",
			cname:      "cluster2",
			count:      2,
		},
		{
			name:       "spread ray mismatch",
			annotation: "cluster2=2@RayWorkerGroupSpec:text-summarizer:serving",
			replicas:   1,
			rayKind:    "RayHeadGroupSpec",
			cname:      "",
			count:      0,
		},
		{
			name:       "spread missing equals",
			annotation: "kind-workload-1",
			replicas:   10,
			rayKind:    "",
			cname:      "",
			count:      0,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cname, count := getReplicasNameCount(tc.annotation, tc.replicas, tc.rayKind)
			assert.Equal(t, tc.cname, cname)
			assert.Equal(t, tc.count, count)
		})
	}
}

func TestSpreadConstraintsChanged(t *testing.T) {
	cases := []struct {
		name                 string
		oldSpreadConstraints *policyv1alpha1.SpreadConstraints
		newSpreadConstraints *policyv1alpha1.SpreadConstraints
		oldPolicyManifest    string
		newPolicyManifest    string
		changed              bool
	}{
		{
			name:              "nothing changed",
			oldPolicyManifest: "testdata/spread_constraints_changed_1.yaml",
			newPolicyManifest: "testdata/spread_constraints_changed_1.yaml",
			changed:           false,
		},
		{
			name:              "topology key changed",
			oldPolicyManifest: "testdata/spread_constraints_changed_1.yaml",
			newPolicyManifest: "testdata/spread_constraints_changed_2.yaml",
			changed:           true,
		},
		{
			name:              "overrides changed",
			oldPolicyManifest: "testdata/spread_constraints_changed_1.yaml",
			newPolicyManifest: "testdata/spread_constraints_changed_3.yaml",
			changed:           true,
		},
		{
			name:              "cluster selector changed",
			oldPolicyManifest: "testdata/spread_constraints_changed_4.yaml",
			newPolicyManifest: "testdata/spread_constraints_changed_5.yaml",
			changed:           true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			oldPolicy := &policyv1alpha1.SchedulePolicy{}
			newPolicy := &policyv1alpha1.SchedulePolicy{}
			elotlk8s.LoadResourceFromYaml(t, tc.oldPolicyManifest, oldPolicy)
			elotlk8s.LoadResourceFromYaml(t, tc.newPolicyManifest, newPolicy)
			assert.Equal(t, tc.changed, spreadConstraintsOrClusterSelectorChanged(oldPolicy, newPolicy))
		})
	}
}

func TestSpreadConstraintsChangedDoesNotMutateInputs(t *testing.T) {
	// Regression test: spreadConstraintsOrClusterSelectorChanged must NOT reorder
	// the PercentageSplit slice on the caller's policy objects. In production these
	// are the shared informer-cache instances; mutating them corrupts the cache.
	makePolicy := func() *policyv1alpha1.SchedulePolicy {
		return &policyv1alpha1.SchedulePolicy{
			Spec: policyv1alpha1.SchedulePolicySpec{
				SpreadConstraints: &policyv1alpha1.SpreadConstraints{
					SpreadMode:  policyv1alpha1.SpreadModeDivide,
					TopologyKey: "topology.kubernetes.io/region",
					PercentageSplit: []policyv1alpha1.SpreadPercentage{
						// Deliberately NOT in descending (the sort's target) order so any
						// in-place reordering is observable.
						{TopologyValue: "us-east", Percentage: 30},
						{TopologyValue: "eu-central", Percentage: 20},
						{TopologyValue: "us-west", Percentage: 50},
					},
				},
			},
		}
	}
	// Each informer-cache update carries its own old and new policy objects.
	oldPolicy := makePolicy()
	newPolicy := makePolicy()

	spreadConstraintsOrClusterSelectorChanged(oldPolicy, newPolicy)

	// Caller-provided (cache-backed) objects must be left untouched.
	assert.Equal(t, []string{"us-east", "eu-central", "us-west"},
		percentageSplitTopologyValues(oldPolicy.Spec.SpreadConstraints.PercentageSplit),
		"old policy PercentageSplit was mutated in place")
	assert.Equal(t, []string{"us-east", "eu-central", "us-west"},
		percentageSplitTopologyValues(newPolicy.Spec.SpreadConstraints.PercentageSplit),
		"new policy PercentageSplit was mutated in place")
}

func percentageSplitTopologyValues(splits []policyv1alpha1.SpreadPercentage) []string {
	values := make([]string, 0, len(splits))
	for _, s := range splits {
		values = append(values, s.TopologyValue)
	}
	return values
}

func TestGetOverride(t *testing.T) {
	deploy := &appsv1.Deployment{}
	elotlk8s.LoadResourceFromYaml(t, "testdata/deployment_spread_override.yaml", deploy)
	u, err := toUnstructured(deploy)
	assert.NoError(t, err)

	policy := &policyv1alpha1.SchedulePolicy{}
	elotlk8s.LoadResourceFromYaml(t, "testdata/spread-policy-override.yaml", policy)

	spreadConstraints := policy.Spec.SpreadConstraints

	spreadConstraintsCopy := spreadConstraints.DeepCopy()
	assert.NotNil(t, spreadConstraintsCopy)
	overrideAnnotation := spreadOverridesToAnnotation(spreadConstraintsCopy, map[string]v1alpha1.Cluster{
		"kind-workload-1": {ObjectMeta: metav1.ObjectMeta{Name: "kind-workload-1"}},
	})
	or := []policyv1alpha1.Override{}
	assert.NoError(t, json.Unmarshal([]byte(overrideAnnotation), &or))

	assert.Equal(t, "placeholder", u.GetLabels()["istio-network"])
	setOverridesForObject(u, or, "kind-workload-1")
	updatedDeploy := &appsv1.Deployment{}
	assert.NoError(t, runtime.DefaultUnstructuredConverter.FromUnstructured(u.Object, updatedDeploy))
	assert.Equal(t, "kind-workload-1", updatedDeploy.Spec.Template.GetLabels()["istio-network"])
}

func TestAddMissingReplicas(t *testing.T) {
	cases := []struct {
		name                   string
		targetClustersReplicas map[string]int64
		remainders             map[string]int64
		allocatedReplicas      int64
		replicas               int64
		expected               map[string]int64
		expectedUpdated        []string
	}{
		{
			name: "aa cluster got additional replicas",
			targetClustersReplicas: map[string]int64{
				"aa":              3,
				"kind-workload-1": 3,
				"kind-workload-2": 3,
			},
			remainders: map[string]int64{
				"aa":              1,
				"kind-workload-1": 1,
				"kind-workload-2": 1,
			},
			allocatedReplicas: 9,
			replicas:          10,
			expected: map[string]int64{
				"aa":              4,
				"kind-workload-1": 3,
				"kind-workload-2": 3,
			},
			expectedUpdated: []string{"aa"},
		},
		{
			name:                   "equal remainders are spread one per cluster in name order",
			targetClustersReplicas: map[string]int64{"e": 1, "d": 1, "c": 1, "b": 1, "a": 1},
			remainders:             map[string]int64{"e": 4, "d": 4, "c": 4, "b": 4, "a": 4},
			allocatedReplicas:      5,
			replicas:               9,
			expected:               map[string]int64{"a": 2, "b": 2, "c": 2, "d": 2, "e": 1},
			expectedUpdated:        []string{"a", "b", "c", "d"},
		},
		{
			name:                   "largest remainder wins over name order",
			targetClustersReplicas: map[string]int64{"a": 3, "b": 3, "c": 3},
			remainders:             map[string]int64{"a": 30, "b": 30, "c": 40},
			allocatedReplicas:      9,
			replicas:               10,
			expected:               map[string]int64{"a": 3, "b": 3, "c": 4},
			expectedUpdated:        []string{"c"},
		},
		{
			name:                   "shortfall beyond rounding goes to first cluster",
			targetClustersReplicas: map[string]int64{"a": 5, "b": 3},
			remainders:             map[string]int64{"a": 0, "b": 0},
			allocatedReplicas:      8,
			replicas:               10,
			expected:               map[string]int64{"a": 7, "b": 3},
			expectedUpdated:        []string{"a"},
		},
		{
			name:                   "nothing missing",
			targetClustersReplicas: map[string]int64{"a": 5, "b": 5},
			remainders:             map[string]int64{"a": 0, "b": 0},
			allocatedReplicas:      10,
			replicas:               10,
			expected:               map[string]int64{"a": 5, "b": 5},
		},
	}

	for _, tc := range cases {
		for i := 0; i < 10; i++ {
			// this is to make sure that addMissingReplicas is deterministic
			t.Run(fmt.Sprintf("%s_%d", tc.name, i), func(t *testing.T) {
				targetClustersReplicas := make(map[string]int64)
				for k, v := range tc.targetClustersReplicas {
					targetClustersReplicas[k] = v
				}
				updated := addMissingReplicas(targetClustersReplicas, tc.remainders, tc.allocatedReplicas, tc.replicas)
				assert.Equal(t, tc.expected, targetClustersReplicas)
				assert.Equal(t, tc.expectedUpdated, updated)
			})
		}

	}
}

func TestParseSpreadOntoAnnotation(t *testing.T) {
	cases := []struct {
		annotation                          string
		expectedMode                        policyv1alpha1.SpreadMode
		expectedEachClusterHasAssignedValue bool
		expectedTargetClustersWithAnyValues []string
	}{
		{
			annotation:                          "kind-workload-1,kind-workload-2,kind-workload-3::Duplicate",
			expectedMode:                        policyv1alpha1.SpreadModeDuplicate,
			expectedEachClusterHasAssignedValue: false,
			expectedTargetClustersWithAnyValues: []string{"kind-workload-1", "kind-workload-2", "kind-workload-3"},
		},
		{
			annotation:                          "kind-workload-1,kind-workload-2",
			expectedMode:                        policyv1alpha1.SpreadModeDuplicate,
			expectedEachClusterHasAssignedValue: false,
			expectedTargetClustersWithAnyValues: []string{"kind-workload-1", "kind-workload-2"},
		},
		{
			annotation:                          "kind-workload-1,kind-workload-2::Divide",
			expectedMode:                        policyv1alpha1.SpreadModeDivide,
			expectedEachClusterHasAssignedValue: false,
			expectedTargetClustersWithAnyValues: []string{"kind-workload-1", "kind-workload-2"},
		},
		{
			annotation:                          "kind-workload-1=40%,kind-workload-2=60%::Divide",
			expectedMode:                        policyv1alpha1.SpreadModeDivide,
			expectedEachClusterHasAssignedValue: true,
			expectedTargetClustersWithAnyValues: []string{"kind-workload-1=40%", "kind-workload-2=60%"},
		},
		{
			annotation:                          "kind-workload-1=1,kind-workload-2=1::Divide",
			expectedMode:                        policyv1alpha1.SpreadModeDivide,
			expectedEachClusterHasAssignedValue: true,
			expectedTargetClustersWithAnyValues: []string{"kind-workload-1=1", "kind-workload-2=1"},
		},
		{
			annotation:                          "kind-workload-1",
			expectedMode:                        policyv1alpha1.SpreadModeDuplicate,
			expectedEachClusterHasAssignedValue: false,
			expectedTargetClustersWithAnyValues: []string{"kind-workload-1"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.annotation, func(t *testing.T) {
			mode, eachClusterHasAssignedValue, targetClustersWithPercentage, _ :=
				parseSpreadOntoAnnotation(tc.annotation)
			assert.Equal(t, tc.expectedMode, mode)
			assert.Equal(t, tc.expectedEachClusterHasAssignedValue, eachClusterHasAssignedValue)
			assert.Equal(t, tc.expectedTargetClustersWithAnyValues, targetClustersWithPercentage)
		})
	}
}

func TestGetReplicasAndParallelismDefaults(t *testing.T) {
	t.Run("replicas absent defaults to 1", func(t *testing.T) {
		dep := &unstructured.Unstructured{}
		dep.SetAPIVersion("apps/v1")
		dep.SetKind("Deployment")
		dep.SetName("d")
		n, err := getReplicas(dep)
		assert.NoError(t, err)
		assert.Equal(t, int64(1), n)
	})

	t.Run("replicas present returned as-is", func(t *testing.T) {
		dep := &unstructured.Unstructured{}
		dep.SetAPIVersion("apps/v1")
		dep.SetKind("Deployment")
		dep.SetName("d")
		assert.NoError(t, unstructured.SetNestedField(dep.Object, int64(3), "spec", "replicas"))
		n, err := getReplicas(dep)
		assert.NoError(t, err)
		assert.Equal(t, int64(3), n)
	})

	t.Run("parallelism absent defaults to 1", func(t *testing.T) {
		job := &unstructured.Unstructured{}
		job.SetAPIVersion("batch/v1")
		job.SetKind("Job")
		job.SetName("j")
		n, err := getParallelism(job)
		assert.NoError(t, err)
		assert.Equal(t, int64(1), n)
	})

	t.Run("parallelism present returned as-is", func(t *testing.T) {
		job := &unstructured.Unstructured{}
		job.SetAPIVersion("batch/v1")
		job.SetKind("Job")
		job.SetName("j")
		assert.NoError(t, unstructured.SetNestedField(job.Object, int64(5), "spec", "parallelism"))
		n, err := getParallelism(job)
		assert.NoError(t, err)
		assert.Equal(t, int64(5), n)
	})
}

func TestGetSpreadPercentageOverAllocation(t *testing.T) {
	dep := &unstructured.Unstructured{}
	dep.SetAPIVersion("apps/v1")
	dep.SetKind("Deployment")
	dep.SetName("d")
	assert.NoError(t, unstructured.SetNestedField(dep.Object, int64(5), "spec", "replicas"))

	t.Run("percentage split summing over 100% clamps to total replicas", func(t *testing.T) {
		result := getSpread(dep, true,
			[]string{"cluster-a=60%", "cluster-b=60%"}, policyv1alpha1.SpreadModeDivide, 5)

		total := int64(0)
		for _, v := range result {
			total += v
		}
		assert.Equal(t, int64(5), total, "total allocated replicas must not exceed 5")
	})

	t.Run("percentage split summing to 100% is exact", func(t *testing.T) {
		result := getSpread(dep, true,
			[]string{"cluster-a=60%", "cluster-b=40%"}, policyv1alpha1.SpreadModeDivide, 5)

		assert.Equal(t, int64(3), result["cluster-a"])
		assert.Equal(t, int64(2), result["cluster-b"])
	})

	t.Run("exact counts exceeding total are clamped", func(t *testing.T) {
		result := getSpread(dep, true,
			[]string{"cluster-a=4", "cluster-b=4"}, policyv1alpha1.SpreadModeDivide, 5)

		total := int64(0)
		for _, v := range result {
			total += v
		}
		assert.Equal(t, int64(5), total, "total allocated replicas must not exceed 5")
	})

	t.Run("duplicate mode does not trim excess replicas", func(t *testing.T) {
		result := getSpread(dep, false,
			[]string{"cluster-a", "cluster-b"}, policyv1alpha1.SpreadModeDuplicate, 5)

		assert.Equal(t, int64(5), result["cluster-a"])
		assert.Equal(t, int64(5), result["cluster-b"])
	})
}

func TestGetSpreadDivideRemainder(t *testing.T) {
	dep := &unstructured.Unstructured{}
	dep.SetAPIVersion("apps/v1")
	dep.SetKind("Deployment")
	dep.SetName("d")

	cases := []struct {
		name                        string
		eachClusterHasAssignedValue bool
		targetClusters              []string
		replicas                    int64
		expected                    map[string]int64
	}{
		{
			name:           "9 replicas over 5 clusters",
			targetClusters: []string{"c1", "c2", "c3", "c4", "c5"},
			replicas:       9,
			expected:       map[string]int64{"c1": 2, "c2": 2, "c3": 2, "c4": 2, "c5": 1},
		},
		{
			name:           "remainder is spread regardless of input order",
			targetClusters: []string{"c3", "c1", "c2"},
			replicas:       8,
			expected:       map[string]int64{"c1": 3, "c2": 3, "c3": 2},
		},
		{
			name:           "even split is unchanged",
			targetClusters: []string{"c1", "c2"},
			replicas:       10,
			expected:       map[string]int64{"c1": 5, "c2": 5},
		},
		{
			name:                        "33/33/34 split of 10 gives the 34% cluster the extra replica",
			eachClusterHasAssignedValue: true,
			targetClusters:              []string{"a=33%", "b=33%", "c=34%"},
			replicas:                    10,
			expected:                    map[string]int64{"a": 3, "b": 3, "c": 4},
		},
		{
			name:                        "percentage leftovers go to the largest remainders",
			eachClusterHasAssignedValue: true,
			targetClusters:              []string{"a=10%", "b=45%", "c=45%"},
			replicas:                    5,
			expected:                    map[string]int64{"a": 1, "b": 2, "c": 2},
		},
		{
			name:                        "absolute counts below total still top up the first cluster",
			eachClusterHasAssignedValue: true,
			targetClusters:              []string{"a=1", "b=1"},
			replicas:                    5,
			expected:                    map[string]int64{"a": 4, "b": 1},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			result := getSpread(dep, tc.eachClusterHasAssignedValue, tc.targetClusters,
				policyv1alpha1.SpreadModeDivide, tc.replicas)
			assert.Equal(t, tc.expected, result)
		})
	}
}
