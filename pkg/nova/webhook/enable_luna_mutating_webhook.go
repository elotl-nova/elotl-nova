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
	"strings"

	"encoding/json"

	"github.com/elotl-nova/elotl-nova/pkg/nova"

	rayv1 "github.com/ray-project/kuberay/ray-operator/apis/ray/v1"
	"gomodules.xyz/jsonpatch/v2"
	admissionv1 "k8s.io/api/admission/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

const EnableLunaMutatingEndpoint = "/enable-luna"

type EnableLunaMutatingAdmission struct {
	lunaManagementKey   string
	lunaManagementValue string
}

func NewEnableLunaHandler(lunaManagementKey, lunaManagementValue string) *EnableLunaMutatingAdmission {
	return &EnableLunaMutatingAdmission{lunaManagementKey: lunaManagementKey, lunaManagementValue: lunaManagementValue}
}

// For some cloud providers, reqName will be empty so we use objName instead; then if objName is not
// yet populated, we use altName (first container name for pods, which must have at least one container).
func getRequestName(reqName, objName, altName string) string {
	var requestName = reqName
	if requestName == "" {
		requestName = objName
	}
	if requestName == "" {
		requestName = altName
	}
	return requestName
}

func (r *EnableLunaMutatingAdmission) addLunaLabel(labels map[string]string) map[string]string {
	if labels == nil {
		labels = make(map[string]string, 1)
	}
	labels[r.lunaManagementKey] = r.lunaManagementValue
	return labels
}

func isSimpleKind(kind string) bool {
	switch kind {
	case nova.PodKind, nova.DeploymentKind, nova.StatefulSetKind,
		nova.ReplicaSetKind, nova.JobKind, nova.NIMServiceKind:
		return true
	}
	return false
}

type partialObject struct {
	Metadata struct {
		Name   string          `json:"name"`
		Labels json.RawMessage `json:"labels"`
	} `json:"metadata"`
	Spec struct {
		Containers []struct {
			Name string `json:"name"`
		} `json:"containers"`
		Labels   json.RawMessage `json:"labels"`
		Template struct {
			Metadata struct {
				Labels json.RawMessage `json:"labels"`
			} `json:"metadata"`
		} `json:"template"`
	} `json:"spec"`
}

func labelsPathForKind(kind string) string {
	switch kind {
	case nova.PodKind:
		return "/metadata/labels"
	case nova.DeploymentKind, nova.StatefulSetKind, nova.ReplicaSetKind, nova.JobKind:
		return "/spec/template/metadata/labels"
	case nova.NIMServiceKind:
		return "/spec/labels"
	default:
		return ""
	}
}

func labelsExistInPartial(partial *partialObject, kind string) bool {
	var raw json.RawMessage
	switch kind {
	case nova.PodKind:
		raw = partial.Metadata.Labels
	case nova.DeploymentKind, nova.StatefulSetKind, nova.ReplicaSetKind, nova.JobKind:
		raw = partial.Spec.Template.Metadata.Labels
	case nova.NIMServiceKind:
		raw = partial.Spec.Labels
	default:
		return false
	}
	return len(raw) > 0 && string(raw) != "null"
}

func nameFromPartial(partial *partialObject, reqName, kind string) string {
	objName := partial.Metadata.Name
	altName := ""
	if kind == nova.PodKind && len(partial.Spec.Containers) > 0 {
		altName = partial.Spec.Containers[0].Name
	}
	return getRequestName(reqName, objName, altName)
}

func (r *EnableLunaMutatingAdmission) buildDirectPatches(raw []byte, kind, reqName string) ([]jsonpatch.Operation, string, error) {
	var partial partialObject
	if err := json.Unmarshal(raw, &partial); err != nil {
		return nil, "", err
	}

	objectName := nameFromPartial(&partial, reqName, kind)
	labelsPath := labelsPathForKind(kind)
	exist := labelsExistInPartial(&partial, kind)

	return r.makeLabelPatch(labelsPath, exist), objectName, nil
}

func (r *EnableLunaMutatingAdmission) makeLabelPatch(labelsPath string, labelsExist bool) []jsonpatch.Operation {
	key := r.lunaManagementKey
	value := r.lunaManagementValue

	var patches []jsonpatch.Operation
	if labelsExist {
		patches = append(patches, jsonpatch.Operation{
			Operation: "add",
			Path:      labelsPath + "/" + jsonPointerEscape(key),
			Value:     value,
		})
	} else {
		patches = append(patches, jsonpatch.Operation{
			Operation: "add",
			Path:      labelsPath,
			Value:     map[string]interface{}{key: value},
		})
	}
	return patches
}

func jsonPointerEscape(s string) string {
	s = strings.ReplaceAll(s, "~", "~0")
	s = strings.ReplaceAll(s, "/", "~1")
	return s
}

func (r *EnableLunaMutatingAdmission) addRayClusterPodLabels(rayClusterSpec rayv1.RayClusterSpec) {
	headLabels := r.addLunaLabel(rayClusterSpec.HeadGroupSpec.Template.GetLabels())
	rayClusterSpec.HeadGroupSpec.Template.SetLabels(headLabels)
	for ind := range rayClusterSpec.WorkerGroupSpecs {
		workerLabels := r.addLunaLabel(rayClusterSpec.WorkerGroupSpecs[ind].Template.GetLabels())
		rayClusterSpec.WorkerGroupSpecs[ind].Template.SetLabels(workerLabels)
	}
}

func (r *EnableLunaMutatingAdmission) addRayJobSubmitterPodLabels(rayJobSpec *rayv1.RayJobSpec) {
	if rayJobSpec.SubmitterPodTemplate == nil {
		headImage := ""
		if containers := rayJobSpec.RayClusterSpec.HeadGroupSpec.Template.Spec.Containers; len(containers) > 0 {
			headImage = containers[0].Image
		}
		rayJobSpec.SubmitterPodTemplate = &corev1.PodTemplateSpec{Spec: corev1.PodSpec{
			Containers: []corev1.Container{
				{
					Name: "ray-job-submitter",
					// Use the image of the Ray head to be defensive against version mismatch issues
					Image: headImage,
					Resources: corev1.ResourceRequirements{
						Limits: corev1.ResourceList{
							corev1.ResourceCPU:    resource.MustParse("1"),
							corev1.ResourceMemory: resource.MustParse("1Gi"),
						},
						Requests: corev1.ResourceList{
							corev1.ResourceCPU:    resource.MustParse("500m"),
							corev1.ResourceMemory: resource.MustParse("200Mi"),
						},
					},
				},
			},
			RestartPolicy: corev1.RestartPolicyNever,
		}}
	}
	jobSubmitterLabels := r.addLunaLabel(rayJobSpec.SubmitterPodTemplate.GetLabels())
	rayJobSpec.SubmitterPodTemplate.SetLabels(jobSubmitterLabels)
}

// If the object being admitted to Nova CP contains pod(s) that Luna would consider for placement,
// create an updated version of the object that applies the Luna label to the pod specification.
// nolint:cyclop
func (r *EnableLunaMutatingAdmission) getLunaUpdates(req admission.Request) ([]byte, string, error) {
	var updatedObj []byte
	objectName := req.Name
	var err error

	switch req.Kind.Kind {
	case nova.RayClusterKind:
		var rayCluster rayv1.RayCluster
		if err = json.Unmarshal(req.Object.Raw, &rayCluster); err == nil {
			objectName = getRequestName(req.Name, rayCluster.Name, "")
			r.addRayClusterPodLabels(rayCluster.Spec)
			updatedObj, err = json.Marshal(rayCluster)
		}
	case nova.RayJobKind:
		var rayJob rayv1.RayJob
		if err = json.Unmarshal(req.Object.Raw, &rayJob); err == nil {
			objectName = getRequestName(req.Name, rayJob.Name, "")
			if rayJob.Spec.RayClusterSpec != nil {
				r.addRayClusterPodLabels(*rayJob.Spec.RayClusterSpec)
				if rayJob.Spec.SubmissionMode == rayv1.K8sJobMode {
					r.addRayJobSubmitterPodLabels(&rayJob.Spec)
				}
				updatedObj, err = json.Marshal(rayJob)
			}
		}
	case nova.RayServiceKind:
		var rayService rayv1.RayService
		if err = json.Unmarshal(req.Object.Raw, &rayService); err == nil {
			objectName = getRequestName(req.Name, rayService.Name, "")
			r.addRayClusterPodLabels(rayService.Spec.RayClusterSpec)
			updatedObj, err = json.Marshal(rayService)
		}
	default:
		klog.V(4).Infof("No luna patch needed for kind: %v", req.Kind.Kind)
	}

	return updatedObj, objectName, err
}

// NOTE: This method works around a problem observed when admission.PatchResponseFromRaw is applied to a
// RayCluster/RayJob/RayService object whose pod's template/metadata does not already exist.  A patch to
// add template metadata map is created but only contains a creationTimestamp entry and not a labels entry.
// Example of the operation of this workaround below:
// original ray patch = {add /spec/rayClusterConfig/headGroupSpec/template/metadata map[creationTimestamp:<nil>]}
// updated ray patch  = {add /spec/rayClusterConfig/headGroupSpec/template/metadata map[creationTimestamp:<nil> labels:map[elotl-luna:true]]}
// Strangely, the problem has only been observed for the headGroupSpec; the workerGroupSpecs patches (example below) are correctly generated.
// {add /spec/rayClusterConfig/workerGroupSpecs/0/template/metadata map[creationTimestamp:<nil> labels:map[elotl-luna:true]]}
// As time allows, I can talk with the Ray folks to understand if there's something they can do on their side to fix this.
func (r *EnableLunaMutatingAdmission) fixRayPatches(patches []jsonpatch.Operation) []jsonpatch.Operation {
	updatedPatches := make([]jsonpatch.Operation, len(patches))
	for i, patch := range patches {
		if strings.HasSuffix(patch.Path, "template/metadata") {
			v, ok := patch.Value.(map[string]interface{})
			if ok {
				if _, hasLabels := v["labels"]; !hasLabels {
					klog.Infof("original ray patch = %v", patch)
					lunaManagementMap := map[string]string{r.lunaManagementKey: r.lunaManagementValue}
					v["labels"] = lunaManagementMap
					klog.Infof("updated ray patch = %v", patch)
				}
			}
		}
		updatedPatches[i] = patch
	}
	return updatedPatches
}

func (r *EnableLunaMutatingAdmission) Handle(ctx context.Context, req admission.Request) admission.Response {
	var patches []jsonpatch.Operation
	var objectName string
	var err error

	if isSimpleKind(req.Kind.Kind) {
		// Fast path: build JSON Patches directly from raw bytes for simple kinds,
		// avoiding the full Unmarshal/Marshal/CreatePatch roundtrip.
		patches, objectName, err = r.buildDirectPatches(req.Object.Raw, req.Kind.Kind, req.Name)
	} else {
		// Ray kinds require the full roundtrip due to complex patch fixup needs.
		var updatedObj []byte
		updatedObj, objectName, err = r.getLunaUpdates(req)
		if err == nil && len(updatedObj) > 0 {
			patches, err = jsonpatch.CreatePatch(req.Object.Raw, updatedObj)
		}
	}

	if err != nil {
		return admission.Response{AdmissionResponse: admissionv1.AdmissionResponse{Result: &metav1.Status{Message: err.Error()}}}
	}
	if len(patches) == 0 {
		return admission.Response{AdmissionResponse: admissionv1.AdmissionResponse{Allowed: true}}
	}

	patchBytes, err := json.Marshal(patches)
	if err != nil {
		return admission.Response{AdmissionResponse: admissionv1.AdmissionResponse{Result: &metav1.Status{Message: err.Error()}}}
	}

	pt := admissionv1.PatchTypeJSONPatch
	response := admission.Response{
		AdmissionResponse: admissionv1.AdmissionResponse{
			Allowed:   true,
			PatchType: &pt,
			Patch:     patchBytes,
		},
	}

	if req.Kind.Kind == nova.RayClusterKind || req.Kind.Kind == nova.RayJobKind || req.Kind.Kind == nova.RayServiceKind {
		response.Patches = r.fixRayPatches(response.Patches)
	}
	klog.Infof("AdmissionReview Kind=%q\n"+
		"Namespace=%q "+
		"Name=%q/%q "+
		"UID=%v "+
		"patchOperation=%v "+
		"UserInfo=%v"+
		"AdmissionResponse=%v",
		req.Kind,
		req.Namespace,
		req.Namespace,
		objectName,
		req.UID,
		req.Operation,
		req.UserInfo,
		response.Patches)
	return response
}
