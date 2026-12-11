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
	appsv1 "k8s.io/api/apps/v1"
	v1 "k8s.io/api/core/v1"
)

func IsDeploymentUnavailable(deployStatus *appsv1.DeploymentStatus) bool {
	for _, deployCondition := range deployStatus.Conditions {
		if deployCondition.Type == appsv1.DeploymentAvailable &&
			deployCondition.Status == v1.ConditionFalse &&
			deployCondition.Reason == "MinimumReplicasUnavailable" {
			return true
		}
	}
	return false
}

//nolint:gocritic
func DeploymentReplicasAvailableUpdatedAndReady(deployStatus *appsv1.DeploymentStatus) bool {
	return deployStatus.Replicas == deployStatus.AvailableReplicas &&
		deployStatus.Replicas == deployStatus.ReadyReplicas &&
		deployStatus.Replicas == deployStatus.UpdatedReplicas &&
		deployStatus.Replicas > 0
}

//nolint:gocritic
func StatefulSetReplicasEqualAndNonZero(statefulSetStatus *appsv1.StatefulSetStatus) bool {
	return statefulSetStatus.Replicas == statefulSetStatus.AvailableReplicas &&
		statefulSetStatus.Replicas == statefulSetStatus.ReadyReplicas &&
		statefulSetStatus.Replicas == statefulSetStatus.CurrentReplicas &&
		statefulSetStatus.Replicas == statefulSetStatus.UpdatedReplicas &&
		statefulSetStatus.Replicas > 0
}
