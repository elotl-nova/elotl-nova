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

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	v1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	clusterv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/cluster/v1alpha1"
)

func hostnameTerm(matchLabels map[string]string) v1.PodAffinityTerm {
	return v1.PodAffinityTerm{
		LabelSelector: &metav1.LabelSelector{MatchLabels: matchLabels},
		TopologyKey:   v1.LabelHostname,
	}
}

func antiAffinityPodReq(
	name string, podLabels map[string]string, replicas int32, terms ...v1.PodAffinityTerm,
) *PodRequest {
	podReq := &PodRequest{
		Name:     name,
		Labels:   podLabels,
		Replicas: replicas,
		PodSpec: &v1.PodSpec{Containers: []v1.Container{{Resources: v1.ResourceRequirements{
			Requests: v1.ResourceList{v1.ResourceCPU: resource.MustParse("1"), v1.ResourceMemory: resource.MustParse("1Gi")},
		}}}},
	}
	if len(terms) > 0 {
		podReq.PodSpec.Affinity = &v1.Affinity{PodAntiAffinity: &v1.PodAntiAffinity{
			RequiredDuringSchedulingIgnoredDuringExecution: terms,
		}}
	}
	return podReq
}

// bigNodes returns count nodes, each with room for 16 of antiAffinityPodReq's replicas.
func bigNodes(count int) []*NodeResource {
	available := make(map[string]v1.ResourceList, count)
	for i := range count {
		available[string(rune('a'+i))+"-node"] = v1.ResourceList{
			v1.ResourceCPU: resource.MustParse("16"), v1.ResourceMemory: resource.MustParse("64Gi"),
		}
	}
	return Transform(available, nil, nil, nil, nil)
}

func placedOn(nodes []*NodeResource, podReqName string) int {
	count := 0
	for _, node := range nodes {
		for _, placed := range node.placedPods {
			if placed.podReq.Name == podReqName {
				count++
			}
		}
	}
	return count
}

func TestParsePodReqAntiAffinity(t *testing.T) {
	web := map[string]string{"app": "web"}
	parse := func(term v1.PodAffinityTerm) *podReqAffinity {
		return parsePodReqAffinity(antiAffinityPodReq("Deployment:web:ns1", web, 1, term))
	}

	t.Run("only hostname terms with a label selector are kept", func(t *testing.T) {
		zone := hostnameTerm(web)
		zone.TopologyKey = v1.LabelTopologyZone
		assert.Empty(t, parse(zone).antiTerms)
		assert.Empty(t, parse(v1.PodAffinityTerm{TopologyKey: v1.LabelHostname}).antiTerms)
		assert.Len(t, parse(hostnameTerm(web)).antiTerms, 1)
	})

	t.Run("namespaces default to the pod's own", func(t *testing.T) {
		aa := parse(hostnameTerm(web))
		assert.Equal(t, "ns1", aa.namespace)
		assert.True(t, aa.antiTerms[0].namespaces.Has("ns1"))
		assert.Equal(t, 1, aa.antiTerms[0].namespaces.Len())
	})

	t.Run("an empty namespace selector matches all namespaces", func(t *testing.T) {
		term := hostnameTerm(web)
		term.NamespaceSelector = &metav1.LabelSelector{}
		assert.Nil(t, parse(term).antiTerms[0].namespaces)
	})

	t.Run("a non-empty namespace selector keeps only the listed namespaces", func(t *testing.T) {
		term := hostnameTerm(web)
		term.NamespaceSelector = &metav1.LabelSelector{MatchLabels: map[string]string{"team": "a"}}
		assert.Empty(t, parse(term).antiTerms)
		term.Namespaces = []string{"ns2"}
		aa := parse(term)
		require.Len(t, aa.antiTerms, 1)
		assert.True(t, aa.antiTerms[0].namespaces.Has("ns2"))
		assert.False(t, aa.antiTerms[0].namespaces.Has("ns1"))
	})

	t.Run("matchLabelKeys", func(t *testing.T) {
		term := hostnameTerm(nil)
		term.MatchLabelKeys = []string{"app"}
		aa := parse(term)
		require.Len(t, aa.antiTerms, 1)
		assert.False(t, aa.antiTerms[0].selfOnly)
		other := parsePodReqAffinity(antiAffinityPodReq("Deployment:api:ns1", map[string]string{"app": "api"}, 1))
		assert.False(t, aa.matches(other), "matchLabelKeys must narrow the selector to app=web")
		assert.True(t, aa.selfAntiAffine())

		term.MatchLabelKeys = []string{appsv1.DefaultDeploymentUniqueLabelKey}
		aa = parse(term)
		require.Len(t, aa.antiTerms, 1)
		assert.True(t, aa.antiTerms[0].selfOnly)

		term.MatchLabelKeys = []string{"unknown"}
		assert.Empty(t, parse(term).antiTerms)
	})

	t.Run("mismatchLabelKeys", func(t *testing.T) {
		term := hostnameTerm(nil)
		term.MismatchLabelKeys = []string{"app"}
		aa := parse(term)
		require.Len(t, aa.antiTerms, 1)
		assert.False(t, aa.selfAntiAffine())
		other := parsePodReqAffinity(antiAffinityPodReq("Deployment:api:ns1", map[string]string{"app": "api"}, 1))
		assert.True(t, aa.matches(other))

		term.MismatchLabelKeys = []string{appsv1.DefaultDeploymentUniqueLabelKey}
		assert.Empty(t, parse(term).antiTerms)
	})

	t.Run("pod request names without a namespace do not panic", func(t *testing.T) {
		aa := parsePodReqAffinity(antiAffinityPodReq("web", web, 1, hostnameTerm(web)))
		assert.Equal(t, "", aa.namespace)
		assert.True(t, aa.selfAntiAffine())
	})
}

func TestFitPodsOntoNodes_PodAntiAffinity(t *testing.T) {
	web := map[string]string{"app": "web"}
	db := map[string]string{"app": "db"}

	t.Run("self anti-affinity places at most one replica per node", func(t *testing.T) {
		podReq := func() *PodRequest {
			return antiAffinityPodReq("Deployment:web:ns", web, 3, hostnameTerm(web))
		}
		fit, _ := FitPodsOntoNodes([]*PodRequest{podReq()}, bigNodes(2), false)
		assert.False(t, fit)

		nodes := bigNodes(3)
		fit, placed := FitPodsOntoNodes([]*PodRequest{podReq()}, nodes, true)
		assert.True(t, fit)
		assert.Equal(t, int32(3), placed["Deployment:web:ns"].Replicas)
		for _, node := range nodes {
			assert.Len(t, node.placedPods, 1, "node %s", node.name)
		}
	})

	t.Run("without anti-affinity replicas share a node", func(t *testing.T) {
		fit, _ := FitPodsOntoNodes([]*PodRequest{antiAffinityPodReq("Deployment:web:ns", web, 3)}, bigNodes(1), false)
		assert.True(t, fit)
	})

	t.Run("anti-affinity on other topology keys is not enforced", func(t *testing.T) {
		term := hostnameTerm(web)
		term.TopologyKey = v1.LabelTopologyZone
		fit, _ := FitPodsOntoNodes([]*PodRequest{antiAffinityPodReq("Deployment:web:ns", web, 3, term)},
			bigNodes(1), false)
		assert.True(t, fit)
	})

	t.Run("anti-affinity is enforced across pod requests, in both directions", func(t *testing.T) {
		for _, podReqs := range [][]*PodRequest{
			{
				antiAffinityPodReq("Deployment:web:ns", web, 1, hostnameTerm(db)),
				antiAffinityPodReq("StatefulSet:db:ns", db, 1),
			},
			{
				antiAffinityPodReq("Deployment:web:ns", web, 1),
				antiAffinityPodReq("StatefulSet:db:ns", db, 1, hostnameTerm(web)),
			},
		} {
			fit, _ := FitPodsOntoNodes(DeepCopyPodReqs(podReqs), bigNodes(1), false)
			assert.False(t, fit)
			fit, _ = FitPodsOntoNodes(DeepCopyPodReqs(podReqs), bigNodes(2), false)
			assert.True(t, fit)
		}
	})

	t.Run("pods in other namespaces do not conflict", func(t *testing.T) {
		podReqs := []*PodRequest{
			antiAffinityPodReq("Deployment:web:ns1", web, 1, hostnameTerm(db)),
			antiAffinityPodReq("StatefulSet:db:ns2", db, 1),
		}
		fit, _ := FitPodsOntoNodes(podReqs, bigNodes(1), false)
		assert.True(t, fit)
	})

	t.Run("pod-template-hash matchLabelKeys scopes the term to the pod request's own replicas", func(t *testing.T) {
		term := hostnameTerm(web)
		term.MatchLabelKeys = []string{appsv1.DefaultDeploymentUniqueLabelKey}
		podReqs := []*PodRequest{
			antiAffinityPodReq("Deployment:web-a:ns", web, 2, term),
			antiAffinityPodReq("Deployment:web-b:ns", web, 2, term),
		}
		fit, _ := FitPodsOntoNodes(podReqs, bigNodes(2), false)
		assert.True(t, fit)
	})

	t.Run("negative selectors do not match pods on labels Nova does not know", func(t *testing.T) {
		notWeb := v1.PodAffinityTerm{
			LabelSelector: &metav1.LabelSelector{MatchExpressions: []metav1.LabelSelectorRequirement{
				{Key: "app", Operator: metav1.LabelSelectorOpNotIn, Values: []string{"web"}},
			}},
			TopologyKey: v1.LabelHostname,
		}
		// The unlabeled request's pods (e.g., from a CRD whose pod labels Nova does not read) may well be app=web.
		podReqs := []*PodRequest{
			antiAffinityPodReq("Deployment:api:ns", map[string]string{"app": "api"}, 1, notWeb),
			antiAffinityPodReq("InferenceService-predictor:llm:ns", nil, 2),
		}
		fit, _ := FitPodsOntoNodes(DeepCopyPodReqs(podReqs), bigNodes(1), false)
		assert.True(t, fit)

		// Known labels are still matched: app=db is not app=web.
		podReqs[1].Labels = db
		fit, _ = FitPodsOntoNodes(DeepCopyPodReqs(podReqs), bigNodes(1), false)
		assert.False(t, fit)
	})

	t.Run("pods reserved for other groups are not checked", func(t *testing.T) {
		// Reserved pods are packed onto nodes only to estimate the capacity they use; the nodes they
		// actually land on are unknown, so they must not block nodes via anti-affinity.
		cluster := &clusterv1alpha1.Cluster{Status: clusterv1alpha1.ClusterStatus{
			AvailableResources: map[string]v1.ResourceList{
				"node": {v1.ResourceCPU: resource.MustParse("16"), v1.ResourceMemory: resource.MustParse("64Gi")},
			},
		}}
		reserved := []*PodRequest{antiAffinityPodReq("StatefulSet:db:ns", db, 1)}
		nodes := availableNodesLess(cluster, reserved)
		podReqs := []*PodRequest{antiAffinityPodReq("Deployment:web:ns", web, 1, hostnameTerm(db))}
		fit, _ := FitPodsOntoNodes(podReqs, nodes, false)
		assert.True(t, fit)
		assert.Equal(t, int64(14000), nodes[0].cpu, "reserved capacity must still be subtracted")
	})

	t.Run("clique placement avoids nodes with conflicting pods", func(t *testing.T) {
		cliqueLabels := map[string]string{GPUCliqueTopologyKey: "clique-a"}
		available := map[string]v1.ResourceList{}
		nodeLabels := map[string]map[string]string{}
		for _, name := range []string{"n1", "n2", "n3"} {
			available[name] = v1.ResourceList{
				v1.ResourceCPU: resource.MustParse("16"), v1.ResourceMemory: resource.MustParse("64Gi"),
			}
			nodeLabels[name] = cliqueLabels
		}
		newPodReqs := func(cliqueReplicas int32) []*PodRequest {
			clique := antiAffinityPodReq("Deployment:web:ns", web, cliqueReplicas, hostnameTerm(db))
			clique.PodSpec.Affinity.PodAffinity = cliqueAffinity().PodAffinity
			// The db request sorts ahead of the clique request (bigger CPU request), so it is placed first.
			dbReq := antiAffinityPodReq("StatefulSet:db:ns", db, 1)
			dbReq.PodSpec.Containers[0].Resources.Requests[v1.ResourceCPU] = resource.MustParse("2")
			return []*PodRequest{clique, dbReq}
		}

		nodes := Transform(available, nil, nodeLabels, nil, nil)
		fit, _ := FitPodsOntoNodes(newPodReqs(2), nodes, false)
		assert.True(t, fit)
		for _, node := range nodes {
			assert.Len(t, node.placedPods, 1, "node %s", node.name)
		}

		nodes = Transform(available, nil, nodeLabels, nil, nil)
		fit, _ = FitPodsOntoNodes(newPodReqs(3), nodes, false)
		assert.False(t, fit)
		assert.Equal(t, 0, placedOn(nodes, "Deployment:web:ns"))
	})
}
