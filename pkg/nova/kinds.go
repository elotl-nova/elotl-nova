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

const (
	// core kinds
	PodKind                   = "Pod"
	ServiceKind               = "Service"
	EventKind                 = "Event"
	PersistentVolumeClaimKind = "PersistentVolumeClaim"
	SecretKind                = "Secret"
	ConfigMapKind             = "ConfigMap"
	NamespaceKind             = "Namespace"

	// api extension kind
	CustomResourceDefinitionKind = "CustomResourceDefinition"

	// autoscaling kind
	HorizontalPodAutoscalerKind = "HorizontalPodAutoscaler"

	// scheduling kinds
	PriorityClassKind = "PriorityClass"
	WorkloadKind      = "Workload"
	PodGroupKind      = "PodGroup"

	// networking kinds
	IngressClassKind  = "IngressClass"
	IngressKind       = "Ingress"
	NetworkPolicyKind = "NetworkPolicy"

	// resource kinds
	ResourceClaimKind         = "ResourceClaim"
	ResourceClaimTemplateKind = "ResourceClaimTemplate"

	// NVIDIA DRA driver CRD kind for Multi-Node NVLink (MNNVL) compute domains
	ComputeDomainKind = "ComputeDomain"

	// admission api kinds
	MutatingWebhookConfigurationKind   = "MutatingWebhookConfiguration"
	ValidatingWebhookConfigurationKind = "ValidatingWebhookConfiguration"

	// apps kinds
	DaemonSetKind   = "DaemonSet"
	DeploymentKind  = "Deployment"
	StatefulSetKind = "StatefulSet"
	ReplicaSetKind  = "ReplicaSet"

	// batch kinds
	CronJobKind = "CronJob"
	JobKind     = "Job"

	// rbac kinds
	RoleKind               = "Role"
	RoleBindingKind        = "RoleBinding"
	ClusterRoleKind        = "ClusterRole"
	ClusterRoleBindingKind = "ClusterRoleBinding"
	ServiceAccountKind     = "ServiceAccount"

	// Ray CRD kinds and Ray pod types
	RayClusterKind = "RayCluster"
	RayJobKind     = "RayJob"
	RayServiceKind = "RayService"
	RayHeadPod     = "RayHeadGroupSpec"
	RayWorkerPod   = "RayWorkerGroupSpec"
	RayNodeType    = "ray.io/node-type"
	RayClusterName = "ray.io/cluster"
	RayServe       = "ray.io/serve"

	// NVIDIA NIM CRD kinds
	NIMServiceKind = "NIMService"
	NIMCacheKind   = "NIMCache"

	// Additional AI-related CRD Kinds
	DynamoGraphDeploymentKind  = "DynamoGraphDeployment"
	LeaderWorkerSetKind        = "LeaderWorkerSet"
	KServeInferenceServiceKind = "InferenceService"
	PyTorchJobKind             = "PyTorchJob"
	JobSetKind                 = "JobSet"
	MilvusKind                 = "Milvus"
)
