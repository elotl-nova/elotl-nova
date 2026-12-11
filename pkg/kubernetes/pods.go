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
	apiv1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/component-helpers/scheduling/corev1/nodeaffinity"
	"k8s.io/klog/v2"
)

// PodToleratesNodeTaints reports whether the pod tolerates every NoSchedule and NoExecute taint on the node,
// matching kube-scheduler's TaintToleration filter. PreferNoSchedule taints only affect scoring, so they are ignored.
func PodToleratesNodeTaints(podSpec *apiv1.PodSpec, nodeTaints []apiv1.Taint) bool {
	for i := range nodeTaints {
		taint := &nodeTaints[i]
		if taint.Effect != apiv1.TaintEffectNoSchedule && taint.Effect != apiv1.TaintEffectNoExecute {
			continue
		}
		if !podToleratesTaint(podSpec.Tolerations, taint) {
			return false
		}
	}
	return true
}

func podToleratesTaint(tolerations []apiv1.Toleration, taint *apiv1.Taint) bool {
	for i := range tolerations {
		if tolerations[i].ToleratesTaint(klog.Background(), taint, true) {
			return true
		}
	}
	return false
}

func PodSelectsNodeLabels(podSpec *apiv1.PodSpec, nodeLabels map[string]string) bool {
	if len(podSpec.NodeSelector) == 0 {
		return true
	}
	if len(podSpec.NodeSelector) > len(nodeLabels) {
		return false
	}

	for podKey, podValue := range podSpec.NodeSelector {
		if nodeValue, ok := nodeLabels[podKey]; !ok || nodeValue != podValue {
			return false
		}
	}
	return true
}

// RequiredNodeAffinity parses the pod's required node affinity (requiredDuringSchedulingIgnoredDuringExecution)
// into a selector for NodeMatchesAffinity, or returns nil if the pod has none. Preferred node affinity terms
// do not affect fit and are ignored. Parse once per pod spec and reuse the result across nodes.
func RequiredNodeAffinity(podSpec *apiv1.PodSpec) *nodeaffinity.LazyErrorNodeSelector {
	if podSpec.Affinity == nil || podSpec.Affinity.NodeAffinity == nil ||
		podSpec.Affinity.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution == nil {
		return nil
	}
	return nodeaffinity.NewLazyErrorNodeSelector(podSpec.Affinity.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution)
}

// NodeMatchesAffinity reports whether a node with the given name and labels satisfies required, a selector
// from RequiredNodeAffinity, using the same matching semantics as kube-scheduler. A nil selector matches
// every node. nodeSelector is checked separately by PodSelectsNodeLabels.
func NodeMatchesAffinity(required *nodeaffinity.LazyErrorNodeSelector, nodeName string, nodeLabels map[string]string) bool {
	if required == nil {
		return true
	}
	node := &apiv1.Node{ObjectMeta: metav1.ObjectMeta{Name: nodeName, Labels: nodeLabels}}
	match, err := required.Match(node)
	if err != nil {
		// Match only returns an error when no valid term matched; like kube-scheduler, treat it as no match.
		klog.V(4).Infof("invalid required node affinity, treating node %s as not matching: %v", nodeName, err)
		return false
	}
	return match
}

func IsPodUnschedulable(podStatus *apiv1.PodStatus) bool {
	for _, podCondition := range podStatus.Conditions {
		if podCondition.Status == apiv1.ConditionFalse &&
			podCondition.Reason == apiv1.PodReasonUnschedulable &&
			podCondition.Type == apiv1.PodScheduled {
			return true
		}
	}
	return false
}
