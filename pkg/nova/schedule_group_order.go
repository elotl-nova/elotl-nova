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
	"math"
	"sort"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// Order in which Nova control plane scheduler places kinds belonging to the same schedulegroup;
// applied during scheduling and not guaranteed if objects are added to an already-scheduled group.
// Use a separate schedulepolicy if a different or specific placement ordering is required.
// Note: webhooks should not apply to objects in their own group and are placed at the known list end.
var kindScheduleGroupOrder = map[string]int{
	CustomResourceDefinitionKind: 1,
	PriorityClassKind:            2,
	NamespaceKind:                3,
	ConfigMapKind:                4,
	SecretKind:                   5,
	ResourceClaimKind:            6,
	ResourceClaimTemplateKind:    7,
	// ComputeDomain must be created before the GPU workload that references the
	// ResourceClaimTemplate its controller auto-creates for the MNNVL IMEX channel.
	ComputeDomainKind:         8,
	PersistentVolumeClaimKind: 9,
	ServiceAccountKind:        10,
	RoleKind:                  11,
	RoleBindingKind:           12,
	ClusterRoleKind:           13,
	ClusterRoleBindingKind:    14,
	ServiceKind:               15,
	// A Workload must exist before the PodGroups that reference it, and a PodGroup before its member pods:
	// kube-scheduler treats a pod whose PodGroup is missing as unschedulable, which could trigger a reschedule.
	WorkloadKind:                       16,
	PodGroupKind:                       17,
	PodKind:                            18,
	DeploymentKind:                     19,
	DaemonSetKind:                      20,
	ReplicaSetKind:                     21,
	StatefulSetKind:                    22,
	JobKind:                            23,
	CronJobKind:                        24,
	HorizontalPodAutoscalerKind:        25,
	IngressClassKind:                   26,
	IngressKind:                        27,
	NetworkPolicyKind:                  28,
	RayClusterKind:                     29,
	RayJobKind:                         30,
	RayServiceKind:                     31,
	NIMCacheKind:                       32,
	NIMServiceKind:                     33,
	DynamoGraphDeploymentKind:          34,
	LeaderWorkerSetKind:                35,
	KServeInferenceServiceKind:         36,
	MutatingWebhookConfigurationKind:   37,
	ValidatingWebhookConfigurationKind: 38,
}

// If indVal is 0, the kind was not found; return MaxInt to place it at the end of the sort.
func getKindScheduleGroupOrderIndex(indVal int) int {
	if indVal == 0 {
		return math.MaxInt
	}
	return indVal
}

// Sort objsToSchedule based on expected dependency mapping, from cluster-wide to workload-executing objects.
// Objects not explicitly in the recognized list are placed at the end to be conservative about their dependencies.
func sortObjectsToSchedule(objsToSchedule []*unstructured.Unstructured) []*unstructured.Unstructured {
	sort.SliceStable(objsToSchedule, func(i, j int) bool {
		return getKindScheduleGroupOrderIndex(kindScheduleGroupOrder[objsToSchedule[i].GetKind()]) <
			getKindScheduleGroupOrderIndex(kindScheduleGroupOrder[objsToSchedule[j].GetKind()])
	})
	return objsToSchedule
}
