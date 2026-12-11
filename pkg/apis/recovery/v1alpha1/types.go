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

package v1alpha1

import (
	batchv1 "k8s.io/api/batch/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
)

type ResourceSelectors struct {
	LabelSelectors []metav1.LabelSelector `json:"labelSelectors"`
}

// RecoveryStepType represents type of given recovery step. Available steps are:
// - patch
// - job
// - readField
// patch type steps describe
type RecoveryStepType string

const (
	PatchStep     RecoveryStepType = "patch"
	JobStep       RecoveryStepType = "job"
	ReadFieldStep RecoveryStepType = "readField"
)

type NamespacedName struct {
	Namespace string `json:"namespace,omitempty"`
	Name      string `json:"name"`
}

type ObjectRefWithAPIVersion struct {
	APIVersion     string `json:"apiVersion"`
	Resource       string `json:"resource" protobuf:"bytes,3,opt,name=resource"`
	NamespacedName `json:",inline"`
}

type ReferenceValue struct {
	Object ObjectRefWithAPIVersion `json:"object"`
	Path   string                  `json:"path"`
}

// +kubebuilder:object:generate=false
// +k8s:deepcopy-gen=false
type PatchOverride struct {
	Raw interface{} `json:"raw,omitempty"`
}

type OverrideInObj struct {
	// FieldPath is a jsonpath string.
	// Field paths reference a field within a Kubernetes object via a simple string. API conventions describe the syntax as "standard JavaScript syntax for accessing that field, assuming the JSON object was transformed into a JavaScript object, without the leading dot, such as metadata.name".
	// Valid examples:
	// * metadata.name * spec.containers[0].name * data[.config.yml] * metadata.annotations['crossplane.io/external-name'] * spec.items[0][8] * apiVersion * [42]
	// Invalid examples:
	// * .metadata.name - Leading period. * metadata..name - Double period. * metadata.name. - Trailing period. * spec.containers[] - Empty brackets. * spec.containers.[0].name - Period before open bracket.
	// https://github.com/kubernetes/community/blob/61f3d0/contributors/devel/sig-architecture/api-conventions.md#selecting-fields
	FieldPath string `json:"fieldPath"`

	// +kubebuilder:pruning:PreserveUnknownFields
	Value *runtime.RawExtension `json:"value"`
}

// PatchSpec describes patch to be applied as this step of recovery
type PatchSpec struct {
	ObjectRefWithAPIVersion `json:",inline"`
	Override                OverrideInObj   `json:"override"`
	PatchType               types.PatchType `json:"patchType"`
}

// JobSpec describes job configuration to be run as this step of recovery
type JobSpec struct {
	Image string `json:"image"`
}

// ReadFieldSpec describes field of some object that should be exported to recovery variables
type ReadFieldSpec struct {
	ObjectRefWithAPIVersion `json:",inline"`
	FieldPath               string `json:"fieldPath"`
	OutputKey               string `json:"outputKey"`
}

// RecoveryStep describes single recovery step
type RecoveryStep struct {
	Type RecoveryStepType `json:"type"`

	// +optional
	Patch *PatchSpec `json:"patch,omitempty"`

	// +optional
	Job *batchv1.JobSpec `json:"job,omitempty"`

	// +optional
	ReadField *ReadFieldSpec `json:"readField,omitempty"`

	// +optional
	Title string `json:"title,omitempty"`
}

// RecoveryPlanSpec provides a configuration to define:
// - list of alert labels that have to match incomming alert
// - list of recovery steps to execute as part of this recovery plan
type RecoveryPlanSpec struct {
	// AlertLabels defines a map of alert labels for which this plan should be used
	AlertLabels map[string]string `json:"alertLabels"`
	// Steps is a list of RecoveryStep.
	Steps []RecoveryStep `json:"steps"`
}

// RecoveryPlan enables user to define recovery plan for incomming alert that matches specified labels.
// +genclient
// +genclient:nonNamespaced
// +kubebuilder:resource:scope="Cluster"
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +kubebuilder:printcolumn:name="Alert Labels",type="string",JSONPath=".spec.alertLabels"
// +kubebuilder:printcolumn:name="Title",type="string",JSONPath=".spec.steps[*].title"
type RecoveryPlan struct {
	metav1.TypeMeta `json:",inline"`
	// +optional
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec RecoveryPlanSpec `json:"spec"`
}

// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
type RecoveryPlanList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`

	Items []RecoveryPlan `json:"items"`
}

var RecoveryPlanGVR = schema.GroupVersionResource{
	Group:    "recovery.elotl.co",
	Version:  "v1alpha1",
	Resource: "recoveryplans",
}

var RecoveryRunGVR = schema.GroupVersionResource{
	Group:    "recovery.elotl.co",
	Version:  "v1alpha1",
	Resource: "recoveryruns",
}

var ReceivedAlertGVR = schema.GroupVersionResource{
	Group:    "recovery.elotl.co",
	Version:  "v1alpha1",
	Resource: "receivedalerts",
}

type AlertSpec struct {
	Name   string            `json:"name"`
	Labels map[string]string `json:"labels"`
}

// RecoveryRunSpec stores information about
// - alert that's being handeled
// - matched RecoveryPlan
type RecoveryRunSpec struct {
	AlertSpec AlertSpec `json:"alertSpec"`

	// Steps is a list of RecoveryStep.
	// +optional
	Steps []RecoveryStep `json:"steps,omitempty"`
}

type RecoveryPhase string

const (
	RecoveryPlanned    RecoveryPhase = "Planned"
	RecoveryInProgress RecoveryPhase = "InProgress"
	RecoveryCompleted  RecoveryPhase = "Completed"
)

type RecoveryConditionType string

const (
	RecoveryRunSuccess RecoveryConditionType = "Success"
	RecoveryRunFailure RecoveryConditionType = "Failure"
)

type RecoveryConditionStatus string

// RecoveryCondition contains details for the current condition of this RecoveryRun.
type RecoveryCondition struct {
	// Type is the type of the condition.
	Type RecoveryConditionType `json:"type" protobuf:"bytes,1,opt,name=type,casttype=RecoveryConditionType"`
	// Status is the status of the condition.
	// Can be True, False, Unknown.
	Status RecoveryConditionStatus `json:"status" protobuf:"bytes,2,opt,name=status,casttype=RecoveryConditionStatus"`
	// Last time we probed the condition.
	// +optional
	LastProbeTime metav1.Time `json:"lastProbeTime,omitempty" protobuf:"bytes,3,opt,name=lastProbeTime"`
	// Last time the condition transitioned from one status to another.
	// +optional
	LastTransitionTime metav1.Time `json:"lastTransitionTime,omitempty" protobuf:"bytes,4,opt,name=lastTransitionTime"`
	// Unique, one-word, CamelCase reason for the condition's last transition.
	// +optional
	Reason string `json:"reason,omitempty" protobuf:"bytes,5,opt,name=reason"`
	// Human-readable message indicating details about last transition.
	// +optional
	Message string `json:"message,omitempty" protobuf:"bytes,6,opt,name=message"`
}

type RecoveryRunValues map[string]string

// RecoveryRunStatus tracks recovery status
// TODO: rethink which fields should be optional and which not
type RecoveryRunStatus struct {
	// +optional
	Values RecoveryRunValues `json:"values"`

	// +optional
	Phase RecoveryPhase `json:"phase,omitempty" protobuf:"bytes,1,opt,name=phase,casttype=RecoveryPhase"`
	// Current service state of recovery.
	// +optional
	// +patchMergeKey=type
	// +patchStrategy=merge
	Conditions []RecoveryCondition `json:"conditions,omitempty" patchStrategy:"merge" patchMergeKey:"type" protobuf:"bytes,2,rep,name=conditions"`
	// A human readable message indicating details about why recovery is in this condition.
	// +optional
	Message string `json:"message,omitempty" protobuf:"bytes,3,opt,name=message"`
	// A brief CamelCase message indicating details about why recovery is in this state.
	// +optional
	Reason string `json:"reason,omitempty" protobuf:"bytes,4,opt,name=reason"`
}

// RecoveryRun is fully managed by Nova and allows user to track status and progress of given RecoveryPlan execution.
// +genclient
// +genclient:nonNamespaced
// +kubebuilder:resource:scope="Cluster"
// +kubebuilder:subresource:status
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +kubebuilder:printcolumn:name="Alert Name",type="string",JSONPath=".spec.alertSpec.name"
// +kubebuilder:printcolumn:name="Alert Labels",type="string",JSONPath=".spec.alertSpec.labels"
// +kubebuilder:printcolumn:name="Recovery Phase",type="string",JSONPath=".status.phase"
type RecoveryRun struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   RecoveryRunSpec   `json:"spec,omitempty"`
	Status RecoveryRunStatus `json:"status,omitempty"`
}

// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
type RecoveryRunList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`

	Items []RecoveryRun `json:"items"`
}

// ReceivedAlertSpec defines the desired state of ReceivedAlert
type ReceivedAlertSpec struct {
	// Labels stores alert labels from alerting system
	Labels map[string]string `json:"labels"`
}

// ReceivedAlertStatus defines the observed state of ReceivedAlert
type ReceivedAlertStatus struct {
	Processed bool `json:"processed"`
}

// ReceivedAlert tracks each alert received by Nova
// +genclient
// +genclient:nonNamespaced
// +kubebuilder:resource:scope="Cluster"
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +kubebuilder:printcolumn:name="Processed",type="boolean",JSONPath=".status.processed",description="Alert Processed"
// +kubebuilder:printcolumn:name="Alert Labels",type="string",JSONPath=".spec.labels"
type ReceivedAlert struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   ReceivedAlertSpec   `json:"spec,omitempty"`
	Status ReceivedAlertStatus `json:"status,omitempty"`
}

// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
type ReceivedAlertList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []ReceivedAlert `json:"items"`
}
