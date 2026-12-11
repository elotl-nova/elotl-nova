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

import "slices"

// Resource-aware placement enforces required pod affinity on the kubernetes.io/hostname topology key as the
// kube-scheduler does: a pod may be placed only on a node holding a pod that matches all of its (hostname)
// affinity terms, except that, if no pod matches them all and the pod itself does, it may be placed on any
// node. So the replicas of a pod request with affinity to itself, e.g., replicas that must share a host, are
// all placed on one node. As with pod anti-affinity (see pod_anti_affinity.go), only the pods Nova places in
// one fit are known. A pod request's terms are enforced only if each matches some pod request in the fit; a
// term matching none is taken to refer to pods Nova does not know of, e.g., ones already running on the
// cluster, and since a pod must match all the terms to satisfy them, no pod in the fit can, so all the pod
// request's terms are left to the workload cluster's kube-scheduler, as before. Pod requests are placed after
// the other pod requests their enforced terms match, so that the nodes those pods are placed on are known.
// Terms of pod requests placed on GPU cliques (see placeCliquePodReq) are not enforced.
//
// This is an estimate, which may differ from the kube-scheduler's placement either way:
//   - An enforced term may also match pods Nova does not know of, e.g., existing group members running on the
//     cluster. The kube-scheduler then requires the nodes holding those pods, and does not let a pod matching
//     its own terms go to any node, while Nova places it on whatever nodes hold matching pods in the fit.
//   - Only terms on the hostname topology key are parsed, so whether a pod matches all of its own terms, which
//     lets it go to any node, disregards its terms on other topology keys, e.g., zone terms.

// restrictAffinityToFit drops all of aa's affinity terms if any matches none of the pod requests in fit: only
// a pod matching every term satisfies them, so none in fit can.
func (aa *podReqAffinity) restrictAffinityToFit(fit []*podReqAffinity) {
	for i := range aa.affinityTerms {
		if !slices.ContainsFunc(fit, func(other *podReqAffinity) bool {
			return aa.termMatches(&aa.affinityTerms[i], other)
		}) {
			aa.affinityTerms = nil
			return
		}
	}
}

// matchesAllAffinity reports whether the pods of other match all of aa's affinity terms.
func (aa *podReqAffinity) matchesAllAffinity(other *podReqAffinity) bool {
	for i := range aa.affinityTerms {
		if !aa.termMatches(&aa.affinityTerms[i], other) {
			return false
		}
	}
	return true
}

// affinitySatisfiedOn reports whether aa's pod request may be placed on node under its affinity terms, i.e.,
// whether it has none or node holds pods placed in this fit that match them all.
func (aa *podReqAffinity) affinitySatisfiedOn(node *NodeResource) bool {
	if len(aa.affinityTerms) == 0 {
		return true
	}
	for _, placed := range node.placedPods {
		if aa.matchesAllAffinity(placed) {
			return true
		}
	}
	return false
}

// affinityPlacement returns how aa's pod request may be placed on nodes under its affinity terms: colocate
// if all its replicas must be placed on one node, and false if they cannot be placed on any node.
func (aa *podReqAffinity) affinityPlacement(nodes []*NodeResource) (colocate, ok bool) {
	if len(aa.affinityTerms) == 0 || aa.podReq.Replicas == 0 {
		return false, true
	}
	for _, node := range nodes {
		if aa.affinitySatisfiedOn(node) {
			return false, true
		}
	}
	// The kube-scheduler lets the first of a series of pods with affinity to themselves go to any node;
	// the rest must follow it there.
	if aa.matchesAllAffinity(aa) {
		return true, true
	}
	return false, false
}

// affinityDependsOn reports whether any of aa's affinity terms matches the pods of other, a different pod
// request.
func (aa *podReqAffinity) affinityDependsOn(other *podReqAffinity) bool {
	for i := range aa.affinityTerms {
		if aa.termMatches(&aa.affinityTerms[i], other) {
			return true
		}
	}
	return false
}

// orderForAffinity returns fit reordered so that each pod request follows the other pod requests its
// affinity terms match, otherwise keeping fit's order. A cycle of pod requests whose affinity terms match
// one another is broken at the first that matches all its own terms, which may go to any node (see
// affinityPlacement), else at the first.
func orderForAffinity(fit []*podReqAffinity) []*podReqAffinity {
	hasAffinity := false
	for _, aa := range fit {
		if len(aa.affinityTerms) > 0 {
			hasAffinity = true
			break
		}
	}
	if !hasAffinity {
		return fit
	}

	ordered := make([]*podReqAffinity, 0, len(fit))
	done := make([]bool, len(fit))
	for len(ordered) < len(fit) {
		next, firstPending, firstSelfMatching := -1, -1, -1
		for i, aa := range fit {
			if done[i] {
				continue
			}
			if firstPending < 0 {
				firstPending = i
			}
			if firstSelfMatching < 0 && aa.matchesAllAffinity(aa) {
				firstSelfMatching = i
			}
			if !aa.dependsOnPending(fit, done, i) {
				next = i
				break
			}
		}
		if next < 0 { // a cycle
			next = firstPending
			if firstSelfMatching >= 0 {
				next = firstSelfMatching
			}
		}
		done[next] = true
		ordered = append(ordered, fit[next])
	}
	return ordered
}

// dependsOnPending reports whether aa, fit[self], has affinity to a pod request in fit that is not done.
func (aa *podReqAffinity) dependsOnPending(fit []*podReqAffinity, done []bool, self int) bool {
	for j, other := range fit {
		if j != self && !done[j] && aa.affinityDependsOn(other) {
			return true
		}
	}
	return false
}
