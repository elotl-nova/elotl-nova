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
	v1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
)

func affinityPodReq(
	name string, podLabels map[string]string, replicas int32, cpu string, terms ...v1.PodAffinityTerm,
) *PodRequest {
	podReq := antiAffinityPodReq(name, podLabels, replicas)
	podReq.PodSpec.Containers[0].Resources.Requests[v1.ResourceCPU] = resource.MustParse(cpu)
	if len(terms) > 0 {
		podReq.PodSpec.Affinity = &v1.Affinity{PodAffinity: &v1.PodAffinity{
			RequiredDuringSchedulingIgnoredDuringExecution: terms,
		}}
	}
	return podReq
}

// cpuNodes returns count nodes, each with cpu CPUs and ample memory.
func cpuNodes(count int, cpu string) []*NodeResource {
	available := make(map[string]v1.ResourceList, count)
	for i := range count {
		available[string(rune('a'+i))+"-node"] = v1.ResourceList{
			v1.ResourceCPU: resource.MustParse(cpu), v1.ResourceMemory: resource.MustParse("64Gi"),
		}
	}
	return Transform(available, nil, nil, nil, nil)
}

// nodesHosting returns the names of nodes on which podReqName was placed.
func nodesHosting(nodes []*NodeResource, podReqName string) []string {
	var names []string
	for _, node := range nodes {
		for _, placed := range node.placedPods {
			if placed.podReq.Name == podReqName {
				names = append(names, node.name)
				break
			}
		}
	}
	return names
}

func TestFitPodsOntoNodes_PodAffinity(t *testing.T) {
	web := map[string]string{"app": "web"}
	db := map[string]string{"app": "db"}

	t.Run("self affinity places all replicas on one node", func(t *testing.T) {
		podReq := func() *PodRequest {
			return affinityPodReq("Deployment:web:ns", web, 3, "1", hostnameTerm(web))
		}
		nodes := cpuNodes(2, "4")
		fit, _ := FitPodsOntoNodes([]*PodRequest{podReq()}, nodes, false)
		assert.True(t, fit)
		assert.Len(t, nodesHosting(nodes, "Deployment:web:ns"), 1)

		// Two nodes with room for two replicas each fit three replicas only without affinity.
		fit, _ = FitPodsOntoNodes([]*PodRequest{podReq()}, cpuNodes(2, "2"), false)
		assert.False(t, fit)
		fit, _ = FitPodsOntoNodes([]*PodRequest{affinityPodReq("Deployment:web:ns", web, 3, "1")},
			cpuNodes(2, "2"), false)
		assert.True(t, fit)
	})

	t.Run("self affinity placement is all-or-nothing when checking all pod requests", func(t *testing.T) {
		nodes := cpuNodes(2, "2")
		podReqs := []*PodRequest{affinityPodReq("Deployment:web:ns", web, 3, "1", hostnameTerm(web))}
		fit, placed := FitPodsOntoNodes(podReqs, nodes, true)
		assert.False(t, fit)
		assert.Empty(t, placed)
		assert.Equal(t, int32(3), podReqs[0].Replicas)
		for _, node := range nodes {
			assert.Equal(t, int64(2000), node.cpu, "node %s", node.name)
		}
	})

	t.Run("self affinity on other topology keys is not enforced", func(t *testing.T) {
		term := hostnameTerm(web)
		term.TopologyKey = v1.LabelTopologyZone
		fit, _ := FitPodsOntoNodes([]*PodRequest{affinityPodReq("Deployment:web:ns", web, 3, "1", term)},
			cpuNodes(2, "2"), false)
		assert.True(t, fit)
	})

	t.Run("affinity to another pod request places pods with it, whatever their order", func(t *testing.T) {
		// web sorts ahead of db (bigger CPU request), so it must be reordered after db.
		podReqs := []*PodRequest{
			affinityPodReq("Deployment:web:ns", web, 1, "2", hostnameTerm(db)),
			affinityPodReq("StatefulSet:db:ns", db, 1, "1"),
		}
		nodes := cpuNodes(3, "4")
		fit, _ := FitPodsOntoNodes(podReqs, nodes, false)
		assert.True(t, fit)
		dbNodes := nodesHosting(nodes, "StatefulSet:db:ns")
		assert.Len(t, dbNodes, 1)
		assert.Equal(t, dbNodes, nodesHosting(nodes, "Deployment:web:ns"))
	})

	t.Run("affinity to another pod request is limited to the nodes it is placed on", func(t *testing.T) {
		// db is on one node, with room left there for only one web replica.
		podReqs := []*PodRequest{
			affinityPodReq("Deployment:web:ns", web, 2, "2", hostnameTerm(db)),
			affinityPodReq("StatefulSet:db:ns", db, 1, "1"),
		}
		fit, _ := FitPodsOntoNodes(DeepCopyPodReqs(podReqs), cpuNodes(2, "4"), false)
		assert.False(t, fit)

		// Spread one per node, db makes room for web on both nodes.
		podReqs[1].Replicas = 2
		podReqs[1].PodSpec.Affinity = &v1.Affinity{PodAntiAffinity: &v1.PodAntiAffinity{
			RequiredDuringSchedulingIgnoredDuringExecution: []v1.PodAffinityTerm{hostnameTerm(db)},
		}}
		nodes := cpuNodes(2, "4")
		fit, placed := FitPodsOntoNodes(DeepCopyPodReqs(podReqs), nodes, true)
		assert.True(t, fit)
		assert.Equal(t, int32(2), placed["Deployment:web:ns"].Replicas)
		assert.Len(t, nodesHosting(nodes, "Deployment:web:ns"), 2)
	})

	t.Run("affinity to a pod request placed on another cluster does not fit", func(t *testing.T) {
		// When spreading over clusters, a pod request fully placed on an earlier cluster has no replicas left.
		podReqs := []*PodRequest{
			affinityPodReq("Deployment:web:ns", web, 1, "1", hostnameTerm(db)),
			affinityPodReq("StatefulSet:db:ns", db, 0, "1"),
		}
		fit, placed := FitPodsOntoNodes(podReqs, cpuNodes(2, "4"), true)
		assert.False(t, fit)
		assert.Empty(t, placed)
	})

	t.Run("a chain of affinity ending in a pod request that does not fit does not fit", func(t *testing.T) {
		// api has affinity to web, which has affinity to db, which no node has room for.
		api := map[string]string{"app": "api"}
		podReqs := []*PodRequest{
			affinityPodReq("Deployment:api:ns", api, 1, "1", hostnameTerm(web)),
			affinityPodReq("Deployment:web:ns", web, 1, "1", hostnameTerm(db)),
			affinityPodReq("StatefulSet:db:ns", db, 1, "8"),
		}
		nodes := cpuNodes(2, "4")
		fit, placed := FitPodsOntoNodes(podReqs, nodes, true)
		assert.False(t, fit)
		assert.Empty(t, placed)
		for _, node := range nodes {
			assert.Equal(t, int64(4000), node.cpu, "node %s", node.name)
		}
	})

	t.Run("affinity to pods outside the fit is not enforced", func(t *testing.T) {
		podReqs := []*PodRequest{
			affinityPodReq("Deployment:web:ns", web, 2, "1", hostnameTerm(map[string]string{"app": "cache"})),
		}
		fit, _ := FitPodsOntoNodes(podReqs, cpuNodes(2, "1"), false)
		assert.True(t, fit)
	})

	t.Run("affinity is not enforced if any term matches no pod request in the fit", func(t *testing.T) {
		// Only a pod matching both terms, e.g., a cache pod of team x already on the cluster, satisfies web's
		// terms; none in the fit does, so web is neither colocated nor placed with db.
		team := map[string]string{"team": "x"}
		podReqs := []*PodRequest{
			affinityPodReq("StatefulSet:db:ns", map[string]string{"app": "db", "team": "x"}, 1, "1"),
			affinityPodReq("Deployment:web:ns", map[string]string{"app": "web", "team": "x"}, 2, "2",
				hostnameTerm(map[string]string{"role": "cache"}), hostnameTerm(team)),
		}
		nodes := cpuNodes(2, "3")
		fit, _ := FitPodsOntoNodes(podReqs, nodes, false)
		assert.True(t, fit)
		assert.ElementsMatch(t, []string{"a-node", "b-node"}, nodesHosting(nodes, "Deployment:web:ns"))
	})

	t.Run("a cycle is placed starting at a pod request matching its own terms", func(t *testing.T) {
		// web sorts ahead of db (bigger CPU request), but only db, matching its own term, may go first.
		tier := map[string]string{"tier": "x"}
		podReqs := []*PodRequest{
			affinityPodReq("Deployment:web:ns", map[string]string{"app": "web", "tier": "x"}, 1, "2",
				hostnameTerm(db)),
			affinityPodReq("StatefulSet:db:ns", map[string]string{"app": "db", "tier": "x"}, 1, "1",
				hostnameTerm(tier)),
		}
		nodes := cpuNodes(2, "4")
		fit, _ := FitPodsOntoNodes(podReqs, nodes, false)
		assert.True(t, fit)
		dbNodes := nodesHosting(nodes, "StatefulSet:db:ns")
		assert.Len(t, dbNodes, 1)
		assert.Equal(t, dbNodes, nodesHosting(nodes, "Deployment:web:ns"))
	})

	t.Run("self affinity with self anti-affinity fits only one replica", func(t *testing.T) {
		podReq := func(replicas int32) *PodRequest {
			podReq := affinityPodReq("Deployment:web:ns", web, replicas, "1", hostnameTerm(web))
			podReq.PodSpec.Affinity.PodAntiAffinity = &v1.PodAntiAffinity{
				RequiredDuringSchedulingIgnoredDuringExecution: []v1.PodAffinityTerm{hostnameTerm(web)},
			}
			return podReq
		}
		fit, _ := FitPodsOntoNodes([]*PodRequest{podReq(2)}, cpuNodes(2, "4"), false)
		assert.False(t, fit)
		fit, _ = FitPodsOntoNodes([]*PodRequest{podReq(1)}, cpuNodes(2, "4"), false)
		assert.True(t, fit)
	})
}

func TestOrderForAffinity(t *testing.T) {
	a, b, c := map[string]string{"app": "a"}, map[string]string{"app": "b"}, map[string]string{"app": "c"}
	order := func(podReqs ...*PodRequest) []string {
		fit := make([]*podReqAffinity, len(podReqs))
		for i, podReq := range podReqs {
			fit[i] = parsePodReqAffinity(podReq)
		}
		for _, aa := range fit {
			aa.restrictAffinityToFit(fit)
		}
		names := make([]string, 0, len(fit))
		for _, aa := range orderForAffinity(fit) {
			names = append(names, aa.podReq.Name)
		}
		return names
	}

	assert.Equal(t, []string{"Deployment:b:ns", "Deployment:c:ns", "Deployment:a:ns"}, order(
		affinityPodReq("Deployment:a:ns", a, 1, "1", hostnameTerm(c)),
		affinityPodReq("Deployment:b:ns", b, 1, "1"),
		affinityPodReq("Deployment:c:ns", c, 1, "1", hostnameTerm(b)),
	))
	// Self affinity and affinity to pods outside the fit do not reorder.
	assert.Equal(t, []string{"Deployment:a:ns", "Deployment:b:ns"}, order(
		affinityPodReq("Deployment:a:ns", a, 1, "1", hostnameTerm(a), hostnameTerm(c)),
		affinityPodReq("Deployment:b:ns", b, 1, "1"),
	))
	// A cycle keeps its order, unless a later pod request in it matches all its own terms.
	assert.Equal(t, []string{"Deployment:a:ns", "Deployment:b:ns"}, order(
		affinityPodReq("Deployment:a:ns", a, 1, "1", hostnameTerm(b)),
		affinityPodReq("Deployment:b:ns", b, 1, "1", hostnameTerm(a)),
	))
	tierA, tierB := map[string]string{"app": "a", "tier": "x"}, map[string]string{"app": "b", "tier": "x"}
	assert.Equal(t, []string{"Deployment:b:ns", "Deployment:a:ns"}, order(
		affinityPodReq("Deployment:a:ns", tierA, 1, "1", hostnameTerm(b)),
		affinityPodReq("Deployment:b:ns", tierB, 1, "1", hostnameTerm(map[string]string{"tier": "x"})),
	))
}
