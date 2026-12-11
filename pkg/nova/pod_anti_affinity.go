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
	"slices"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/selection"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/klog/v2"
)

// Resource-aware placement enforces required pod anti-affinity on the kubernetes.io/hostname topology
// key among the pods Nova itself places while fitting pod requests onto a cluster's nodes, i.e., among
// the replicas of one pod request (e.g., "one replica per node") and across the pod requests fit
// together, e.g., those of a schedule group. Nova does not know which pods already run on each node,
// nor where pods reserved for other groups will land, so terms are not checked against those pods;
// conflicts with them are left to the workload cluster's kube-scheduler, as before. Pod labels are
// known only from pod templates, if at all. Wherever a term cannot be fully evaluated, it is
// under-approximated (treated as matching fewer pods), so that anti-affinity alone does not make Nova
// reject a placement the kube-scheduler would allow. Packing is greedy, though, so in rare cases an
// earlier placement can block a later one that some other arrangement would have fit.

// templateConstantLabelKeys are labels that controllers add to every pod created from one revision of
// a pod template, so the replicas of one pod request share their values though the template lacks them.
var templateConstantLabelKeys = []string{
	appsv1.DefaultDeploymentUniqueLabelKey, // pod-template-hash
	appsv1.ControllerRevisionHashLabelKey,  // controller-revision-hash
}

// podAffinityTerm is a required pod affinity or anti-affinity term on the hostname topology key, parsed for
// matching.
type podAffinityTerm struct {
	selector   labels.Selector
	namespaces sets.Set[string] // nil means all namespaces
	selfOnly   bool             // the term can match only the replicas of the pod request that owns it
}

// podReqAffinity is a pod request together with its namespace and its parsed required hostname pod
// anti-affinity and affinity terms; NodeResource.placedPods records one for each pod request placed on the
// node.
type podReqAffinity struct {
	podReq        *PodRequest
	namespace     string
	antiTerms     []podAffinityTerm
	affinityTerms []podAffinityTerm // see pod_affinity.go
}

// parsePodReqAffinity returns podReq with its parsed required hostname pod anti-affinity and affinity terms.
// Terms on other topology keys, and terms that cannot match any pod Nova can identify, are omitted.
func parsePodReqAffinity(podReq *PodRequest) *podReqAffinity {
	aa := &podReqAffinity{podReq: podReq, namespace: getPodRequestNamespace(podReq)}
	affinity := podReq.PodSpec.Affinity
	if affinity == nil {
		return aa
	}
	if affinity.PodAntiAffinity != nil {
		aa.antiTerms = parseHostnameTerms(podReq, aa.namespace,
			affinity.PodAntiAffinity.RequiredDuringSchedulingIgnoredDuringExecution, "anti-affinity")
	}
	if affinity.PodAffinity != nil {
		aa.affinityTerms = parseHostnameTerms(podReq, aa.namespace,
			affinity.PodAffinity.RequiredDuringSchedulingIgnoredDuringExecution, "affinity")
	}
	return aa
}

// parseHostnameTerms parses the hostname topology terms among podReq's required pod affinity or
// anti-affinity (kind) terms.
func parseHostnameTerms(
	podReq *PodRequest, namespace string, terms []corev1.PodAffinityTerm, kind string,
) []podAffinityTerm {
	var parsedTerms []podAffinityTerm
	for i := range terms {
		term := &terms[i]
		if term.TopologyKey != corev1.LabelHostname {
			continue
		}
		if parsed, ok := parsePodAffinityTerm(term, podReq.Labels, namespace); ok {
			parsedTerms = append(parsedTerms, parsed)
		} else {
			klog.V(4).Infof("pod %s: ignoring pod %s term %+v that Nova cannot evaluate", podReq.Name, kind, term)
		}
	}
	return parsedTerms
}

// parsePodAffinityTerm parses term, owned by a pod with podLabels in podNamespace. It returns false if
// the term cannot be evaluated or can match no pod Nova can identify.
func parsePodAffinityTerm(
	term *corev1.PodAffinityTerm, podLabels map[string]string, podNamespace string,
) (podAffinityTerm, bool) {
	parsed := podAffinityTerm{}
	if term.LabelSelector == nil {
		return parsed, false // a nil label selector matches no pods
	}
	selector, err := metav1.LabelSelectorAsSelector(term.LabelSelector)
	if err != nil {
		return parsed, false
	}
	var ok bool
	if parsed.selector, parsed.selfOnly, ok = applyLabelKeys(selector, term, podLabels); !ok {
		return parsed, false
	}
	if parsed.namespaces, ok = termNamespaces(term, podNamespace); !ok {
		return parsed, false
	}
	return parsed, true
}

// applyLabelKeys adds term's matchLabelKeys and mismatchLabelKeys to selector, as the API server does
// when the owning pod, with podLabels, is created. It returns whether the resulting term can match only
// the owning pod request's replicas, and false if the term cannot be evaluated.
func applyLabelKeys(
	selector labels.Selector, term *corev1.PodAffinityTerm, podLabels map[string]string,
) (labels.Selector, bool, bool) {
	selfOnly := false
	for _, key := range term.MatchLabelKeys {
		value, ok := podLabels[key]
		if !ok {
			if !slices.Contains(templateConstantLabelKeys, key) {
				return nil, false, false
			}
			// The value is unknown, but shared by the owning pod request's replicas and (as far as
			// Nova can tell) by no other pod request's pods.
			selfOnly = true
			continue
		}
		req, err := labels.NewRequirement(key, selection.In, []string{value})
		if err != nil {
			return nil, false, false
		}
		selector = selector.Add(*req)
	}
	for _, key := range term.MismatchLabelKeys {
		value, ok := podLabels[key]
		if !ok {
			// The owning pod request's replicas cannot match (they share any template-constant value);
			// whether other pods do is unknown.
			return nil, false, false
		}
		req, err := labels.NewRequirement(key, selection.NotIn, []string{value})
		if err != nil {
			return nil, false, false
		}
		selector = selector.Add(*req)
	}
	return selector, selfOnly, true
}

// termNamespaces returns the namespaces whose pods term, owned by a pod in podNamespace, can match (nil
// meaning all), and false if they cannot be determined to include any namespace.
func termNamespaces(term *corev1.PodAffinityTerm, podNamespace string) (sets.Set[string], bool) {
	nsSelector := term.NamespaceSelector
	switch {
	case nsSelector != nil && len(nsSelector.MatchLabels) == 0 && len(nsSelector.MatchExpressions) == 0:
		return nil, true // an empty namespace selector matches all namespaces
	case nsSelector != nil:
		// Nova does not know namespace labels; use only the namespaces listed explicitly.
		return sets.New(term.Namespaces...), len(term.Namespaces) > 0
	case len(term.Namespaces) > 0:
		return sets.New(term.Namespaces...), true
	default:
		return sets.New(podNamespace), true
	}
}

// termMatches reports whether term, owned by aa's pod request, matches the pods of other.
func (aa *podReqAffinity) termMatches(term *podAffinityTerm, other *podReqAffinity) bool {
	if term.selfOnly && aa.podReq.Name != other.podReq.Name {
		return false
	}
	if term.namespaces != nil && !term.namespaces.Has(other.namespace) {
		return false
	}
	return selectorMatchesKnownLabels(term.selector, other.podReq.Labels)
}

// matches reports whether any of aa's anti-affinity terms matches the pods of other.
func (aa *podReqAffinity) matches(other *podReqAffinity) bool {
	for i := range aa.antiTerms {
		if aa.termMatches(&aa.antiTerms[i], other) {
			return true
		}
	}
	return false
}

// selectorMatchesKnownLabels reports whether selector matches pods whose labels include podLabels, i.e.,
// the labels Nova knows from their template, which may lack labels added by their controller, or all
// labels. A negative requirement (NotIn, DoesNotExist, ...) on a key absent from podLabels would match
// under labels.Selector.Matches, though the pods may carry the key; it is treated as not matching.
func selectorMatchesKnownLabels(selector labels.Selector, podLabels map[string]string) bool {
	reqs, selectable := selector.Requirements()
	if !selectable {
		return false
	}
	known := labels.Set(podLabels)
	for i := range reqs {
		req := &reqs[i]
		switch req.Operator() {
		case selection.NotIn, selection.NotEquals, selection.DoesNotExist:
			if !known.Has(req.Key()) {
				return false
			}
		}
		if !req.Matches(known) {
			return false
		}
	}
	return true
}

// selfAntiAffine reports whether aa's pod request's replicas repel one another, so at most one
// of them may be placed on a node.
func (aa *podReqAffinity) selfAntiAffine() bool {
	return aa.matches(aa)
}

// antiAffinityConflict reports whether placing aa's pod request on node would violate required hostname
// pod anti-affinity, either its own terms against pods already placed on node or theirs against it.
func antiAffinityConflict(aa *podReqAffinity, node *NodeResource) bool {
	for _, placed := range node.placedPods {
		if aa.matches(placed) || placed.matches(aa) {
			return true
		}
	}
	return false
}
