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

	recoveryv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/recovery/v1alpha1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
)

func toUnstructuredObj(t *testing.T, obj interface{}) *unstructured.Unstructured {
	t.Helper()
	content, err := runtime.DefaultUnstructuredConverter.ToUnstructured(obj)
	if err != nil {
		t.Fatalf("failed to convert to unstructured: %v", err)
	}
	return &unstructured.Unstructured{Object: content}
}

func TestIsMapSubset(t *testing.T) {
	if isMapSubset(map[string]string{"empty": ""}, map[string]string{}) {
		t.Fatal("expected absent empty-valued label not to match")
	}
	if !isMapSubset(map[string]string{"empty": ""}, map[string]string{"empty": ""}) {
		t.Fatal("expected present empty-valued label to match")
	}
}

func TestMatchRecoveryPlan(t *testing.T) {
	tests := []struct {
		name        string
		alertLabels map[string]string
		specLabels  map[string]string
		plans       []*recoveryv1alpha1.RecoveryPlan
		wantName    string
		wantErr     bool
	}{
		{
			name:        "metadata labels empty; matches plan whose AlertLabels are a subset of spec labels",
			alertLabels: nil,
			specLabels:  map[string]string{"severity": "critical", "env": "prod"},
			plans: []*recoveryv1alpha1.RecoveryPlan{
				{TypeMeta: metav1.TypeMeta{Kind: "RecoveryPlan"}, ObjectMeta: metav1.ObjectMeta{Name: "plan-a"},
					Spec: recoveryv1alpha1.RecoveryPlanSpec{AlertLabels: map[string]string{"env": "stage"}}},
				{TypeMeta: metav1.TypeMeta{Kind: "RecoveryPlan"}, ObjectMeta: metav1.ObjectMeta{Name: "plan-b"},
					Spec: recoveryv1alpha1.RecoveryPlanSpec{AlertLabels: map[string]string{"env": "prod"}}},
			},
			wantName: "plan-b",
		},
		{
			name:        "plan requires label the alert lacks; falls through, returns error",
			alertLabels: map[string]string{"unused": "x"},
			specLabels:  map[string]string{"severity": "warning"},
			plans: []*recoveryv1alpha1.RecoveryPlan{
				{TypeMeta: metav1.TypeMeta{Kind: "RecoveryPlan"}, ObjectMeta: metav1.ObjectMeta{Name: "plan-a"},
					Spec: recoveryv1alpha1.RecoveryPlanSpec{AlertLabels: map[string]string{"env": "prod"}}},
			},
			wantErr: true,
		},
		{
			name:        "plan with exact subset preferred over broader plan",
			alertLabels: nil,
			specLabels:  map[string]string{"severity": "critical", "env": "prod"},
			plans: []*recoveryv1alpha1.RecoveryPlan{
				{TypeMeta: metav1.TypeMeta{Kind: "RecoveryPlan"}, ObjectMeta: metav1.ObjectMeta{Name: "plan-vague"},
					Spec: recoveryv1alpha1.RecoveryPlanSpec{AlertLabels: map[string]string{"env": "stage"}}},
				{TypeMeta: metav1.TypeMeta{Kind: "RecoveryPlan"}, ObjectMeta: metav1.ObjectMeta{Name: "plan-exact"},
					Spec: recoveryv1alpha1.RecoveryPlanSpec{AlertLabels: map[string]string{"severity": "critical"}}},
			},
			wantName: "plan-exact",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			alert := &recoveryv1alpha1.ReceivedAlert{
				ObjectMeta: metav1.ObjectMeta{Name: "alert-1"},
				Spec:       recoveryv1alpha1.ReceivedAlertSpec{Labels: tt.specLabels},
			}
			alert.Labels = tt.alertLabels

			planObjs := make([]runtime.Object, 0, len(tt.plans))
			for _, plan := range tt.plans {
				planObjs = append(planObjs, toUnstructuredObj(t, plan))
			}

			got, err := matchRecoveryPlan(alert, planObjs)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("expected error, got plan %+v", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got == nil || got.Name != tt.wantName {
				t.Fatalf("expected plan %q, got %+v", tt.wantName, got)
			}
		})
	}
}
