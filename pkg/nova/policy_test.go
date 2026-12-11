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

	policyv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/policy/v1alpha1"
	"github.com/stretchr/testify/assert"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestSchedulePolicyMatchesNamespace(t *testing.T) {
	var namespaceAutoLabel = "kubernetes.io/metadata.name"
	ns1 := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: "namespace-1",
			Labels: map[string]string{
				namespaceAutoLabel: "namespace-1",
				"foo":              "bar",
			},
		},
	}
	ns2 := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: "namespace-2",
			Labels: map[string]string{
				namespaceAutoLabel: "namespace-2",
				"foo":              "bar",
			},
		},
	}
	ns3 := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: "namespace-3",
			Labels: map[string]string{
				namespaceAutoLabel: "namespace-3",
				"foo":              "bar2",
			},
		},
	}

	cases := []struct {
		name           string
		labelSelector  metav1.LabelSelector
		shouldMatch    []*corev1.Namespace
		shouldNotMatch []*corev1.Namespace
	}{
		{
			name: "single namespace matched by name",
			labelSelector: metav1.LabelSelector{
				MatchLabels: map[string]string{
					namespaceAutoLabel: "namespace-1",
				},
			},
			shouldMatch:    []*corev1.Namespace{ns1},
			shouldNotMatch: []*corev1.Namespace{ns2, ns3},
		},
		{
			name: "namespaces matched by labels",
			labelSelector: metav1.LabelSelector{
				MatchLabels: map[string]string{
					"foo": "bar",
				},
			},
			shouldMatch:    []*corev1.Namespace{ns1, ns2},
			shouldNotMatch: []*corev1.Namespace{ns3},
		},
		{
			name: "namespaces listed in match expressions",
			labelSelector: metav1.LabelSelector{
				MatchExpressions: []metav1.LabelSelectorRequirement{
					{
						Key:      namespaceAutoLabel,
						Operator: metav1.LabelSelectorOpIn,
						Values:   []string{"namespace-1", "namespace-3"},
					},
				},
			},
			shouldMatch:    []*corev1.Namespace{ns1, ns3},
			shouldNotMatch: []*corev1.Namespace{ns2},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := &policyv1alpha1.SchedulePolicy{
				Spec: policyv1alpha1.SchedulePolicySpec{NamespaceSelector: tc.labelSelector},
			}
			for _, n := range tc.shouldMatch {
				assert.True(t, schedulePolicyMatchesNamespace(n, p))
			}
			for _, n := range tc.shouldNotMatch {
				assert.False(t, schedulePolicyMatchesNamespace(n, p))
			}
		})
	}

}
