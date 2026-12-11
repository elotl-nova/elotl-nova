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
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/selection"
)

// antiAffinityMatcher reports whether a host is free of required pod anti-affinity conflicts on the
// kubernetes.io/hostname topology key (one ESXi host) between req and the requests of the powered-on VMs
// already on that host: req's terms must not match them, nor theirs req. This is the VM-VM "separate hosts"
// rule. Nova checks it only among the requests it fits together (a vm-group); the placer also checks it against
// the VMs it placed for earlier requests. VMs the placer did not create have no request, so no labels, and are
// not checked. requests maps request keys (see requestKey) to the active VM request Pods.
func antiAffinityMatcher(req *corev1.Pod, inv *ClusterInventory, requests map[string]*corev1.Pod) func(Host) bool {
	onHost := placedRequestsByHost(req, inv, requests)
	return func(h Host) bool {
		for _, other := range onHost[h.Name] {
			if hostnameAntiAffinityMatches(req, other) || hostnameAntiAffinityMatches(other, req) {
				return false
			}
		}
		return true
	}
}

// placedRequestsByHost returns, by host name, the active requests of the powered-on VMs the placer created in
// inv, other than req's.
func placedRequestsByHost(req *corev1.Pod, inv *ClusterInventory, requests map[string]*corev1.Pod) map[string][]*corev1.Pod {
	onHost := map[string][]*corev1.Pod{}
	for _, vm := range inv.VMs {
		key, ok := strings.CutPrefix(vm.Annotation, managedVMAnnotationPrefix)
		if !ok || !vm.PoweredOn || key == requestKey(req) {
			continue
		}
		if other, ok := requests[key]; ok {
			onHost[vm.HostName] = append(onHost[vm.HostName], other)
		}
	}
	return onHost
}

// hostnameAntiAffinityMatches reports whether any of owner's required pod anti-affinity terms on
// kubernetes.io/hostname matches pod. As in Nova, terms with a non-empty namespaceSelector match only the
// namespaces they list, since namespace labels are not looked up.
func hostnameAntiAffinityMatches(owner, pod *corev1.Pod) bool {
	if owner.Spec.Affinity == nil || owner.Spec.Affinity.PodAntiAffinity == nil {
		return false
	}
	for i := range owner.Spec.Affinity.PodAntiAffinity.RequiredDuringSchedulingIgnoredDuringExecution {
		term := &owner.Spec.Affinity.PodAntiAffinity.RequiredDuringSchedulingIgnoredDuringExecution[i]
		if term.TopologyKey != corev1.LabelHostname || term.LabelSelector == nil {
			continue // a nil label selector matches no pods
		}
		if !termCoversNamespace(term, owner.Namespace, pod.Namespace) {
			continue
		}
		selector, ok := termSelector(term, owner.Labels)
		if ok && selector.Matches(labels.Set(pod.Labels)) {
			return true
		}
	}
	return false
}

// termCoversNamespace reports whether term, owned by a pod in ownerNamespace, can match pods in namespace: an
// empty namespaceSelector matches all namespaces, listed namespaces match, and with neither, ownerNamespace does.
func termCoversNamespace(term *corev1.PodAffinityTerm, ownerNamespace, namespace string) bool {
	if s := term.NamespaceSelector; s != nil && len(s.MatchLabels) == 0 && len(s.MatchExpressions) == 0 {
		return true
	}
	if len(term.Namespaces) == 0 && term.NamespaceSelector == nil {
		return namespace == ownerNamespace
	}
	return slices.Contains(term.Namespaces, namespace)
}

// termSelector is term's label selector with its matchLabelKeys and mismatchLabelKeys applied to ownerLabels,
// as the API server does when the owning pod is created (so a no-op if it already did); keys ownerLabels lacks
// are skipped, as there.
func termSelector(term *corev1.PodAffinityTerm, ownerLabels map[string]string) (labels.Selector, bool) {
	selector, err := metav1.LabelSelectorAsSelector(term.LabelSelector)
	if err != nil {
		return nil, false
	}
	add := func(keys []string, op selection.Operator) bool {
		for _, key := range keys {
			value, ok := ownerLabels[key]
			if !ok {
				continue
			}
			req, err := labels.NewRequirement(key, op, []string{value})
			if err != nil {
				return false
			}
			selector = selector.Add(*req)
		}
		return true
	}
	if !add(term.MatchLabelKeys, selection.In) || !add(term.MismatchLabelKeys, selection.NotIn) {
		return nil, false
	}
	return selector, true
}
