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
	"context"
	"fmt"
	"net/http"

	"k8s.io/apimachinery/pkg/runtime"

	recoveryv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/recovery/v1alpha1"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

const RecoveryPlanValidateEndpoint = "/validate-recoveryplan"

type RecoveryPlanValidatingAdmission struct {
	admission.Decoder
}

func NewRecoveryPlanHandler(scheme *runtime.Scheme) *RecoveryPlanValidatingAdmission {
	return &RecoveryPlanValidatingAdmission{admission.NewDecoder(scheme)}
}

func (r *RecoveryPlanValidatingAdmission) Handle(ctx context.Context, request admission.Request) admission.Response {
	rp := &recoveryv1alpha1.RecoveryPlan{}
	if err := r.Decode(request, rp); err != nil {
		return admission.Errored(http.StatusBadRequest, err)
	}
	errs := ValidateRecoveryPlanSteps(rp.Spec)
	if len(errs) != 0 {
		klog.Error(errs)
		return admission.Denied(errs.ToAggregate().Error())
	}

	return admission.Allowed("")

}

func ValidateRecoveryPlanSteps(spec recoveryv1alpha1.RecoveryPlanSpec) field.ErrorList {
	var allErrs field.ErrorList
	modeFldPathValue := field.NewPath("spec").Child("steps").Child("patch").Child("resource")
	for i, step := range spec.Steps {
		allErrs = append(allErrs, validateRecoveryStepPayload(step, field.NewPath("spec").Child("steps").Index(i))...)
		if step.Patch != nil {
			if step.Patch.Resource == "recoveryplans" {
				allErrs = append(allErrs, field.Forbidden(modeFldPathValue, "cannot patch recoveryplan fields in the recoveryplan.spec.steps"))
			}
		}
	}
	return allErrs
}

// validateRecoveryStepPayload checks that a step sets exactly the
// payload matching its Type.  The RecoveryRun controller dispatches on
// Type alone and dereferences that payload, so a mismatched step would
// otherwise pass admission and panic the controller when the plan runs.
func validateRecoveryStepPayload(step recoveryv1alpha1.RecoveryStep, path *field.Path) field.ErrorList {
	var allErrs field.ErrorList
	payloads := map[recoveryv1alpha1.RecoveryStepType]bool{
		recoveryv1alpha1.PatchStep:     step.Patch != nil,
		recoveryv1alpha1.JobStep:       step.Job != nil,
		recoveryv1alpha1.ReadFieldStep: step.ReadField != nil,
	}
	isSet, known := payloads[step.Type]
	if !known {
		return append(allErrs, field.NotSupported(path.Child("type"), step.Type, []string{
			string(recoveryv1alpha1.PatchStep),
			string(recoveryv1alpha1.JobStep),
			string(recoveryv1alpha1.ReadFieldStep),
		}))
	}
	if !isSet {
		allErrs = append(allErrs, field.Required(path.Child(string(step.Type)),
			fmt.Sprintf("must be set for a step of type %q", step.Type)))
	}
	for _, other := range []recoveryv1alpha1.RecoveryStepType{
		recoveryv1alpha1.PatchStep, recoveryv1alpha1.JobStep, recoveryv1alpha1.ReadFieldStep,
	} {
		if other != step.Type && payloads[other] {
			allErrs = append(allErrs, field.Forbidden(path.Child(string(other)),
				fmt.Sprintf("must not be set for a step of type %q", step.Type)))
		}
	}
	return allErrs
}
