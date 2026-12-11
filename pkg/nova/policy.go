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
	policyv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/policy/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/klog/v2"
)

func toSchedulePolicy(obj interface{}) *policyv1alpha1.SchedulePolicy {

	if obj == nil {
		return nil
	}

	unstr := obj.(*unstructured.Unstructured)
	policy := &policyv1alpha1.SchedulePolicy{}
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(unstr.UnstructuredContent(), policy); err != nil {
		return nil
	}

	return policy
}

func schedulePolicyMatchesNamespace(ns *corev1.Namespace, p *policyv1alpha1.SchedulePolicy) bool {
	if ns == nil {
		return true
	}
	s, err := cachedLabelSelectorAsSelector(&p.Spec.NamespaceSelector)
	if err != nil {
		klog.Errorf("cannot parse namespace selector: %s", err)
		return false
	}
	return s.Matches(labels.Set(ns.GetLabels()))
}
