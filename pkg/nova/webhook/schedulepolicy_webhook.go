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

	v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	"github.com/elotl-nova/elotl-nova/pkg/apis/policy/v1alpha1"
)

const SchedulePolicyValidateEndpoint = "/validate-schedulepolicy"

const (
	OrderedSelectorExclusiveErrMsg  = "If ClusterSelector is used, OrderedClusterSelector should not be used"
	OrderedSelectorOneExprErrMsg    = "OrderedClusterSelector accepts only one MatchExpression"
	OrderedSelectorInOperatorErrMsg = "OrderedClusterSelector MatchExpression accepts only IN operator"
)

func NewHandler(scheme *runtime.Scheme) *SchedulePolicyValidatingAdmission {
	return &SchedulePolicyValidatingAdmission{admission.NewDecoder(scheme)}
}

type SchedulePolicyValidatingAdmission struct {
	admission.Decoder
}

func (s *SchedulePolicyValidatingAdmission) Handle(ctx context.Context, request admission.Request) admission.Response {

	klog.V(5).Infof("Handling schedule policy validation webhook")

	sp := &v1alpha1.SchedulePolicy{}
	if err := s.Decode(request, sp); err != nil {
		return admission.Errored(http.StatusBadRequest, err)
	}
	if sp.SpreadEnabled() {
		errs := ValidateSpreadConstraints(sp.Spec)
		if len(errs) != 0 {
			klog.Error(errs)
			return admission.Denied(errs.ToAggregate().Error())
		}

	}

	errs := ValidateClusterSelectorConstraints(sp.Spec)
	if len(errs) != 0 {
		klog.Error(errs)
		return admission.Denied(errs.ToAggregate().Error())
	}

	return admission.Allowed("")

}

func ValidateClusterSelectorConstraints(spec v1alpha1.SchedulePolicySpec) field.ErrorList {
	var allErrs field.ErrorList

	// if clusterSelector exists, orderClusterSelector should not be used
	if spec.ClusterSelector.Size() != 0 {
		if spec.OrderedClusterSelector.Size() != 0 {
			klog.Error(OrderedSelectorExclusiveErrMsg)
			fldPathValue := field.NewPath("spec").Child("OrderedClusterSelector")
			allErrs = append(allErrs, field.Forbidden(fldPathValue, OrderedSelectorExclusiveErrMsg))
			return allErrs
		}
	}

	// if OrderedClusterSelector exists, only 1 MatchExpression can be used
	if spec.OrderedClusterSelector.Size() != 0 {
		if len(spec.OrderedClusterSelector.MatchExpressions) != 1 {
			klog.Error(OrderedSelectorOneExprErrMsg)
			fldPathValue := field.NewPath("spec").Child("OrderedClusterSelector")
			allErrs = append(allErrs, field.Forbidden(fldPathValue, OrderedSelectorOneExprErrMsg))
			return allErrs
		}
	}

	// if OrderedClusterSelector exists, MatchExpression accepts only IN operator
	if spec.OrderedClusterSelector.Size() != 0 {
		if spec.OrderedClusterSelector.MatchExpressions[0].Operator != v1.LabelSelectorOpIn {
			klog.Error(OrderedSelectorInOperatorErrMsg)
			fldPathValue := field.NewPath("spec").Child("OrderedClusterSelector")
			allErrs = append(allErrs, field.Forbidden(fldPathValue, OrderedSelectorInOperatorErrMsg))
			return allErrs
		}
	}

	return allErrs
}

func ValidateSpreadConstraints(spec v1alpha1.SchedulePolicySpec) field.ErrorList {
	var allErrs field.ErrorList
	var replicaMaxPercentage int64 = 100
	var percentageSum int64 = 0
	overridesErrs := validateSpreadOverridesTopologyValue(spec)
	allErrs = append(allErrs, overridesErrs...)

	if groupByErr := validateSpreadAndGroup(spec); groupByErr != nil {
		allErrs = append(allErrs, groupByErr)
	}

	spreadModeErrs := validateSpreadMode(spec)
	allErrs = append(allErrs, spreadModeErrs...)

	overridesFieldPathErrs := validateSpreadOverridesFieldPaths(spec)
	allErrs = append(allErrs, overridesFieldPathErrs...)

	if len(spec.SpreadConstraints.PercentageSplit) == 0 {
		return allErrs
	}
	uniqueTopologyValues := make(map[string]struct{}, len(spec.SpreadConstraints.PercentageSplit))

	fldPathValue := field.NewPath("spec").Child("spreadConstraints").Child("percentageSplit").Child("topologyValue")
	for _, constraint := range spec.SpreadConstraints.PercentageSplit {
		percentageSum += constraint.Percentage
		if _, exists := uniqueTopologyValues[constraint.TopologyValue]; exists {
			allErrs = append(allErrs, field.Invalid(fldPathValue, constraint, "topologyValue has to be unique"))
		} else {
			uniqueTopologyValues[constraint.TopologyValue] = struct{}{}
		}
	}
	if percentageSum == replicaMaxPercentage {
		return allErrs
	}
	errMsg := fmt.Sprintf("percentageSplit sum is %d but it should be 100", percentageSum)
	fldPath := field.NewPath("spec").Child("spreadConstraints").Child("percentageSplit").Child("percentage")
	allErrs = append(allErrs, field.Invalid(fldPath, spec.SpreadConstraints.PercentageSplit, errMsg))
	return allErrs
}

func validateSpreadMode(spec v1alpha1.SchedulePolicySpec) field.ErrorList {
	var allErrs field.ErrorList
	modeFldPathValue := field.NewPath("spec").Child("spreadConstraints").Child("spreadMode")
	if spec.SpreadConstraints.SpreadMode == v1alpha1.SpreadModeDuplicate && len(spec.SpreadConstraints.PercentageSplit) > 0 {
		msg := fmt.Sprintf(
			"spreadMode is set to %s but spec.SpreadConstraints.PercentageSplit is defined. "+
				"Please remove spec.SpreadConstraints.PercentageSplit "+
				"(because it is ignored in spreadMode %s, "+
				"or set .spec.SpreadConstraints.spreadMode to %s",
			v1alpha1.SpreadModeDuplicate, v1alpha1.SpreadModeDuplicate, v1alpha1.SpreadModeDivide,
		)
		allErrs = append(allErrs, field.Forbidden(modeFldPathValue, msg))
	}
	return allErrs
}

func validateSpreadOverridesTopologyValue(spec v1alpha1.SchedulePolicySpec) field.ErrorList {
	var allErrs field.ErrorList
	fldPathValue := field.NewPath("spec").Child("spreadConstraints").Child("overrides").Child("topologyValue")
	if spec.SpreadConstraints.OverridesDefined() {
		uniqueTopologyValues := make(map[string]struct{}, len(spec.SpreadConstraints.Overrides))
		for _, override := range spec.SpreadConstraints.Overrides {
			if _, exists := uniqueTopologyValues[override.TopologyValue]; exists {
				allErrs = append(allErrs, field.Invalid(fldPathValue, override.TopologyValue, "topologyValue has to be unique"))
			} else {
				uniqueTopologyValues[override.TopologyValue] = struct{}{}
			}
		}
	}
	return allErrs
}

func validateSpreadOverridesFieldPaths(spec v1alpha1.SchedulePolicySpec) field.ErrorList {
	var allErrs field.ErrorList
	fldPathValue := field.NewPath("spec").Child("spreadConstraints").Child("overrides").Child("resources").Child("override").Child("fieldPath")
	if spec.SpreadConstraints.OverridesDefined() {
		for _, override := range spec.SpreadConstraints.Overrides {
			for _, res := range override.Resources {
				for _, resOverride := range res.Override {
					switch resOverride.FieldPath {
					case "spec.replicas":
						// don't allow for overriding replicas
						allErrs = append(allErrs, field.Forbidden(fldPathValue, "spec.replicas is not allowed to be override.fieldPath. Please use .spec.spreadConstraints.percentageSplit instead"))
					case "spec.parallelism":
						// don't allow for overriding parallelism
						allErrs = append(allErrs, field.Forbidden(fldPathValue, "spec.parallelism is not allowed to be override.fieldPath. Please use .spec.spreadConstraints.percentageSplit instead"))
					}
				}
			}
		}
	}
	return allErrs
}

func validateSpreadAndGroup(spec v1alpha1.SchedulePolicySpec) *field.Error {
	if spec.GroupBy == nil && spec.SpreadConstraints != nil {
		fldPathVal := field.NewPath("spec").Child("groupBy")
		return field.Required(fldPathVal, "spec.SpreadConstraints is only supported in group scheduling. Please set spec.groupBy field.")
	}
	return nil
}
