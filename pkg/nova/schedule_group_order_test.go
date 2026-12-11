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
	_ "embed"
	"testing"

	"github.com/stretchr/testify/assert"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

//go:embed testdata/orderpod.yaml
var orderPod []byte

//go:embed testdata/orderns.yaml
var orderNs []byte

func TestSortObjectsToSchedule(t *testing.T) {

	unstructPod, err := getUnstructuredFromYAML(orderPod)
	assert.NoError(t, err)
	unstructNs, err := getUnstructuredFromYAML(orderNs)
	assert.NoError(t, err)

	objsToSchedule := []*unstructured.Unstructured{unstructPod, unstructNs}

	sortedObjsToSchedule := sortObjectsToSchedule(objsToSchedule)

	assert.Equal(t, sortedObjsToSchedule[0].GetKind(), NamespaceKind)
	assert.Equal(t, sortedObjsToSchedule[1].GetKind(), PodKind)
}

func newUnstructuredOfKind(kind string) *unstructured.Unstructured {
	u := &unstructured.Unstructured{}
	u.SetKind(kind)
	return u
}

// A ComputeDomain must be created before the GPU workload/Deployment that references the
// ResourceClaimTemplate its controller auto-creates for the MNNVL IMEX channel, and after the
// ResourceClaimTemplate kind entry it is modeled alongside.
func TestSortObjectsToSchedule_ComputeDomainOrderedBeforeWorkload(t *testing.T) {
	objsToSchedule := []*unstructured.Unstructured{
		newUnstructuredOfKind(DeploymentKind),
		newUnstructuredOfKind(ComputeDomainKind),
		newUnstructuredOfKind(ResourceClaimTemplateKind),
	}

	sorted := sortObjectsToSchedule(objsToSchedule)

	assert.Equal(t, ResourceClaimTemplateKind, sorted[0].GetKind())
	assert.Equal(t, ComputeDomainKind, sorted[1].GetKind())
	assert.Equal(t, DeploymentKind, sorted[2].GetKind())
}

// kube-scheduler treats a pod whose PodGroup is missing as unschedulable, so a Workload and its PodGroup must be
// created before any workload whose pods join the group.
func TestSortObjectsToSchedule_WorkloadAndPodGroupOrderedBeforeWorkloads(t *testing.T) {
	objsToSchedule := []*unstructured.Unstructured{
		newUnstructuredOfKind(JobKind),
		newUnstructuredOfKind(PodKind),
		newUnstructuredOfKind(PodGroupKind),
		newUnstructuredOfKind(WorkloadKind),
		newUnstructuredOfKind(ResourceClaimTemplateKind),
	}

	sorted := sortObjectsToSchedule(objsToSchedule)

	assert.Equal(t, ResourceClaimTemplateKind, sorted[0].GetKind())
	assert.Equal(t, WorkloadKind, sorted[1].GetKind())
	assert.Equal(t, PodGroupKind, sorted[2].GetKind())
	assert.Equal(t, PodKind, sorted[3].GetKind())
	assert.Equal(t, JobKind, sorted[4].GetKind())
}
