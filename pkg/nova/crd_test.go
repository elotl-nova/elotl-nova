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

	"k8s.io/apimachinery/pkg/runtime/schema"

	elotlk8s "github.com/elotl-nova/elotl-nova/pkg/kubernetes"
	"github.com/stretchr/testify/assert"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
)

func TestIsElotlCrd(t *testing.T) {
	testCases := []struct {
		name       string
		yamlFile   string
		isElotlCrd bool
	}{
		{"not_elotl_crd", "testdata/countdown_crd.yaml", false},
		{"elotl_cluster_crd", "../../cmd/nova/scheduler/crds/cluster.elotl.co_clusters.yaml", true},
		{"elotl_policy_crd", "../../cmd/nova/scheduler/crds/policy.elotl.co_schedulepolicies.yaml", true},
		{"elotl_group_crd", "../../cmd/nova/scheduler/crds/policy.elotl.co_schedulegroups.yaml", true},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			crdDef := &apiextensionsv1.CustomResourceDefinition{}
			elotlk8s.LoadResourceFromYaml(t, testCase.yamlFile, crdDef)
			assert.Equal(t, testCase.isElotlCrd, isElotlCrd(crdDef))
		})
	}
}

func TestGetGVRsFromCrd(t *testing.T) {
	testCases := []struct {
		name        string
		yamlFile    string
		expectedGvr schema.GroupVersionResource
	}{
		{"not_elotl_crd", "testdata/countdown_crd.yaml", schema.GroupVersionResource{
			Group:    "stable.dwk",
			Version:  "v1",
			Resource: "countdowns"},
		},
		{"elotl_cluster_crd", "../../cmd/nova/scheduler/crds/cluster.elotl.co_clusters.yaml", schema.GroupVersionResource{
			Group:    "cluster.elotl.co",
			Version:  "v1alpha1",
			Resource: "clusters"}},
		{"elotl_policy_crd", "../../cmd/nova/scheduler/crds/policy.elotl.co_schedulepolicies.yaml", schema.GroupVersionResource{
			Group:    "policy.elotl.co",
			Version:  "v1alpha1",
			Resource: "schedulepolicies"}},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			crdDef := &apiextensionsv1.CustomResourceDefinition{}
			elotlk8s.LoadResourceFromYaml(t, testCase.yamlFile, crdDef)
			_, found := getGVRsFromCrd(crdDef, AllCRDVersions)[testCase.expectedGvr]
			assert.True(t, found)
		})
	}
}

func TestGetGVKsFromCrd(t *testing.T) {
	testCases := []struct {
		name        string
		yamlFile    string
		expectedGvk schema.GroupVersionKind
	}{
		{"not_elotl_crd", "testdata/countdown_crd.yaml", schema.GroupVersionKind{
			Group:   "stable.dwk",
			Version: "v1",
			Kind:    "Countdown"},
		},
		{"elotl_cluster_crd", "../../cmd/nova/scheduler/crds/cluster.elotl.co_clusters.yaml", schema.GroupVersionKind{
			Group:   "cluster.elotl.co",
			Version: "v1alpha1",
			Kind:    "Cluster"}},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			crdDef := &apiextensionsv1.CustomResourceDefinition{}
			elotlk8s.LoadResourceFromYaml(t, testCase.yamlFile, crdDef)
			_, found := getGVKsFromCrd(crdDef)[testCase.expectedGvk]
			assert.True(t, found)
		})
	}
}

func TestGetGVKsFromCrd_Nil(t *testing.T) {
	assert.Empty(t, getGVKsFromCrd(nil))
}
