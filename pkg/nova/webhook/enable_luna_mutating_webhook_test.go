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
	"encoding/json"
	"testing"

	"github.com/elotl-nova/elotl-nova/pkg/nova"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gomodules.xyz/jsonpatch/v2"
	admissionv1 "k8s.io/api/admission/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

const (
	testLunaKey   = "elotl-luna"
	testLunaValue = "true"
)

func newTestHandler() *EnableLunaMutatingAdmission {
	return NewEnableLunaHandler(testLunaKey, testLunaValue)
}

// jsonPatchOp is a test helper for easier JSON Patch assertion.
type jsonPatchOp struct {
	Operation string      `json:"op"`
	Path      string      `json:"path"`
	Value     interface{} `json:"value"`
}

// toPatchOps converts jsonpatch.Operation slice to jsonPatchOp slice for assertions.
func toPatchOps(ops []jsonpatch.Operation) []jsonPatchOp {
	result := make([]jsonPatchOp, 0, len(ops))
	for _, op := range ops {
		result = append(result, jsonPatchOp{
			Operation: op.Operation,
			Path:      op.Path,
			Value:     op.Value,
		})
	}
	return result
}

func TestIsSimpleKind(t *testing.T) {
	simpleKinds := []string{"Pod", "Deployment", "StatefulSet", "ReplicaSet", "Job", "NIMService"}
	for _, kind := range simpleKinds {
		t.Run(kind, func(t *testing.T) {
			assert.True(t, isSimpleKind(kind))
		})
	}

	complexKinds := []string{"RayCluster", "RayJob", "RayService", "Service", "ConfigMap", ""}
	for _, kind := range complexKinds {
		t.Run(kind, func(t *testing.T) {
			assert.False(t, isSimpleKind(kind))
		})
	}
}

func TestLabelsPathForKind(t *testing.T) {
	tests := []struct {
		kind string
		path string
	}{
		{"Pod", "/metadata/labels"},
		{"Deployment", "/spec/template/metadata/labels"},
		{"StatefulSet", "/spec/template/metadata/labels"},
		{"ReplicaSet", "/spec/template/metadata/labels"},
		{"Job", "/spec/template/metadata/labels"},
		{"NIMService", "/spec/labels"},
		{"RayCluster", ""},
		{"", ""},
	}
	for _, tt := range tests {
		t.Run(tt.kind, func(t *testing.T) {
			assert.Equal(t, tt.path, labelsPathForKind(tt.kind))
		})
	}
}

func TestJsonPointerEscape(t *testing.T) {
	tests := []struct {
		input string
		want  string
	}{
		{"simple", "simple"},
		{"has/slash", "has~1slash"},
		{"has~tilde", "has~0tilde"},
		{"a/b~c", "a~1b~0c"},
		{"", ""},
	}
	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			assert.Equal(t, tt.want, jsonPointerEscape(tt.input))
		})
	}
}

func TestMakeLabelPatch(t *testing.T) {
	cases := []struct {
		name         string
		labelsPath   string
		labelsExist  bool
		patchPath    string
		hasLabelsMap bool
	}{
		{"Labels exist at metadata", "/metadata/labels", true, "/metadata/labels/" + testLunaKey, false},
		{"Labels do not exist at metadata", "/metadata/labels", false, "/metadata/labels", true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newTestHandler()
			patches := h.makeLabelPatch(tc.labelsPath, tc.labelsExist)

			require.Len(t, patches, 1)
			assert.Equal(t, "add", patches[0].Operation)
			assert.Equal(t, tc.patchPath, patches[0].Path)

			if tc.hasLabelsMap {
				valueMap, ok := patches[0].Value.(map[string]interface{})
				require.True(t, ok)
				assert.Equal(t, testLunaValue, valueMap[testLunaKey])
			} else {
				assert.Equal(t, testLunaValue, patches[0].Value)
			}
		})
	}
}

func TestBuildDirectPatches(t *testing.T) {
	cases := []struct {
		name         string
		kind         string
		raw          string
		reqName      string
		expectedErr  bool
		patchPath    string
		hasLabelsMap bool
		expectedName string
	}{
		// Patch generation — with existing labels
		{
			name:         "Pod with existing labels",
			kind:         nova.PodKind,
			raw:          `{"metadata":{"name":"my-pod","labels":{"app":"web"}},"spec":{"containers":[{"name":"nginx"}]}}`,
			reqName:      "req-name",
			patchPath:    "/metadata/labels/" + testLunaKey,
			expectedName: "req-name",
		},
		{
			name:         "Deployment with existing labels",
			kind:         nova.DeploymentKind,
			raw:          `{"metadata":{"name":"my-deploy"},"spec":{"template":{"metadata":{"labels":{"app":"web"}}}}}`,
			reqName:      "req-name",
			patchPath:    "/spec/template/metadata/labels/" + testLunaKey,
			expectedName: "req-name",
		},
		{
			name:         "NIMService with existing labels",
			kind:         nova.NIMServiceKind,
			raw:          `{"metadata":{"name":"my-nim"},"spec":{"labels":{"app":"nim"}}}`,
			reqName:      "req-name",
			patchPath:    "/spec/labels/" + testLunaKey,
			expectedName: "req-name",
		},

		// Patch generation — without labels
		{
			name:         "Pod without labels",
			kind:         nova.PodKind,
			raw:          `{"metadata":{"name":"my-pod"},"spec":{"containers":[{"name":"nginx"}]}}`,
			reqName:      "req-name",
			patchPath:    "/metadata/labels",
			hasLabelsMap: true,
			expectedName: "req-name",
		},
		{
			name:         "Deployment without labels",
			kind:         nova.DeploymentKind,
			raw:          `{"metadata":{"name":"my-deploy"},"spec":{"template":{"metadata":{}}}}`,
			reqName:      "req-name",
			patchPath:    "/spec/template/metadata/labels",
			hasLabelsMap: true,
			expectedName: "req-name",
		},
		{
			name:         "NIMService without labels",
			kind:         nova.NIMServiceKind,
			raw:          `{"metadata":{"name":"my-nim"},"spec":{}}`,
			reqName:      "req-name",
			patchPath:    "/spec/labels",
			hasLabelsMap: true,
			expectedName: "req-name",
		},

		// Error cases
		{
			name:        "invalid JSON",
			kind:        nova.PodKind,
			raw:         `not valid json`,
			reqName:     "req",
			expectedErr: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newTestHandler()
			patches, name, err := h.buildDirectPatches([]byte(tc.raw), tc.kind, tc.reqName)

			if tc.expectedErr {
				assert.Error(t, err)
				assert.Nil(t, patches)
				assert.Empty(t, name)
				return
			}

			require.NoError(t, err)

			if tc.expectedName != "" {
				assert.Equal(t, tc.expectedName, name)
			}

			if tc.patchPath != "" {
				po := toPatchOps(patches)
				require.Len(t, po, 1)
				assert.Equal(t, "add", po[0].Operation)
				assert.Equal(t, tc.patchPath, po[0].Path)

				if tc.hasLabelsMap {
					valueMap, ok := po[0].Value.(map[string]interface{})
					require.True(t, ok)
					assert.Equal(t, testLunaValue, valueMap[testLunaKey])
				} else {
					assert.Equal(t, testLunaValue, po[0].Value)
				}
			}
		})
	}
}

func TestLabelsExistInPartial(t *testing.T) {
	cases := []struct {
		name     string
		kind     string
		json     string
		expected bool
	}{
		// Pod: labels in metadata.labels
		{"Pod with labels", nova.PodKind, `{"metadata":{"labels":{"a":"b"}}}`, true},
		{"Pod without labels", nova.PodKind, `{"metadata":{}}`, false},
		{"Pod with null labels", nova.PodKind, `{"metadata":{"labels":null}}`, false},

		// Workload (Deployment): labels in spec.template.metadata.labels
		{"Deployment with labels", nova.DeploymentKind, `{"spec":{"template":{"metadata":{"labels":{"a":"b"}}}}}`, true},
		{"Deployment without labels", nova.DeploymentKind, `{"spec":{"template":{"metadata":{}}}}`, false},

		// NIMService: labels in spec.labels
		{"NIMService with labels", nova.NIMServiceKind, `{"spec":{"labels":{"a":"b"}}}`, true},
		{"NIMService without labels", nova.NIMServiceKind, `{"spec":{}}`, false},

		// Unknown kind always returns false
		{"UnknownKind", "UnknownKind", `{}`, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var p partialObject
			err := json.Unmarshal([]byte(tc.json), &p)
			require.NoError(t, err)
			assert.Equal(t, tc.expected, labelsExistInPartial(&p, tc.kind))
		})
	}
}

func TestNameFromPartial(t *testing.T) {
	cases := []struct {
		name     string
		json     string
		reqName  string
		kind     string
		expected string
	}{
		{"name from metadata", `{"metadata":{"name":"from-metadata"}}`, "", nova.DeploymentKind, "from-metadata"},
		{"fallback to reqName", `{"metadata":{}}`, "fallback-req", nova.DeploymentKind, "fallback-req"},
		{"Pod fallback to container", `{"metadata":{},"spec":{"containers":[{"name":"my-container"}]}}`, "", nova.PodKind, "my-container"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var p partialObject
			err := json.Unmarshal([]byte(tc.json), &p)
			require.NoError(t, err)
			assert.Equal(t, tc.expected, nameFromPartial(&p, tc.reqName, tc.kind))
		})
	}
}

func TestBuildDirectPatches_PatchesSerializeCorrectly(t *testing.T) {
	h := newTestHandler()
	raw := `{"metadata":{"name":"test","labels":{"app":"web"}},"spec":{"containers":[{"name":"c"}]}}`

	patches, _, err := h.buildDirectPatches([]byte(raw), nova.PodKind, "")
	require.NoError(t, err)

	patchBytes, err := json.Marshal(patches)
	require.NoError(t, err)

	var deserialized []jsonPatchOp
	err = json.Unmarshal(patchBytes, &deserialized)
	require.NoError(t, err)
	require.Len(t, deserialized, 1)
	assert.Equal(t, "add", deserialized[0].Operation)
	assert.Equal(t, "/metadata/labels/"+testLunaKey, deserialized[0].Path)
}

// makeRequest creates an admission.Request for testing the Handle method.
func makeRequest(kind string, raw []byte, name string) admission.Request {
	return admission.Request{
		AdmissionRequest: admissionv1.AdmissionRequest{
			Kind:   metav1.GroupVersionKind{Kind: kind},
			Name:   name,
			Object: runtime.RawExtension{Raw: raw},
		},
	}
}

// handleAndParsePatches calls Handle and unmarshals the response patches for assertion.
func handleAndParsePatches(t *testing.T, h *EnableLunaMutatingAdmission, req admission.Request) []jsonPatchOp {
	t.Helper()
	resp := h.Handle(context.Background(), req)
	require.True(t, resp.Allowed, "request should be allowed, got: %v", resp.Result)
	require.NotNil(t, resp.PatchType, "expected JSON patch response")
	require.NotEmpty(t, resp.Patch, "expected non-empty patch")

	var patches []jsonPatchOp
	err := json.Unmarshal(resp.Patch, &patches)
	require.NoError(t, err, "failed to unmarshal patches")
	return patches
}

func TestHandle(t *testing.T) {
	cases := []struct {
		name         string
		kind         string
		raw          string
		reqName      string
		patchPath    string
		hasLabelsMap bool
	}{

		{
			name:      "Pod with existing labels",
			kind:      nova.PodKind,
			raw:       `{"metadata":{"name":"pod1","labels":{"app":"web"}},"spec":{"containers":[{"name":"c1"}]}}`,
			reqName:   "pod1",
			patchPath: "/metadata/labels/" + testLunaKey,
		},
		{name: "Pod without labels",
			kind:         nova.PodKind,
			raw:          `{"metadata":{"name":"pod1"},"spec":{"containers":[{"name":"c1"}]}}`,
			reqName:      "pod1",
			patchPath:    "/metadata/labels",
			hasLabelsMap: true,
		},
		{name: "Pod with empty reqName falls back to container",
			kind:         nova.PodKind,
			raw:          `{"metadata":{},"spec":{"containers":[{"name":"first-container"}]}}`,
			reqName:      "",
			patchPath:    "/metadata/labels",
			hasLabelsMap: true,
		},
		{
			name:      "Deployment with existing labels",
			kind:      nova.DeploymentKind,
			raw:       `{"metadata":{"name":"deploy1"},"spec":{"template":{"metadata":{"labels":{"app":"web"}}}}}`,
			reqName:   "deploy1",
			patchPath: "/spec/template/metadata/labels/" + testLunaKey,
		},
		{name: "Deployment without labels",
			kind:         nova.DeploymentKind,
			raw:          `{"metadata":{"name":"deploy1"},"spec":{"template":{"metadata":{}}}}`,
			reqName:      "deploy1",
			patchPath:    "/spec/template/metadata/labels",
			hasLabelsMap: true,
		},
		{
			name:      "StatefulSet with existing labels",
			kind:      nova.StatefulSetKind,
			raw:       `{"metadata":{"name":"ss1"},"spec":{"template":{"metadata":{"labels":{"role":"db"}}}}}`,
			reqName:   "ss1",
			patchPath: "/spec/template/metadata/labels/" + testLunaKey,
		},
		{name: "StatefulSet without labels",
			kind:         nova.StatefulSetKind,
			raw:          `{"metadata":{"name":"ss1"},"spec":{"template":{"metadata":{}}}}`,
			reqName:      "ss1",
			patchPath:    "/spec/template/metadata/labels",
			hasLabelsMap: true,
		},
		{
			name:      "ReplicaSet with existing labels",
			kind:      nova.ReplicaSetKind,
			raw:       `{"metadata":{"name":"rs1"},"spec":{"template":{"metadata":{"labels":{"app":"test"}}}}}`,
			reqName:   "rs1",
			patchPath: "/spec/template/metadata/labels/" + testLunaKey,
		},
		{name: "ReplicaSet without labels",
			kind:         nova.ReplicaSetKind,
			raw:          `{"metadata":{"name":"rs1"},"spec":{"template":{"metadata":{}}}}`,
			reqName:      "rs1",
			patchPath:    "/spec/template/metadata/labels",
			hasLabelsMap: true,
		},
		{
			name:      "Job with existing labels",
			kind:      nova.JobKind,
			raw:       `{"metadata":{"name":"job1"},"spec":{"template":{"metadata":{"labels":{"job":"batch"}}}}}`,
			reqName:   "job1",
			patchPath: "/spec/template/metadata/labels/" + testLunaKey,
		},
		{name: "Job without labels",
			kind:         nova.JobKind,
			raw:          `{"metadata":{"name":"job1"},"spec":{"template":{"metadata":{}}}}`,
			reqName:      "job1",
			patchPath:    "/spec/template/metadata/labels",
			hasLabelsMap: true,
		},
		{
			name:      "NIMService with existing labels",
			kind:      nova.NIMServiceKind,
			raw:       `{"metadata":{"name":"nim1"},"spec":{"labels":{"app":"nim"}}}`,
			reqName:   "nim1",
			patchPath: "/spec/labels/" + testLunaKey,
		},
		{name: "NIMService without labels",
			kind:         nova.NIMServiceKind,
			raw:          `{"metadata":{"name":"nim1"},"spec":{}}`,
			reqName:      "nim1",
			patchPath:    "/spec/labels",
			hasLabelsMap: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newTestHandler()
			patches := handleAndParsePatches(t, h, makeRequest(tc.kind, []byte(tc.raw), tc.reqName))

			require.Len(t, patches, 1)
			assert.Equal(t, "add", patches[0].Operation)
			assert.Equal(t, tc.patchPath, patches[0].Path)

			if tc.hasLabelsMap {
				valueMap, ok := patches[0].Value.(map[string]interface{})
				require.True(t, ok)
				assert.Equal(t, testLunaValue, valueMap[testLunaKey])
			} else {
				assert.Equal(t, testLunaValue, patches[0].Value)
			}
		})
	}
}
