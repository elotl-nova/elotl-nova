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
	v1 "k8s.io/api/core/v1"
	resourcev1 "k8s.io/api/resource/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

type ClusterConditionType string

const (
	ClusterReady   ClusterConditionType = "Ready"
	ClusterIdle    ClusterConditionType = "Idle"
	ClusterStandby ClusterConditionType = "Standby"
)

type ClusterSpec struct {
	Name string `json:"name"`
	// +optional
	KubernetesVersion string `json:"kubernetesversion,omitempty"`
	// +optional
	Provider string `json:"provider,omitempty"`
	// +optional
	Region string `json:"region,omitempty"`
	// +optional
	Zone string `json:"zone,omitempty"`
	// +optional
	KubernetesCluster string `json:"kubernetescluster,omitempty"`
	// +optional
	ResourceGroup string `json:"resourcegroup"`
	// +optional
	NovaCreated bool `json:"novacreated"`
}

type ClusterCondition struct {
	// +required
	Type ClusterConditionType `json:"type" protobuf:"bytes,1,opt,name=type"`
	// +required
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:Enum=True;False;Unknown
	Status metav1.ConditionStatus `json:"status" protobuf:"bytes,2,opt,name=status"`
	// +optional
	// +kubebuilder:validation:Minimum=0
	ObservedGeneration int64 `json:"observedGeneration,omitempty" protobuf:"varint,3,opt,name=observedGeneration"`
	// +required
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:Type=string
	// +kubebuilder:validation:Format=date-time
	LastTransitionTime metav1.Time `json:"lastTransitionTime" protobuf:"bytes,4,opt,name=lastTransitionTime"`
	// +required
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:Type=string
	// +kubebuilder:validation:Format=date-time
	LastHeartbeatTime metav1.Time `json:"lastHeartbeatTime" protobuf:"bytes,4,opt,name=lastHeartbeatTime"`
	// +required
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MaxLength=1024
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:Pattern=`^[A-Za-z]([A-Za-z0-9_,:]*[A-Za-z0-9_])?$`
	Reason string `json:"reason" protobuf:"bytes,5,opt,name=reason"`
	// message is a human readable message indicating details about the transition.
	// This may be an empty string.
	// +required
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MaxLength=32768
	Message string `json:"message" protobuf:"bytes,6,opt,name=message"`
}

type NodeGroupConfig struct {
	// +required
	// +kubebuilder:validation:Minimum=0
	MaxSize int64 `json:"maxSize,omitempty" protobuf:"varint,3,opt,name=maxSize"`
	// +required
	// +kubebuilder:validation:Minimum=0
	MinSize int64 `json:"minSize,omitempty" protobuf:"varint,3,opt,name=minSize"`
	// +required
	// +kubebuilder:validation:Minimum=0
	DesiredCapacity int64 `json:"desiredCapacity,omitempty" protobuf:"varint,3,opt,name=desiredCapacity"`
	// +optional
	InstanceType string `json:"instanceType,omitempty"`
	// +optional
	NodeGroupType string `json:"nodeGroupType,omitempty"`
	// +optional
	AccelType string `json:"accelType,omitempty"`
	// +optional
	AccelCount string `json:"accelCount,omitempty"`
}

type ClusterStatus struct {
	Conditions     []ClusterCondition `json:"conditions"`
	LastUpdateTime metav1.Time        `json:"lastUpdateTime"`
	// +optional
	TotalAvailableResources v1.ResourceList `json:"totalAvailableResources,omitempty"`
	// +optional
	TotalCapacityResources v1.ResourceList `json:"totalCapacityResources,omitempty"`
	// +optional
	PercentAvailableResources map[v1.ResourceName]int `json:"percentAvailableResources,omitempty"`
	// +optional
	AvailableResources map[string]v1.ResourceList `json:"availableResources,omitempty"`
	// +optional
	CapacityResources map[string]v1.ResourceList `json:"capacityResources,omitempty"`
	// +optional
	AvailableResourceSlicesSpecs map[string]map[string]resourcev1.ResourceSliceSpec `json:"availableResourceSlicesSpecs,omitempty"`
	// +optional
	CapacityResourceSlicesSpecs map[string]map[string]resourcev1.ResourceSliceSpec `json:"capacityResourceSlicesSpecs,omitempty"`
	// +optional
	NodeTaints map[string][]v1.Taint `json:"nodeTaints,omitempty"`
	// +optional
	NodeLabels map[string]map[string]string `json:"nodeLabels,omitempty"`
	// +optional
	NodeGroupsConfigs map[string]NodeGroupConfig `json:"nodeGroupsConfigs,omitempty"`
	// +optional
	Autoscaled bool `json:"autoscaled"`
	// WorkloadAwareSchedulingSupported reports whether the cluster's API server serves the Workload and PodGroup APIs
	// and keeps a pod's schedulingGroup field. It cannot show whether kube-scheduler has the feature gate on.
	// +optional
	WorkloadAwareSchedulingSupported bool `json:"workloadAwareSchedulingSupported"`
	// +optional
	ReadyStatus string `json:"readyStatus,omitempty"`
	// +optional
	IdleStatus string `json:"idleStatus,omitempty"`
	// +optional
	StandbyStatus string `json:"standbyStatus,omitempty"`
}

// +genclient
// +genclient:nonNamespaced
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +kubebuilder:resource:scope="Cluster"
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="K8s-Version",type=string,JSONPath=`.spec.kubernetesversion`
// +kubebuilder:printcolumn:name="K8s-Cluster",type=string,JSONPath=`.spec.kubernetescluster`
// +kubebuilder:printcolumn:name="Nova-Created",type=boolean,priority=1,JSONPath=`.spec.novacreated`
// +kubebuilder:printcolumn:name="Provider",type=string,priority=1,JSONPath=`.spec.provider`
// +kubebuilder:printcolumn:name="Region",type=string,JSONPath=`.spec.region`
// +kubebuilder:printcolumn:name="Zone",type=string,JSONPath=`.spec.zone`
// +kubebuilder:printcolumn:name="Workload-Aware",type=boolean,priority=1,JSONPath=`.status.workloadAwareSchedulingSupported`
// +kubebuilder:printcolumn:name="Avail-CPU",type=string,priority=1,JSONPath=`.status.totalAvailableResources.cpu`
// +kubebuilder:printcolumn:name="Avail-MEM",type=string,priority=1,JSONPath=`.status.totalAvailableResources.memory`
// +kubebuilder:printcolumn:name="Avail-NVIDIAGPU",type=string,priority=1,JSONPath=`.status.totalAvailableResources.nvidia\.com/gpu`
// +kubebuilder:printcolumn:name="Avail-AMDGPU",type=string,priority=1,JSONPath=`.status.totalAvailableResources.amd\.com/gpu`
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.readyStatus`
// +kubebuilder:printcolumn:name="Idle",type=string,JSONPath=`.status.idleStatus`
// +kubebuilder:printcolumn:name="Standby",type=string,JSONPath=`.status.standbyStatus`
type Cluster struct {
	metav1.TypeMeta `json:",inline"`
	// +optional
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec ClusterSpec `json:"spec"`
	// +optional
	Status ClusterStatus `json:"status,omitempty"`
}

// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
type ClusterList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata"`

	Items []Cluster `json:"items"`
}

func (cl *ClusterList) ClusterNames() []string {
	names := make([]string, len(cl.Items))
	for i, cluster := range cl.Items {
		names[i] = cluster.Name
	}
	return names
}
