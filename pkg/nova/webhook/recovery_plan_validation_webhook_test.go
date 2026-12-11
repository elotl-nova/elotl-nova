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

package webhook

import (
	"testing"

	recoveryv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/recovery/v1alpha1"
	"github.com/stretchr/testify/assert"
	batchv1 "k8s.io/api/batch/v1"
)

func TestValidateRecoveryPlanSteps(t *testing.T) {
	patch := &recoveryv1alpha1.PatchSpec{
		ObjectRefWithAPIVersion: recoveryv1alpha1.ObjectRefWithAPIVersion{
			APIVersion: "v1",
			Resource:   "configmaps",
			NamespacedName: recoveryv1alpha1.NamespacedName{
				Namespace: "bar",
				Name:      "foo",
			},
		},
	}
	readField := &recoveryv1alpha1.ReadFieldSpec{}
	job := &batchv1.JobSpec{}

	cases := []struct {
		name    string
		spec    recoveryv1alpha1.RecoveryPlanSpec
		errBody string // empty means the spec is valid
	}{
		{
			name: "recovery steps tries to patch recoveryplan",
			spec: recoveryv1alpha1.RecoveryPlanSpec{
				Steps: []recoveryv1alpha1.RecoveryStep{
					{
						Type: recoveryv1alpha1.PatchStep,
						Patch: &recoveryv1alpha1.PatchSpec{
							ObjectRefWithAPIVersion: recoveryv1alpha1.ObjectRefWithAPIVersion{
								APIVersion: "recovery.elotl.co/v1alpha",
								Resource:   "recoveryplans",
								NamespacedName: recoveryv1alpha1.NamespacedName{
									Namespace: "bar",
									Name:      "foo",
								},
							},
							PatchType: "",
						},
						Title: "",
					},
				},
			},
			errBody: "spec.steps.patch.resource: Forbidden: cannot patch recoveryplan fields in the recoveryplan.spec.steps",
		},
		{
			name: "one valid step of each type",
			spec: recoveryv1alpha1.RecoveryPlanSpec{
				Steps: []recoveryv1alpha1.RecoveryStep{
					{Type: recoveryv1alpha1.PatchStep, Patch: patch},
					{Type: recoveryv1alpha1.JobStep, Job: job},
					{Type: recoveryv1alpha1.ReadFieldStep, ReadField: readField},
				},
			},
		},
		{
			name: "step payload does not match its type",
			spec: recoveryv1alpha1.RecoveryPlanSpec{
				Steps: []recoveryv1alpha1.RecoveryStep{
					{Type: recoveryv1alpha1.ReadFieldStep, Patch: patch},
				},
			},
			errBody: "[spec.steps[0].readField: Required value: must be set for a step of type \"readField\", " +
				"spec.steps[0].patch: Forbidden: must not be set for a step of type \"readField\"]",
		},
		{
			name: "step has no payload",
			spec: recoveryv1alpha1.RecoveryPlanSpec{
				Steps: []recoveryv1alpha1.RecoveryStep{
					{Type: recoveryv1alpha1.PatchStep, Patch: patch},
					{Type: recoveryv1alpha1.JobStep},
				},
			},
			errBody: "spec.steps[1].job: Required value: must be set for a step of type \"job\"",
		},
		{
			name: "step has an extra payload",
			spec: recoveryv1alpha1.RecoveryPlanSpec{
				Steps: []recoveryv1alpha1.RecoveryStep{
					{Type: recoveryv1alpha1.JobStep, Job: job, ReadField: readField},
				},
			},
			errBody: "spec.steps[0].readField: Forbidden: must not be set for a step of type \"job\"",
		},
		{
			name: "step has an unknown type",
			spec: recoveryv1alpha1.RecoveryPlanSpec{
				Steps: []recoveryv1alpha1.RecoveryStep{
					{Type: "delete", Patch: patch},
				},
			},
			errBody: "spec.steps[0].type: Unsupported value: \"delete\": supported values: \"patch\", \"job\", \"readField\"",
		},
		{
			name: "step has no type",
			spec: recoveryv1alpha1.RecoveryPlanSpec{
				Steps: []recoveryv1alpha1.RecoveryStep{
					{Patch: patch},
				},
			},
			errBody: "spec.steps[0].type: Unsupported value: \"\": supported values: \"patch\", \"job\", \"readField\"",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ValidateRecoveryPlanSteps(tc.spec)
			if tc.errBody == "" {
				assert.Empty(t, got)
				return
			}
			assert.Equal(t, tc.errBody, got.ToAggregate().Error())
		})
	}
}
