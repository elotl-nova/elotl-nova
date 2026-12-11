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

package main

import (
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/labels"
)

// affinityMatcher reports whether a host satisfies req's required pod affinity on the kubernetes.io/hostname
// topology key (one ESXi host): the host must run a powered-on VM, placed for another active request, whose request
// matches all of req's hostname affinity terms. As in the kube-scheduler and Nova, if no such VM runs anywhere in
// the cluster and req matches all its own terms, any host will do, so the first VM of a group that must share a
// host may go anywhere and the rest follow it. This is the VM-VM "keep together" rule. Nova checks it only among
// the requests it fits together (a vm-group); the placer also checks it against the VMs it placed for earlier
// requests. VMs the placer did not create have no request, so no labels, and match no term. requests maps request
// keys (see requestKey) to the active VM request Pods.
func affinityMatcher(req *corev1.Pod, inv *ClusterInventory, requests map[string]*corev1.Pod) func(Host) bool {
	terms := hostnameAffinityTerms(req)
	if len(terms) == 0 {
		return func(Host) bool { return true }
	}
	hosts := map[string]bool{}
	for host, others := range placedRequestsByHost(req, inv, requests) {
		for _, other := range others {
			if matchesAllTerms(req, terms, other) {
				hosts[host] = true
			}
		}
	}
	if len(hosts) == 0 && matchesAllTerms(req, terms, req) {
		return func(Host) bool { return true }
	}
	return func(h Host) bool { return hosts[h.Name] }
}

// hostnameAffinityTerms returns req's required pod affinity terms on kubernetes.io/hostname. As in Nova, terms
// with a nil label selector, which match no pods, are omitted.
func hostnameAffinityTerms(req *corev1.Pod) []*corev1.PodAffinityTerm {
	if req.Spec.Affinity == nil || req.Spec.Affinity.PodAffinity == nil {
		return nil
	}
	var terms []*corev1.PodAffinityTerm
	for i := range req.Spec.Affinity.PodAffinity.RequiredDuringSchedulingIgnoredDuringExecution {
		term := &req.Spec.Affinity.PodAffinity.RequiredDuringSchedulingIgnoredDuringExecution[i]
		if term.TopologyKey == corev1.LabelHostname && term.LabelSelector != nil {
			terms = append(terms, term)
		}
	}
	return terms
}

// matchesAllTerms reports whether pod matches every one of terms, owned by owner.
func matchesAllTerms(owner *corev1.Pod, terms []*corev1.PodAffinityTerm, pod *corev1.Pod) bool {
	for _, term := range terms {
		if !termCoversNamespace(term, owner.Namespace, pod.Namespace) {
			return false
		}
		selector, ok := termSelector(term, owner.Labels)
		if !ok || !selector.Matches(labels.Set(pod.Labels)) {
			return false
		}
	}
	return true
}
