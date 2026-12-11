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
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"k8s.io/klog/v2"
	runtimefake "sigs.k8s.io/controller-runtime/pkg/client/fake"

	clusterv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/cluster/v1alpha1"
	fakeElotlclientset "github.com/elotl-nova/elotl-nova/pkg/generated/clientset/versioned/fake"
	"github.com/stretchr/testify/assert"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

func TestCreateCluster(t *testing.T) {
	controlPlaneClusterClient := fakeElotlclientset.NewSimpleClientset()
	// Cluster names are Kubernetes resource names, so they must be valid DNS
	// subdomains; CreateCluster now rejects anything else before persisting.
	clusterName := "existing-cluster"
	details := &ClusterDetails{
		Provider:          "kind",
		Region:            "us-east-1",
		Zone:              "us-east-1a",
		KubernetesVersion: "v1.22.0",
		KubernetesCluster: clusterName,
	}
	cluster, _ := CreateCluster(context.TODO(), controlPlaneClusterClient, clusterName, details)
	assert.NotNil(t, cluster)
	clusters, _ := controlPlaneClusterClient.ClusterV1alpha1().Clusters().List(context.TODO(), metav1.ListOptions{})
	assert.NotNil(t, clusters)
	assert.Equal(t, 1, len(clusters.Items))
	assert.Equal(t, clusterName, clusters.Items[0].Name)
	assert.Equal(t, clusterName, cluster.Name)
	assert.Equal(t, "kind", cluster.GetLabels()[cloudProviderLabel])
	assert.Equal(t, "us-east-1", cluster.GetLabels()[regionLabel])
	assert.Equal(t, "us-east-1a", cluster.GetLabels()[zoneLabel])
	assert.Equal(t, "v1.22.0", cluster.GetLabels()[k8sVersionLabel])
	assert.Equal(t, clusterName, cluster.GetLabels()[clusterNameLabel])

}

func TestIsClusterDisconnected(t *testing.T) {
	cases := []struct {
		name           string
		cluster        *clusterv1alpha1.Cluster
		isDisconnected bool
	}{
		{
			name: "cluster heartbeat long ago",
			cluster: &clusterv1alpha1.Cluster{
				ObjectMeta: metav1.ObjectMeta{
					Name: "test-cluster",
				},
				Spec: clusterv1alpha1.ClusterSpec{
					Name:              "test-cluster",
					KubernetesVersion: "v1.33",
				},
				Status: clusterv1alpha1.ClusterStatus{
					Conditions: []clusterv1alpha1.ClusterCondition{
						{
							Type:               clusterv1alpha1.ClusterReady,
							Status:             metav1.ConditionTrue,
							ObservedGeneration: 1,
							LastHeartbeatTime: metav1.Time{
								Time: time.Now().Add(-11 * time.Second),
							},
						},
					},
				},
			},
			isDisconnected: true,
		},
		{
			name: "cluster is not ready",
			cluster: &clusterv1alpha1.Cluster{
				ObjectMeta: metav1.ObjectMeta{
					Name: "test-cluster",
				},
				Spec: clusterv1alpha1.ClusterSpec{
					Name:              "test-cluster",
					KubernetesVersion: "v1.33",
				},
				Status: clusterv1alpha1.ClusterStatus{
					Conditions: []clusterv1alpha1.ClusterCondition{
						{
							Type:   clusterv1alpha1.ClusterReady,
							Status: metav1.ConditionFalse,
						},
					},
				},
			},
			isDisconnected: true,
		},
	}
	deadline := 10 * time.Second
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			isDisconnected := isClusterDisconnected(tc.cluster, deadline)
			assert.Equal(t, tc.isDisconnected, isDisconnected)
		})
	}

}

func TestIsDeploymentAutoscaler(t *testing.T) {
	defaultName := "whatever"
	defaultNamespace := "default"
	lunaName := "luna-manager"
	caName := "cluster-autoscaler"
	caAwsName := "aws-cluster-autoscaler"
	emptyLabels := map[string]string{}
	appCALabels := map[string]string{"app": caName}
	appK8sCALabels := map[string]string{"app.kubernetes.io/name": caAwsName}
	componentCALabels := map[string]string{"app.kubernetes.io/component": lunaName}
	testCases := []struct {
		name        string
		deployName  string
		srvAcntName string
		deployLabs  map[string]string
		templtLabs  map[string]string
		expected    bool
	}{
		{
			name:        "not an autoscaler deployment",
			deployName:  defaultName,
			srvAcntName: defaultName,
			deployLabs:  emptyLabels,
			templtLabs:  emptyLabels,
			expected:    false,
		},
		{
			name:        "autoscaler deployment, cluster autoscaler",
			deployName:  caName,
			srvAcntName: defaultName,
			deployLabs:  emptyLabels,
			templtLabs:  emptyLabels,
			expected:    true,
		},
		{
			name:        "autoscaler deployment, cluster autoscaler helm",
			deployName:  caAwsName,
			srvAcntName: defaultName,
			deployLabs:  emptyLabels,
			templtLabs:  emptyLabels,
			expected:    true,
		},
		{
			name:        "autoscaler deployment, cluster autoscaler eks tutorial",
			deployName:  defaultName,
			srvAcntName: defaultName,
			deployLabs:  appCALabels,
			templtLabs:  emptyLabels,
			expected:    true,
		},
		{
			name:        "autoscaler deployment, cluster autoscaler helm any release",
			deployName:  defaultName,
			srvAcntName: defaultName,
			deployLabs:  emptyLabels,
			templtLabs:  appK8sCALabels,
			expected:    true,
		},
		{
			name:        "luna service account name",
			deployName:  defaultName,
			srvAcntName: lunaName,
			deployLabs:  emptyLabels,
			templtLabs:  emptyLabels,
			expected:    true,
		},
		{
			name:        "luna label",
			deployName:  defaultName,
			srvAcntName: defaultName,
			deployLabs:  emptyLabels,
			templtLabs:  componentCALabels,
			expected:    true,
		},
	}
	deployment := &appsv1.Deployment{}
	deployment.Status.AvailableReplicas = 1
	deployment.Status.ReadyReplicas = 1
	deployment.SetNamespace(defaultNamespace)
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			deployment.SetName(tc.deployName)
			deployment.Spec.Template.Spec.ServiceAccountName = tc.srvAcntName
			deployment.SetLabels(tc.deployLabs)
			deployment.Spec.Template.SetLabels(tc.templtLabs)
			isDepAutoscaler := IsDeploymentAutoscaler(deployment)
			assert.Equal(t, tc.expected, isDepAutoscaler)
		})
	}
}

func TestReconcileClustersReadiness(t *testing.T) {
	var buf bytes.Buffer
	klog.SetOutput(&buf)
	klog.LogToStderr(false)
	scheme := runtimefake.NewClientBuilder().Build().Scheme()
	assert.NoError(t, clusterv1alpha1.Install(scheme))
	fakeClient := runtimefake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&clusterv1alpha1.Cluster{}).Build()

	clusters := []*clusterv1alpha1.Cluster{
		{
			// cluster just got back online
			ObjectMeta: metav1.ObjectMeta{Name: "cluster-1"},
			Status: clusterv1alpha1.ClusterStatus{Conditions: []clusterv1alpha1.ClusterCondition{
				{
					Type:               clusterv1alpha1.ClusterReady,
					Status:             metav1.ConditionTrue,
					LastTransitionTime: metav1.NewTime(time.Now()),
					LastHeartbeatTime:  metav1.NewTime(time.Now()),
				},
			}},
		},
		{
			ObjectMeta: metav1.ObjectMeta{Name: "disconnected-cluster"},
			Status: clusterv1alpha1.ClusterStatus{Conditions: []clusterv1alpha1.ClusterCondition{
				{
					Type:              clusterv1alpha1.ClusterReady,
					Status:            metav1.ConditionTrue,
					LastHeartbeatTime: metav1.NewTime(time.Now().Add(-time.Hour)),
				},
			}},
		},
		{
			ObjectMeta: metav1.ObjectMeta{Name: "cluster-connected"},
			Status: clusterv1alpha1.ClusterStatus{Conditions: []clusterv1alpha1.ClusterCondition{
				{
					Type:               clusterv1alpha1.ClusterReady,
					Status:             metav1.ConditionTrue,
					LastTransitionTime: metav1.NewTime(time.Now().Add(-time.Hour)),
					LastHeartbeatTime:  metav1.NewTime(time.Now()),
				},
			}},
		},
	}

	for _, c := range clusters {
		assert.NoError(t, fakeClient.Create(context.TODO(), c))
	}

	err := ReconcileClustersReadiness(
		context.TODO(),
		fakeClient,
		5*time.Minute,
		false,
		time.Hour,
		false,
		nil,
		0,
		newFakeClusterLister(fakeClient),
	)
	assert.NoError(t, err)
	lines := strings.Split(buf.String(), "\n")
	assert.Len(t, lines, 4)
	assert.Contains(t, lines[0], "cluster cluster-1 is now ready")
	assert.Contains(t, lines[1], "cluster disconnected-cluster is disconnected, marking as not ready")
	assert.Contains(t, lines[2], "marked cluster disconnected-cluster as not ready because cluster condition.lastHeartbeatTime is too old")
	assert.Equal(t, "", lines[3])
}

func TestCloneCluster(t *testing.T) {
	scheme := runtimefake.NewClientBuilder().Build().Scheme()
	assert.NoError(t, clusterv1alpha1.Install(scheme))
	fakeClient := runtimefake.NewClientBuilder().WithScheme(scheme).
		WithStatusSubresource(&clusterv1alpha1.Cluster{}).Build()

	source := clusterv1alpha1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Name: "source-cluster"},
		Spec: clusterv1alpha1.ClusterSpec{
			Name:              "source-cluster",
			Provider:          "kind", // unknown to GetClusterNodegroups: no cloud call
			Region:            "us-east-1",
			KubernetesVersion: "1.29",
			KubernetesCluster: "source-cluster",
		},
		Status: clusterv1alpha1.ClusterStatus{
			// Source is half-consumed: available differs from capacity so a wrong
			// assignment in CloneCluster cannot go unnoticed.
			AvailableResources: map[string]corev1.ResourceList{
				"node-1": {corev1.ResourceCPU: resource.MustParse("4")},
			},
			CapacityResources: map[string]corev1.ResourceList{
				"node-1": {corev1.ResourceCPU: resource.MustParse("10")},
			},
			TotalAvailableResources: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("4")},
			TotalCapacityResources:  corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("10")},
			NodeGroupsConfigs:       map[string]clusterv1alpha1.NodeGroupConfig{},
			NodeTaints: map[string][]corev1.Taint{
				"node-1": {{Key: "gpu", Value: "true", Effect: corev1.TaintEffectNoSchedule}},
			},
			NodeLabels: map[string]map[string]string{
				"node-1": {"node.kubernetes.io/instance-type": "p5.48xlarge"},
			},
		},
	}

	assert.NoError(t, CloneCluster(context.TODO(), fakeClient, "cloned-cluster", source))

	clone := &clusterv1alpha1.Cluster{}
	assert.NoError(t, fakeClient.Get(context.TODO(), types.NamespacedName{Name: "cloned-cluster"}, clone))

	assert.Equal(t, source.Status.AvailableResources, clone.Status.AvailableResources)
	assert.Equal(t, source.Status.CapacityResources, clone.Status.CapacityResources)
	assert.Equal(t, source.Status.TotalAvailableResources, clone.Status.TotalAvailableResources,
		"clone must inherit the source's total availability, not its total capacity")
	assert.Equal(t, source.Status.TotalCapacityResources, clone.Status.TotalCapacityResources)
	assert.Equal(t, source.Status.NodeTaints, clone.Status.NodeTaints,
		"clone must inherit node taints so reservations on it honor tolerations")
	assert.Equal(t, source.Status.NodeLabels, clone.Status.NodeLabels,
		"clone must inherit node labels so reservations on it honor node selectors/affinity")
	assert.Equal(t, 40, clone.Status.PercentAvailableResources[corev1.ResourceCPU],
		"percent must be computed from available/capacity of the clone")

	// Clone starts not-ready/not-idle/not-standby.
	ready := FindClusterCondition(clone.Status.Conditions, clusterv1alpha1.ClusterReady)
	assert.NotNil(t, ready)
	assert.Equal(t, metav1.ConditionFalse, ready.Status)
}

// A clone inherits its source cluster's fields and exists only to be scaled by
// the JIT path, so it is held to the JIT allow-lists that CreateCluster no
// longer applies to agent registration.
func TestCloneClusterRejectsFieldsUnusableForJIT(t *testing.T) {
	scheme := runtimefake.NewClientBuilder().Build().Scheme()
	assert.NoError(t, clusterv1alpha1.Install(scheme))
	fakeClient := runtimefake.NewClientBuilder().WithScheme(scheme).Build()

	// An on-prem source cluster whose zone label carries a '.' registers fine
	// but cannot be used as a JIT clone.
	source := clusterv1alpha1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Name: "source-cluster"},
		Spec: clusterv1alpha1.ClusterSpec{
			Name:              "source-cluster",
			Provider:          "kind",
			Region:            "dc1.rack3",
			Zone:              "dc1.rack3",
			KubernetesVersion: "1.29",
			KubernetesCluster: "source-cluster",
		},
	}

	assert.Error(t, CloneCluster(context.TODO(), fakeClient, "cloned-cluster", source))
	err := fakeClient.Get(context.TODO(), types.NamespacedName{Name: "cloned-cluster"}, &clusterv1alpha1.Cluster{})
	assert.Error(t, err, "a clone the JIT path could not use must not be persisted")
}
