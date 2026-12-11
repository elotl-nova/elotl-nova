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
	"fmt"
	"sync"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/klog/v2"
)

type ResourceSelectors struct {
	LabelSelectors []metav1.LabelSelector `json:"labelSelectors"`
	// +optional
	Kinds []GroupVersionKind `json:"kinds,omitempty"`
}

// SchedulePolicySpec provides a configuration to define:
// - which k8s resources should be managed by this policy (.spec.resourceSelectors, .spec.namespaceSelector)
// - how they should be scheduled (.spec.groupBy, .spec.spreadConstraints)
// - where they should be scheduled (.spec.clusterSelector)
// should be scheduled via Nova.
type SchedulePolicySpec struct {
	// ResourceSelectors provides a way to specify which k8s resources (e.g. Deployments, ServiceAccounts, ClusterRoles etc.)
	// this policy should be applied to in the Nova's scheduling process.
	// ResourceSelectors apply to Namespaced and Cluster Scope objects.
	ResourceSelectors ResourceSelectors `json:"resourceSelectors"`
	// NamespaceSelector provides a way to restrict resource selection to the one or multiple namespaces.
	// Namespaces starting with kube- or elotl- are ignored.
	NamespaceSelector metav1.LabelSelector `json:"namespaceSelector"`
	// Cluster selector provides a way to include/exclude Clusters from the workload cluster selection.
	// By default, if cluster selector is empty, it matches all workload clusters connected to Nova.
	// Label selection applies to labels on Nova's Cluster Custom Resource.
	// You can list Clusters connected to Nova using kubectl get clusters
	// +optional
	ClusterSelector metav1.LabelSelector `json:"clusterSelector,omitempty"`

	// OrderedClusterSelector provides a way to include a list of prioritized clusters from the workload clusters
	// connected to the Nova control plane.
	// +optional
	OrderedClusterSelector metav1.LabelSelector `json:"orderedClusterSelector,omitempty"`

	// GroupBy provides a way to define whether the resources matched by this policy should be grouped and scheduled as a Group, or not.
	// +optional
	GroupBy *GroupBy `json:"groupBy,omitempty"`
	// +optional
	// SpreadConstraints provides controls over how the resources matched by this policy should be spread across workload clusters.
	SpreadConstraints *SpreadConstraints `json:"spreadConstraints"`
}

type SpreadPercentage struct {
	TopologyValue string `json:"topologyValue"`
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=100
	Percentage int64 `json:"percentage"`
}

type SpreadMode string

const (
	SpreadModeDivide    SpreadMode = "Divide"
	SpreadModeDuplicate SpreadMode = "Duplicate"
)

type OverrideValue struct {
	StaticValue string `json:"staticValue"`
	/*
		FromClusterProperty FromClusterProperty `json:"fromClusterProperty"`
	*/
}

type OverrideInObj struct {
	// FieldPath is a jsonpath string.
	// Field paths reference a field within a Kubernetes object via a simple string. API conventions describe the syntax as "standard JavaScript syntax for accessing that field, assuming the JSON object was transformed into a JavaScript object, without the leading dot, such as metadata.name".
	// Valid examples:
	// * metadata.name * spec.containers[0].name * data[.config.yml] * metadata.annotations['crossplane.io/external-name'] * spec.items[0][8] * apiVersion * [42]
	// Invalid examples:
	// * .metadata.name - Leading period. * metadata..name - Double period. * metadata.name. - Trailing period. * spec.containers[] - Empty brackets. * spec.containers.[0].name - Period before open bracket.
	// https://github.com/kubernetes/community/blob/61f3d0/contributors/devel/sig-architecture/api-conventions.md#selecting-fields
	FieldPath string        `json:"fieldPath"`
	Value     OverrideValue `json:"value"`
}

type OverrideResource struct {
	ObjectRefWithAPIVersion `json:",inline"`
	Override                []OverrideInObj `json:"override"`
}

type Override struct {
	// TopologyValues have to match .spec.spreadConstraints.precentageSplit[].topologyValue
	TopologyValue string             `json:"topologyValue"`
	Resources     []OverrideResource `json:"resources"`
}

// SpreadConstraints provides a way to control spreading onto multiple workload clusters.
type SpreadConstraints struct {
	// SpreadMode defines how to deal with objects that has replicas or parallelism set.
	// SpreadMode "Divide" will try to divide defined replica count either equally or based on PercentageSplit
	// SpreadMode "Duplicate" will simply copy the object with unchanged replicas / parallelism count to the workload cluster.
	// +kubebuilder:default:="Divide"
	SpreadMode SpreadMode `json:"spreadMode"`
	// TopologyKey is a label key on Nova's Cluster Custom Resources.
	// E.g. if you have 3 workload clusters connected to Nova: wlc-1 (with label group=A), wlc-2 (with label group=A)
	// and wlc-3 (with label group=B) and you want to ensure that resources matched by this SchedulePolicy will be spread into
	// one cluster in each group, set topologyKey=group. Nova will then try to spread workloads onto cluster wlc-3 and one of wlc-1/wlc-2.
	TopologyKey string `json:"topologyKey"`
	// +optional
	// PercentageSplit lets user define how the resources (with replicas, so Deployments, StatefulSets, ReplicaSets etc.) matched by this SchedulePolicy will be spread
	// onto selected workload clusters.
	// E.g.: If you have a deployment A with 10 replicas, and 3 workload clusters connected to Nova:
	//
	//  - wlc-1 (with group=A label)
	//  - wlc-2 (with group=B label)
	//  - wlc-3 (with group=B label)
	//
	// and you want to run 4 replicas in any cluster on group A and 6 replicas on any cluster in group B,
	// use following SpreadConstraint:
	//
	//
	// spreadConstraints:
	//   topologyKey: group
	//   percentageSplit:
	//   - topologyValue: A
	//     percentage: 40
	//   - topologyValue: B
	//     percentage: 60
	//
	// Resources which are not pod controllers (e.g. ServiceAccount, ClusterRole, ConfigMap, etc.)
	// will be copied to each selected cluster.
	PercentageSplit []SpreadPercentage `json:"percentageSplit"`
	// +optional
	// You can use Overrides to configure customization of the particular objects managed by this policy, per each cluster.
	// This is useful for cases when e.g. you want to have almost exactly the same namespace in each cluster - but each one has a different label key,
	// or you need to spread a StatefulSet / Deployment across clusters and in each cluster you need to set up unique identifier as a e.g. command line argument.
	// Here is an example how overrides can be used to create a same namespace in all clusters but each labeled with different istio network annotation.
	// Original object need to have this label key set, with a placeholder value.
	//     overrides:
	//      - topologyValue: wlc-1
	//        resources:
	//          - kind: Namespace
	//            apiVersion: v1
	//            name: nginx-spread-3
	//            override:
	//              - fieldPath: metadata.labels['topology.istio.io/network']
	//                value:
	//                  staticValue: network-1
	//      - topologyValue: wlc-2
	//        resources:
	//          - kind: Namespace
	//            apiVersion: v1
	//            name: nginx-spread-3
	//            override:
	//              - fieldPath: metadata.labels['topology.istio.io/network']
	//                value:
	//                  staticValue: network-2
	Overrides []Override `json:"overrides,omitempty"`
}

func (sp *SchedulePolicy) SpreadEnabled() bool {
	return sp.Spec.SpreadConstraints != nil
}

func (sp *SchedulePolicy) SpreadModeDuplicate() bool {
	if sp.SpreadEnabled() {
		return sp.Spec.SpreadConstraints.SpreadMode == SpreadModeDuplicate
	}
	return false
}

func (sp *SchedulePolicy) SpreadOverridesDefined() bool {
	if !sp.SpreadEnabled() {
		return false
	}
	return sp.Spec.SpreadConstraints.OverridesDefined()
}

func (sc *SpreadConstraints) OverridesDefined() bool {
	return len(sc.Overrides) > 0
}

type GroupBy struct {
	// LabelKey is used to determine group from matched resources.
	// E.g. let's say your policy matches resources with foo=bar labels.
	// You can set labelKey to "group".
	// If you policy matches Deployment and ServiceAccount with group=A label and StatefulSet with group=B label,
	// Nova will schedule your Deployment and ServiceAccount as a one group and your StatefulSet as another.
	// This is useful if your app contains multiple resources,
	// and you want to ensure that they always land in the same workload cluster.
	LabelKey string `json:"labelKey"`
}

func (sp *SchedulePolicy) GroupingEnabled() bool {
	return sp.GetGroupByLabelKey() != ""
}

func (sp *SchedulePolicy) GetGroupByLabelKey() string {
	if sp.Spec.GroupBy == nil {
		return ""
	}
	return sp.Spec.GroupBy.LabelKey
}

type NamespacedName struct {
	Namespace string `json:"namespace,omitempty"`
	Name      string `json:"name"`
}

func (nn NamespacedName) String() string {
	return nn.Namespace + "/" + nn.Name
}

type ObjectRef struct {
	metav1.GroupVersionKind `json:",inline"`
	NamespacedName          `json:",inline"`
}

type ObjectRefWithAPIVersion struct {
	APIVersion     string `json:"apiVersion"`
	Kind           string `json:"kind" protobuf:"bytes,3,opt,name=kind"`
	NamespacedName `json:",inline"`
}

// SchedulePolicy gives user a way to configure how and where the resources matching this policy should be scheduled.
// +genclient
// +genclient:nonNamespaced
// +kubebuilder:resource:scope="Cluster"
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
type SchedulePolicy struct {
	metav1.TypeMeta `json:",inline"`
	// +optional
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec SchedulePolicySpec `json:"spec"`
}

func (sp *SchedulePolicy) ClusterSelectorExists() bool {
	if len(sp.Spec.ClusterSelector.MatchExpressions) != 0 ||
		len(sp.Spec.ClusterSelector.MatchLabels) != 0 {
		return true
	}
	return false
}

func (sp *SchedulePolicy) OrderedClusterSelectorExists() bool {
	return len(sp.Spec.OrderedClusterSelector.MatchExpressions) != 0
}

func IsEmptyLabelSelector(ls metav1.LabelSelector) bool {
	// Check if MatchLabels is empty
	if len(ls.MatchLabels) != 0 {
		return false
	}
	// Check if MatchExpressions is empty
	if len(ls.MatchExpressions) != 0 {
		return false
	}
	return true
}

// clusterSelectorCache caches parsed cluster selectors to avoid repeated
// regex compilation.
var clusterSelectorCache sync.Map // map[string]labels.Selector

// cachedLabelSelectorAsSelector returns a cached parsed selector for the given
// LabelSelector.
func cachedLabelSelectorAsSelector(ls *metav1.LabelSelector) (labels.Selector, error) {
	// labels.FormatLabels sorts keys, giving a deterministic string for MatchLabels.
	// MatchExpressions is a slice so %v iteration order is already deterministic.
	key := labels.FormatLabels(ls.MatchLabels) + ":" + fmt.Sprintf("%v", ls.MatchExpressions)
	if cached, ok := clusterSelectorCache.Load(key); ok {
		return cached.(labels.Selector), nil
	}
	s, err := metav1.LabelSelectorAsSelector(ls)
	if err != nil {
		return nil, err
	}
	actual, _ := clusterSelectorCache.LoadOrStore(key, s)
	return actual.(labels.Selector), nil
}

func (sp *SchedulePolicy) GetClusterSelector() (labels.Selector, error) {

	if !IsEmptyLabelSelector(sp.Spec.ClusterSelector) {
		if sp.Spec.ClusterSelector.MatchLabels != nil || sp.Spec.ClusterSelector.MatchExpressions != nil {
			klog.V(5).Infof("found clusterSelector in policy: %s", sp.Spec.ClusterSelector)
			sel, err := cachedLabelSelectorAsSelector(&sp.Spec.ClusterSelector)
			if err != nil {
				klog.Errorf("error parsing cluster selector for policy %s, err: %s", sp.GetName(), err)
				return nil, err
			}
			return sel, nil
		}
	}
	klog.V(5).Infof("No clusterSelector found in policy: %s", sp.GetName())

	if !IsEmptyLabelSelector(sp.Spec.OrderedClusterSelector) {
		if sp.Spec.OrderedClusterSelector.MatchLabels != nil || sp.Spec.OrderedClusterSelector.MatchExpressions != nil {
			klog.V(5).Infof("Found orderedClusterSelector in policy: %s", sp.GetName())
			sel, err := cachedLabelSelectorAsSelector(&sp.Spec.OrderedClusterSelector)
			if err != nil {
				klog.Errorf("error parsing orderedClusterSelector for policy %s, err: %s", sp.GetName(), err)
				return nil, err
			}
			return sel, nil
		}
	}
	klog.V(5).Infof("No orderedClusterSelector found in policy: %s", sp.GetName())

	klog.V(5).Infof("clusterSelector and orderedClusterSelector doesn't exist in policy: %s , all clusters match a policy, so returning list of all clusters", sp.GetName())
	emptyLabelSelector := metav1.LabelSelector{}
	sel, err := cachedLabelSelectorAsSelector(&emptyLabelSelector)
	if err != nil {
		klog.Errorf("error creating empty label selector for no clusterSelector for policy %s, err: %s", sp.GetName(), err)
		return nil, err
	}
	return sel, nil

}

func (sp *SchedulePolicy) MatchesAllClusters() bool {
	sel, err := sp.GetClusterSelector()
	if err != nil {
		klog.Errorf("error parsing cluster selector for policy %s, err: %s", sp.GetName(), err)
	}
	if sel == nil {
		klog.V(6).Infof("clusterSelector and/or OrderedClusterSelector in matched policy is nil")
		return true
	}
	if sel.Empty() {
		klog.V(6).Infof("selector in policy, %s, is empty", sp.GetName())
	}
	return sel.Empty()
}

// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
type SchedulePolicyList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`

	Items []SchedulePolicy `json:"items"`
}

var SchedulePolicyGVR = schema.GroupVersionResource{
	Group:    "policy.elotl.co",
	Version:  "v1alpha1",
	Resource: "schedulepolicies",
}

// ScheduleGroup is a CR which entire lifecycle is maintained by Nova controllers.
// It can serve to end user as a debug info.
// +genclient
// +genclient:nonNamespaced
// +kubebuilder:resource:scope="Cluster"
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
type ScheduleGroup struct {
	metav1.TypeMeta `json:",inline"`
	// +optional
	metav1.ObjectMeta `json:"metadata,omitempty"`

	LastStatusUpdate metav1.Time `json:"lastStatusUpdate,omitempty"`

	// ObjectRefs is the list of objects that will be scheduled together as a group
	// by Nova on the same target cluster
	ObjectRefs []ObjectRef `json:"objectRefs,omitempty"`

	// Scheduled indicates that a target cluster (or target clusters) has been assigned
	// by Nova for this group
	Scheduled bool `json:"scheduled"`

	Policy NamespacedName `json:"policy"`
}

// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
type ScheduleGroupList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`

	Items []ScheduleGroup `json:"items"`
}

// GroupVersionKind unambiguously identifies a kind.  It doesn't anonymously include GroupVersion
// to avoid automatic coercion.  It doesn't use a GroupVersion to avoid custom marshalling
type GroupVersionKind struct {
	Group   string `json:"group,omitempty"`
	Version string `json:"version,omitempty"`
	Kind    string `json:"kind,omitempty"`
}
