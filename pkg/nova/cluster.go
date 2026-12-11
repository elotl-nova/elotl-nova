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
	"context"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/selection"
	"k8s.io/apimachinery/pkg/types"
	appsv1listers "k8s.io/client-go/listers/apps/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	clusterv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/cluster/v1alpha1"
	elotlclientset "github.com/elotl-nova/elotl-nova/pkg/generated/clientset/versioned"
	clusterlisterv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/generated/listers/cluster/v1alpha1"
	appsv1 "k8s.io/api/apps/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/klog/v2"
)

type DockerImageRef struct {
	Repository string
	Tag        string
}

func createClusterObj(clusterName string, clusterDetails *ClusterDetails) *clusterv1alpha1.Cluster {
	labels := createLabelSetFromClusterDetails(clusterName, clusterDetails)
	clusterObj := &clusterv1alpha1.Cluster{
		Spec: clusterv1alpha1.ClusterSpec{
			Name:              clusterName,
			KubernetesVersion: clusterDetails.KubernetesVersion,
			KubernetesCluster: clusterDetails.KubernetesCluster,
			Provider:          clusterDetails.Provider,
			Region:            clusterDetails.Region,
			Zone:              clusterDetails.Zone,
			ResourceGroup:     clusterDetails.ResourceGroup,
			NovaCreated:       clusterDetails.NovaCreated,
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:   clusterName,
			Labels: labels,
			Annotations: map[string]string{
				novaAgentNamespaceAnnotation: clusterDetails.AgentNamespace,
				novaNamespacesExcludeActive:  clusterDetails.NamespacesExcludeActive,
			},
		},
		Status: clusterv1alpha1.ClusterStatus{
			Conditions:     []clusterv1alpha1.ClusterCondition{},
			LastUpdateTime: metav1.NewTime(time.Now()),
		},
	}
	return clusterObj
}

func CreateCluster(ctx context.Context, controlPlaneClient elotlclientset.Interface, clusterName string, clusterDetails *ClusterDetails) (*clusterv1alpha1.Cluster, error) {
	if err := validateClusterForCreate(clusterName, clusterDetails); err != nil {
		return nil, err
	}

	clusterObj := createClusterObj(clusterName, clusterDetails)

	SetClusterCondition(&clusterObj.Status.Conditions, clusterv1alpha1.ClusterCondition{
		Type:   clusterv1alpha1.ClusterReady,
		Status: metav1.ConditionFalse,
		Reason: "ClusterRegistered",
	})
	SetClusterCondition(&clusterObj.Status.Conditions, clusterv1alpha1.ClusterCondition{
		Type:   clusterv1alpha1.ClusterIdle,
		Status: metav1.ConditionTrue,
		Reason: "ClusterRegistered",
	})
	SetClusterCondition(&clusterObj.Status.Conditions, clusterv1alpha1.ClusterCondition{
		Type:   clusterv1alpha1.ClusterStandby,
		Status: metav1.ConditionFalse,
		Reason: "ClusterRegistered",
	})
	updateConditionStatusFields(clusterObj)

	newCluster, err := controlPlaneClient.ClusterV1alpha1().Clusters().Create(ctx, clusterObj, metav1.CreateOptions{})
	if err != nil {
		klog.Warningf("failed to create cluster(%s). error: %v", clusterName, err)
		return nil, err
	}

	return newCluster, nil
}

// If createClusters is enabled, called to trigger cluster clone creation by inserting a not-ready,
// not-idle, not-standby cluster entry that clones an existing cluster's config into the cluster CRD.
// The clone entry is used to create an associated cluster on the cloud to handle pending placement(s).
func CloneCluster(ctx context.Context, cpClient client.Client, clusterName string, clusterToClone clusterv1alpha1.Cluster) error {
	kubernetesClusterName := CreateK8sClusterName(clusterName, clusterToClone)
	clusterDetails := &ClusterDetails{
		Provider:                clusterToClone.Spec.Provider,
		Region:                  clusterToClone.Spec.Region,
		Zone:                    clusterToClone.Spec.Zone,
		KubernetesVersion:       clusterToClone.Spec.KubernetesVersion,
		KubernetesCluster:       kubernetesClusterName,
		ResourceGroup:           clusterToClone.Spec.ResourceGroup,
		NovaCreated:             true,
		AgentNamespace:          GetClusterAgentNamespace(&clusterToClone),
		NamespacesExcludeActive: GetClusterNamespacesExcludeActiveStr(&clusterToClone),
	}
	if err := validateClusterForCreate(clusterName, clusterDetails); err != nil {
		return err
	}
	// A clone only exists to be scaled by the JIT path, and it inherits the
	// source cluster's fields, so reject details the JIT path could not use
	// before persisting them.
	if err := validateClusterDetailsForExec(clusterDetails); err != nil {
		return err
	}
	clusterObj := createClusterObj(clusterName, clusterDetails)

	SetClusterCondition(&clusterObj.Status.Conditions, clusterv1alpha1.ClusterCondition{
		Type:   clusterv1alpha1.ClusterReady,
		Status: metav1.ConditionFalse,
		Reason: "ClusterCloned",
	})
	SetClusterCondition(&clusterObj.Status.Conditions, clusterv1alpha1.ClusterCondition{
		Type:   clusterv1alpha1.ClusterIdle,
		Status: metav1.ConditionFalse,
		Reason: "ClusterCloned",
	})
	SetClusterCondition(&clusterObj.Status.Conditions, clusterv1alpha1.ClusterCondition{
		Type:   clusterv1alpha1.ClusterStandby,
		Status: metav1.ConditionFalse,
		Reason: "ClusterCloned",
	})
	updateConditionStatusFields(clusterObj)

	// Record the clone's expected status, inherited from the source cluster. The Cluster CRD has a status
	// subresource, so Create may drop these; if so, they're replaced once the clone's agent reports status.
	clusterObj.Status.AvailableResources = clusterToClone.Status.AvailableResources
	clusterObj.Status.CapacityResources = clusterToClone.Status.CapacityResources
	clusterObj.Status.TotalAvailableResources = clusterToClone.Status.TotalAvailableResources
	clusterObj.Status.TotalCapacityResources = clusterToClone.Status.TotalCapacityResources
	clusterObj.Status.NodeTaints = clusterToClone.Status.NodeTaints
	clusterObj.Status.NodeLabels = clusterToClone.Status.NodeLabels
	clusterObj.Status.PercentAvailableResources = GetPercentAvailableResources(
		clusterObj.Status.TotalAvailableResources, clusterObj.Status.TotalCapacityResources)

	// Get latest cluster nodegroups info if currently running, else fall back to using stored info if available
	err := GetClusterNodegroups(ctx, &clusterToClone)
	if err != nil {
		if clusterToClone.Status.NodeGroupsConfigs == nil {
			return fmt.Errorf("error while getting cluster %s nodegroups: %v", clusterToClone.GetName(), err)
		}
		klog.V(4).Infof("Using stored nodegroups info for cluster %s nodegroups err: %v", clusterToClone.GetName(), err)
	}
	clusterObj.Status.NodeGroupsConfigs = clusterToClone.Status.NodeGroupsConfigs

	err = cpClient.Create(ctx, clusterObj)
	if err != nil {
		if !apierrors.IsAlreadyExists(err) {
			return fmt.Errorf("failed to clone cluster(%s) into %s. error: %v", clusterToClone.GetName(), clusterName, err)
		}
		klog.Warningf("skipping clone cluster(%s) into %s; already exists", clusterToClone.GetName(), clusterName)
	}
	return nil
}

func GetNumCreatedClusters(clusterLister clusterlisterv1alpha1.ClusterLister) int32 {
	selector := labels.NewSelector()
	r, err := labels.NewRequirement(novaCreatedLabel, selection.Equals, []string{"true"})
	if err != nil {
		klog.Warningf("ignoring error %s from new requirement", err)
		return 0
	}
	selector = selector.Add(*r)

	var numCreatedClusters int32
	clusters, err := clusterLister.List(selector)
	if err != nil {
		klog.Errorf("cannot get created cluster list: %s", err)
		numCreatedClusters = math.MaxInt32 // failsafe to prevent creating more clusters
	} else {
		numCreatedClusters = int32(len(clusters))
	}
	klog.V(4).Infof("returning num nova-created clusters: %d", numCreatedClusters)
	return numCreatedClusters
}

func isClusterDisconnected(cluster *clusterv1alpha1.Cluster, deadline time.Duration) bool {
	readyCondition := FindClusterCondition(cluster.Status.Conditions, clusterv1alpha1.ClusterReady)
	if readyCondition == nil {
		return true
	}
	if readyCondition.Status == metav1.ConditionFalse {
		return true
	}
	return time.Since(readyCondition.LastHeartbeatTime.Time) > deadline
}

func IsClusterMarkedAsNotReady(cluster *clusterv1alpha1.Cluster) bool {
	readyCondition := FindClusterCondition(cluster.Status.Conditions, clusterv1alpha1.ClusterReady)
	if readyCondition == nil {
		return false
	}
	return readyCondition.Status == metav1.ConditionFalse
}

// Sadly, metadata.name cannot reliably be used to recognize elotl-luna-manager or cluster-autoscaler deployment.
// For elotl-luna-manager, we are checking for either (both currently hardcoded):
//
//	Deployment spec.template.spec.serviceAccountName is "luna-manager" OR
//	Deployment spec.template.metadata.labels contains app.kubernetes.io/component: "luna-manager"
//
// For cluster-autoscaler, we are checking for either:
//
//	Deployment metadata.name is "*cluster-autoscaler" OR
//	Deployment metadata.labels contains app="cluster-autoscaler" OR
//	Deployment spec.template.metadata.labels contains app.kubernetes.io/name="*cluster-autoscaler"
//
// Note: This does not currently recognize GKE autoscaled clusters; autoscaling is deployed into the GKE CP.
func IsDeploymentAutoscaler(deploy *appsv1.Deployment) bool {
	if deploy.Status.AvailableReplicas == 0 || deploy.Status.ReadyReplicas == 0 {
		return false
	}
	templateLabels := deploy.Spec.Template.GetLabels()
	// Check for elotl-luna-manager
	lmLabel := "luna-manager"
	if deploy.Spec.Template.Spec.ServiceAccountName == lmLabel || templateLabels["app.kubernetes.io/component"] == lmLabel {
		return true
	}
	// Check for cluster-autoscaler
	caLabel := "cluster-autoscaler"
	if strings.HasSuffix(deploy.GetName(), caLabel) || deploy.GetLabels()["app"] == caLabel || strings.HasSuffix(templateLabels["app.kubernetes.io/name"], caLabel) {
		return true
	}
	return false
}

func IsClusterAutoscaled(deploymentLister appsv1listers.DeploymentLister) bool {
	if deploymentLister == nil {
		return false
	}
	deploys, err := deploymentLister.List(labels.Everything())
	if err == nil {
		for _, deploy := range deploys {
			if IsDeploymentAutoscaler(deploy) {
				return true
			}
		}
	}
	return false
}

func IsClusterAutoscaledAndAccessible(c clusterv1alpha1.Cluster) bool {
	if !c.Status.Autoscaled {
		return false
	}
	if IsClusterInaccessibleTarget(&c) {
		klog.V(3).Infof(SkipInaccessibleLogMsg, c.GetName())
		return false
	}
	return true
}

func CheckClustersForAutoscaled(clusters []clusterv1alpha1.Cluster) []string {
	autoscaledClusters := make([]string, 0)
	for _, c := range clusters {
		if IsClusterAutoscaledAndAccessible(c) {
			autoscaledClusters = append(autoscaledClusters, c.GetName())
		}
	}
	return autoscaledClusters
}

func IsClusterStandby(cluster *clusterv1alpha1.Cluster) bool {
	if cluster == nil {
		klog.Warning("nil cluster passed to IsClusterStandby")
		return false
	}
	standbyCondition := FindClusterCondition(cluster.Status.Conditions, clusterv1alpha1.ClusterStandby)
	if standbyCondition == nil {
		return false
	}
	return standbyCondition.Status == metav1.ConditionTrue
}

// Cluster is getting ready by being cloned or exiting standby, recognized by idle=false w/associated reason.
func IsClusterGettingReady(cluster *clusterv1alpha1.Cluster) bool {
	idleCondition := FindClusterCondition(cluster.Status.Conditions, clusterv1alpha1.ClusterIdle)
	if idleCondition == nil || idleCondition.Status == metav1.ConditionTrue {
		return false
	}
	return idleCondition.Reason == "ClusterCloned" || idleCondition.Reason == "ExitStandbyToScheduleOnCluster"
}

func IsClusterInaccessibleTarget(c *clusterv1alpha1.Cluster) bool {
	return IsClusterMarkedAsNotReady(c) && !IsClusterStandby(c) && !IsClusterGettingReady(c)
}

func IsActiveUsage(kind, namespace string, namespacesExcludeActive map[string]struct{}) bool {
	return isActiveUsageKind(kind) && !isActiveUsageExcludedNamespace(namespace, namespacesExcludeActive)
}

// Return true if k8s kind represents active cluster usage, that e.g. should block a cluster from entering standby
func isActiveUsageKind(kind string) bool {
	activeUsageKinds := []string{
		PodKind,
		JobKind,
		ServiceKind,
		DeploymentKind,
		CronJobKind,
		ReplicaSetKind,
		StatefulSetKind,
		RayClusterKind,
		RayJobKind,
		RayServiceKind,
		NIMServiceKind,
		DynamoGraphDeploymentKind,
		LeaderWorkerSetKind,
		KServeInferenceServiceKind,
		PyTorchJobKind,
		JobSetKind,
		MilvusKind,
	}
	return slices.Contains(activeUsageKinds, kind)
}

// Return true if namespace is in list to be excluded from representing active cluster usage, that e.g. should
// block a cluster from entering standby.
func isActiveUsageExcludedNamespace(namespace string, namespacesExcludeActive map[string]struct{}) bool {
	_, isExcluded := namespacesExcludeActive[namespace]
	return isExcluded
}

func WakeStandbyClusterIfActiveUsageWorkload(
	ctx context.Context,
	c client.Client,
	targetCluster, kind, namespace string,
) error {
	if targetCluster == SpreadOntoMultiple {
		return nil
	}
	cluster := &clusterv1alpha1.Cluster{}
	err := c.Get(ctx, types.NamespacedName{Name: targetCluster}, cluster)
	if err != nil {
		if apierrors.IsNotFound(err) {
			klog.V(2).Infof("cluster %s not found (this is normal for newly scheduled objects): %s", targetCluster, err)
		} else {
			klog.Warningf("ignoring error checking if cluster %s in standby: %s", targetCluster, err)
		}
		return nil
	}
	if IsClusterStandby(cluster) {
		namespacesExcludeActive := GetClusterNamespacesExcludeActive(cluster)
		if !IsActiveUsage(kind, namespace, namespacesExcludeActive) {
			klog.V(3).Infof("place kind %s namespace %s does not wake cluster %s from standby",
				kind, namespace, targetCluster)
			return nil
		}
		patch := client.MergeFrom(cluster.DeepCopy())
		SetClusterCondition(&cluster.Status.Conditions, clusterv1alpha1.ClusterCondition{
			Type:   clusterv1alpha1.ClusterIdle,
			Status: metav1.ConditionFalse,
			Reason: "ExitStandbyToScheduleOnCluster",
		})
		SetClusterCondition(&cluster.Status.Conditions, clusterv1alpha1.ClusterCondition{
			Type:   clusterv1alpha1.ClusterStandby,
			Status: metav1.ConditionFalse,
			Reason: "ExitStandbyToScheduleOnCluster",
		})
		updateConditionStatusFields(cluster)
		cluster.Status.LastUpdateTime = metav1.Now()
		err = c.Status().Patch(ctx, cluster, patch)
		if err != nil {
			return err
		}
	}
	return nil
}

func shouldClusterEnterStandby(cluster *clusterv1alpha1.Cluster, idleEnterStandby time.Duration) bool {
	idleCondition := FindClusterCondition(cluster.Status.Conditions, clusterv1alpha1.ClusterIdle)
	if (idleCondition == nil) || (idleCondition.Status == metav1.ConditionFalse) {
		return false
	}
	return time.Since(idleCondition.LastTransitionTime.Time) > idleEnterStandby
}

func enterClusterNotReady(ctx context.Context, c client.Client, cluster *clusterv1alpha1.Cluster) error {
	message := "cluster condition.lastHeartbeatTime is too old"
	patch := client.MergeFrom(cluster.DeepCopy())
	SetClusterCondition(&cluster.Status.Conditions, clusterv1alpha1.ClusterCondition{
		Type:    clusterv1alpha1.ClusterReady,
		Status:  metav1.ConditionFalse,
		Reason:  "ClusterNotReady",
		Message: message,
	})
	updateConditionStatusFields(cluster)
	cluster.Status.LastUpdateTime = metav1.Now()
	klog.V(4).Infof("updating cluster %s with conditions: %v", cluster.GetName(), cluster.Status.Conditions)
	err := c.Status().Patch(ctx, cluster, patch)
	if err != nil {
		return fmt.Errorf("error while marking cluster %s as not ready: %v", cluster.GetName(), err)
	}
	klog.Infof("marked cluster %s as not ready because %s", cluster.GetName(), message)
	return nil
}

func enterClusterStandby(ctx context.Context, c client.Client, cluster *clusterv1alpha1.Cluster) (bool, error) {
	patch := client.MergeFrom(cluster.DeepCopy())
	SetClusterCondition(&cluster.Status.Conditions, clusterv1alpha1.ClusterCondition{
		Type:    clusterv1alpha1.ClusterStandby,
		Status:  metav1.ConditionTrue,
		Reason:  "ClusterIdleEnterStandby",
		Message: "cluster condition.lastTransitionTime > idleEnterStandby",
	})
	updateConditionStatusFields(cluster)
	markedStandby := false
	err := GetClusterNodegroups(ctx, cluster)
	if err != nil {
		return markedStandby, fmt.Errorf("Error while getting cluster %s nodegroups: %v", cluster.GetName(), err)
	}
	cluster.Status.LastUpdateTime = metav1.Now()
	klog.V(3).Infof("updating cluster %s with conditions and nodegroups settings: %v", cluster.GetName(), cluster.Status.Conditions)
	err = c.Status().Patch(ctx, cluster, patch)
	if err != nil {
		if strings.Contains(fmt.Sprint(err), "try again") {
			klog.V(4).Infof("Retry needed while updating cluster %s: %s", cluster.GetName(), err)
			return markedStandby, nil
		}
		return markedStandby, fmt.Errorf("Error while marking cluster %s as standby and recording nodegroups settings: %v", cluster.GetName(), err)
	}
	markedStandby = true
	klog.V(3).Infof("marked cluster %s as standby and recorded nodegroups settings", cluster.GetName())
	return markedStandby, nil
}

// Opportunistically keep cluster nodegroups current so external cluster clone can use them
func snapshotClusterNodegroups(
	ctx context.Context,
	c client.Client,
	clusterInStandby bool,
	cluster *clusterv1alpha1.Cluster,
) {
	if clusterInStandby {
		return
	}
	patch := client.MergeFrom(cluster.DeepCopy())

	nodeGroupsConfigs := cluster.Status.NodeGroupsConfigs

	// This modifies the 'cluster' pointer fields directly
	err := GetClusterNodegroups(ctx, cluster)
	if err != nil {
		klog.V(4).Infof("Ignoring error during opportunistic fetch of cluster %s nodegroups: %v", cluster.GetName(), err)
		return
	}

	if !reflect.DeepEqual(cluster.Status.NodeGroupsConfigs, nodeGroupsConfigs) {
		klog.V(3).Infof("Opportunistically updating cluster %s with nodegroups settings", cluster.GetName())

		cluster.Status.LastUpdateTime = metav1.Now()

		err = c.Status().Patch(ctx, cluster, patch)
		if err != nil {
			klog.V(4).Infof("Ignoring error during opportunistic update of cluster %s nodegroups: %v", cluster.GetName(), err)
		}
	}
}

func ReconcileClustersReadiness(
	ctx context.Context,
	c client.Client,
	agentDeadline time.Duration,
	standbyClusters bool,
	idleEnterStandby time.Duration,
	delInStandby bool,
	jitAgentImageRef *DockerImageRef,
	rescheduleInitialDelay time.Duration,
	clusterLister clusterlisterv1alpha1.ClusterLister,
) error {
	cachedClusters, err := clusterLister.List(labels.Everything())
	if err != nil {
		return fmt.Errorf("cannot get cluster list: %s", err)
	}
	for _, cachedCluster := range cachedClusters {
		cluster := cachedCluster.DeepCopy()
		// TODO: If cluster object is REALLY old, we should consider removing the object.
		klog.V(5).Infof("checking cluster: %s", cluster.GetName())
		readyCondition := FindClusterCondition(cluster.Status.Conditions, clusterv1alpha1.ClusterReady)
		if readyCondition != nil && readyCondition.Status == metav1.ConditionTrue && time.Since(readyCondition.LastTransitionTime.Time) < 15*time.Second {
			klog.Infof("cluster %s is now ready", cluster.GetName())
		}

		if isClusterDisconnected(cluster, agentDeadline) && !IsClusterMarkedAsNotReady(cluster) {
			klog.Infof("cluster %s is disconnected, marking as not ready", cluster.GetName())
			err := enterClusterNotReady(ctx, c, cluster)
			if err != nil {
				klog.Errorf("cluster: %s ReconcileClustersReadiness disconnected err %v", cluster.GetName(), err)
				continue
			}
		}
		if standbyClusters {
			clusterInStandby := IsClusterStandby(cluster)
			if !clusterInStandby && shouldClusterEnterStandby(cluster, idleEnterStandby) {
				klog.V(3).Infof("cluster %s is idle for %v secs, marking as standby", cluster.GetName(), idleEnterStandby)
				markedStandby, err := enterClusterStandby(ctx, c, cluster)
				if err != nil {
					klog.Errorf("cluster: %s ReconcileClustersReadiness enter standby err %v", cluster.GetName(), err)
					continue
				} else if !markedStandby {
					continue
				}
				clusterInStandby = true
			}
			// Ensure cluster scale matches cluster state; redundant scale operations are okay
			err = ScaleCluster(
				ctx,
				cluster,
				clusterInStandby, /*scaleDown*/
				delInStandby,
				jitAgentImageRef,
				rescheduleInitialDelay,
			)
			if err != nil {
				klog.Errorf("cluster: %s ReconcileClustersReadiness scale cluster err %v", cluster.GetName(), err)
				continue
			}
			snapshotClusterNodegroups(ctx, c, clusterInStandby, cluster)
		}
	}
	return nil
}

func GetClusterAgentNamespace(cluster *clusterv1alpha1.Cluster) string {
	return cluster.GetAnnotations()[novaAgentNamespaceAnnotation]
}

func GetClusterNamespacesExcludeActiveStr(cluster *clusterv1alpha1.Cluster) string {
	return cluster.GetAnnotations()[novaNamespacesExcludeActive]
}

func GetClusterNamespacesExcludeActive(cluster *clusterv1alpha1.Cluster) map[string]struct{} {
	namespacesExcludeActiveStr := GetClusterNamespacesExcludeActiveStr(cluster)
	if namespacesExcludeActiveStr == "" {
		return map[string]struct{}{}
	}
	parts := strings.Split(namespacesExcludeActiveStr, ",")
	namespacesExcludeActive := make(map[string]struct{}, len(parts))
	for _, ns := range parts {
		namespacesExcludeActive[strings.TrimSpace(ns)] = struct{}{}
	}
	return namespacesExcludeActive
}

func updateConditionStatusFields(cluster *clusterv1alpha1.Cluster) {
	readyCondition := FindClusterCondition(cluster.Status.Conditions, clusterv1alpha1.ClusterReady)
	if readyCondition != nil {
		cluster.Status.ReadyStatus = string(readyCondition.Status)
	} else {
		cluster.Status.ReadyStatus = "False"
	}

	idleCondition := FindClusterCondition(cluster.Status.Conditions, clusterv1alpha1.ClusterIdle)
	if idleCondition != nil {
		cluster.Status.IdleStatus = string(idleCondition.Status)
	} else {
		cluster.Status.IdleStatus = "False"
	}

	standbyCondition := FindClusterCondition(cluster.Status.Conditions, clusterv1alpha1.ClusterStandby)
	if standbyCondition != nil {
		cluster.Status.StandbyStatus = string(standbyCondition.Status)
	} else {
		cluster.Status.StandbyStatus = "False"
	}
}
