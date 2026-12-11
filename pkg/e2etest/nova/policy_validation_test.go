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
	elotlk8s "github.com/elotl-nova/elotl-nova/pkg/kubernetes"
	"github.com/stretchr/testify/assert"
)

func TestSchedulePolicyValidationWebhook(t *testing.T) {
	f := NewKindFixture(t, 0)
	novaClient := f.ControlPlane().RuntimeClient()

	cases := []struct {
		reason      string
		filepath    string
		expectedErr string
	}{
		{
			reason:      "overrides topologyValue not unique",
			filepath:    "testdata/invalid-policies/overrides-invalid.yaml",
			expectedErr: "admission webhook \"schedulepolicy.nova.co\" denied the request: spec.spreadConstraints.overrides.topologyValue: Invalid value: \"kind-workload-1\": topologyValue has to be unique",
		},
		{
			reason:      "percentageSplit topologyValue not unique",
			filepath:    "testdata/invalid-policies/percentage-split-invalid.yaml",
			expectedErr: "admission webhook \"schedulepolicy.nova.co\" denied the request: spec.spreadConstraints.percentageSplit.topologyValue: Invalid value: {\"topologyValue\":\"kind-workload-1\",\"percentage\":40}: topologyValue has to be unique",
		},
		{
			reason:      "percentageSplit wrong mode",
			filepath:    "testdata/invalid-policies/percentage-split-wrong-mode.yaml",
			expectedErr: "admission webhook \"schedulepolicy.nova.co\" denied the request: spec.spreadConstraints.spreadMode: Forbidden: spreadMode is set to Duplicate but spec.SpreadConstraints.PercentageSplit is defined. Please remove spec.SpreadConstraints.PercentageSplit (because it is ignored in spreadMode Duplicate, or set .spec.SpreadConstraints.spreadMode to Divide",
		},
		{
			reason:      "spreadConstraints without groupBy",
			filepath:    "testdata/invalid-policies/spread-by-no-group.yaml",
			expectedErr: "admission webhook \"schedulepolicy.nova.co\" denied the request: spec.groupBy: Required value: spec.SpreadConstraints is only supported in group scheduling. Please set spec.groupBy field.",
		},
		{
			reason:      "overrides fieldPath is spec.replicas or spec.parallelism",
			filepath:    "testdata/invalid-policies/overrides-fieldpath-invalid.yaml",
			expectedErr: "admission webhook \"schedulepolicy.nova.co\" denied the request: [spec.spreadConstraints.overrides.resources.override.fieldPath: Forbidden: spec.replicas is not allowed to be override.fieldPath. Please use .spec.spreadConstraints.percentageSplit instead, spec.spreadConstraints.overrides.resources.override.fieldPath: Forbidden: spec.parallelism is not allowed to be override.fieldPath. Please use .spec.spreadConstraints.percentageSplit instead]",
		},
	}

	for _, tc := range cases {
		t.Run(tc.reason, func(t *testing.T) {
			schedulePolicy := &policyv1alpha1.SchedulePolicy{}
			ctx, cancel := defaultContext()
			defer cancel()
			elotlk8s.LoadResourceFromYaml(t, tc.filepath, schedulePolicy)
			err := novaClient.Create(ctx, schedulePolicy)
			assert.Error(t, err)
			assert.Equal(t, tc.expectedErr, err.Error())
			_ = novaClient.Delete(ctx, schedulePolicy)
		})
	}
}
