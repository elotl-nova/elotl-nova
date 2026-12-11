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
	"testing"
	"time"

	clusterv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/cluster/v1alpha1"
	policyv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/policy/v1alpha1"
	"github.com/stretchr/testify/assert"
	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	runtimefake "sigs.k8s.io/controller-runtime/pkg/client/fake"

	novaresources "github.com/elotl-nova/elotl-nova/pkg/nova/resources"
)

func TestControlPlaneStatus(t *testing.T) {
	ns := "elotl"

	runningDeployStatus := appsv1.DeploymentStatus{
		Replicas:            1,
		UpdatedReplicas:     1,
		ReadyReplicas:       1,
		AvailableReplicas:   1,
		UnavailableReplicas: 0,
	}
	runningStatefulSetStatus := appsv1.StatefulSetStatus{
		Replicas:          1,
		ReadyReplicas:     1,
		CurrentReplicas:   1,
		UpdatedReplicas:   1,
		AvailableReplicas: 1,
	}
	notRunningDeployStatus := appsv1.DeploymentStatus{
		Replicas:            1,
		UpdatedReplicas:     1,
		ReadyReplicas:       0,
		AvailableReplicas:   0,
		UnavailableReplicas: 1,
	}
	notRunningStatefulSetStatus := appsv1.StatefulSetStatus{
		Replicas:          1,
		ReadyReplicas:     0,
		CurrentReplicas:   1,
		UpdatedReplicas:   1,
		AvailableReplicas: 0,
	}

	cases := []struct {
		name                                                          string
		apiServerStatus, controllerManagerStatus, novaSchedulerStatus appsv1.DeploymentStatus
		etcdStatus                                                    appsv1.StatefulSetStatus
		expectedOutput                                                string
		expectedError                                                 bool
	}{
		{
			name:                    "control plane healthy",
			apiServerStatus:         runningDeployStatus,
			controllerManagerStatus: runningDeployStatus,
			novaSchedulerStatus:     runningDeployStatus,
			etcdStatus:              runningStatefulSetStatus,
			expectedOutput: `Checking status of Nova Control Plane Components

* API Server status... Running √
* Kube-controller-manager status... Running √
* ETCD status... Running √
* Nova scheduler status... Running √
`,
			expectedError: false,
		},
		{
			name:                    "etcd unhealthy",
			apiServerStatus:         runningDeployStatus,
			controllerManagerStatus: runningDeployStatus,
			novaSchedulerStatus:     runningDeployStatus,
			etcdStatus:              notRunningStatefulSetStatus,
			expectedOutput: `Checking status of Nova Control Plane Components

* API Server status... Running √
* Kube-controller-manager status... Running √
* ETCD status... not ready ×
* Nova scheduler status... Running √
`,
			expectedError: true,
		},
		{
			name:                    "apiserver unhealthy",
			apiServerStatus:         notRunningDeployStatus,
			controllerManagerStatus: runningDeployStatus,
			novaSchedulerStatus:     runningDeployStatus,
			etcdStatus:              runningStatefulSetStatus,
			expectedOutput: `Checking status of Nova Control Plane Components

* API Server status... not ready ×
* Kube-controller-manager status... Running √
* ETCD status... Running √
* Nova scheduler status... Running √
`,
			expectedError: true,
		},
		{
			name:                    "kube-controller-manager unhealthy",
			apiServerStatus:         runningDeployStatus,
			controllerManagerStatus: notRunningDeployStatus,
			novaSchedulerStatus:     runningDeployStatus,
			etcdStatus:              runningStatefulSetStatus,
			expectedOutput: `Checking status of Nova Control Plane Components

* API Server status... Running √
* Kube-controller-manager status... not ready ×
* ETCD status... Running √
* Nova scheduler status... Running √
`,
			expectedError: true,
		},
		{
			name:                    "nova-scheduler unhealthy",
			apiServerStatus:         runningDeployStatus,
			controllerManagerStatus: runningDeployStatus,
			novaSchedulerStatus:     notRunningDeployStatus,
			etcdStatus:              runningStatefulSetStatus,
			expectedOutput: `Checking status of Nova Control Plane Components

* API Server status... Running √
* Kube-controller-manager status... Running √
* ETCD status... Running √
* Nova scheduler status... not ready ×
`,
			expectedError: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			replicas := int32(1)
			apiServer := &appsv1.Deployment{
				ObjectMeta: metav1.ObjectMeta{
					Name:      novaresources.APIServerName,
					Namespace: ns,
					Labels:    map[string]string{novaresources.ComponentKey: novaresources.APIServerName},
				},
				Spec: appsv1.DeploymentSpec{
					Replicas: &replicas,
					Selector: &metav1.LabelSelector{
						MatchLabels: map[string]string{novaresources.ComponentKey: novaresources.APIServerName},
					},
				},
			}
			controllerManager := &appsv1.Deployment{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "kube-controller-manager",
					Namespace: ns,
					Labels:    map[string]string{novaresources.ComponentKey: "controller-manager"},
				},
				Spec: appsv1.DeploymentSpec{
					Replicas: &replicas,
					Selector: &metav1.LabelSelector{
						MatchLabels: map[string]string{novaresources.ComponentKey: "controller-manager"},
					},
				},
			}
			novaScheduler := &appsv1.Deployment{
				ObjectMeta: metav1.ObjectMeta{
					Name:      novaresources.NovaSchedulerName,
					Namespace: ns,
					Labels:    map[string]string{novaresources.ComponentKey: novaresources.NovaSchedulerName},
				},
				Spec: appsv1.DeploymentSpec{
					Replicas: &replicas,
					Selector: &metav1.LabelSelector{
						MatchLabels: map[string]string{novaresources.ComponentKey: novaresources.NovaSchedulerName},
					},
				},
			}
			etcd := &appsv1.StatefulSet{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "etcd",
					Namespace: ns,
					Labels:    map[string]string{"app": "etcd"},
				},
				Spec: appsv1.StatefulSetSpec{
					Replicas: &replicas,
					Selector: &metav1.LabelSelector{
						MatchLabels: map[string]string{"app": "etcd"},
					},
				},
			}
			apiServer.Status = tc.apiServerStatus
			controllerManager.Status = tc.controllerManagerStatus
			novaScheduler.Status = tc.novaSchedulerStatus
			etcd.Status = tc.etcdStatus
			fakeClient := runtimefake.NewClientBuilder().WithRuntimeObjects(apiServer, controllerManager, novaScheduler, etcd).Build()
			var b bytes.Buffer
			err := controlPlaneStatus(context.TODO(), fakeClient, &b, 100*time.Millisecond, ns)
			assert.Equal(t, tc.expectedOutput, b.String())
			if tc.expectedError {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestCheckNovaCRDs(t *testing.T) {
	clusters := []clusterv1alpha1.Cluster{
		{
			ObjectMeta: metav1.ObjectMeta{Name: "cluster-1"},
			Status: clusterv1alpha1.ClusterStatus{
				Conditions: []clusterv1alpha1.ClusterCondition{
					{
						Type:   clusterv1alpha1.ClusterReady,
						Status: metav1.ConditionTrue,
					},
				},
			},
		},
		{
			ObjectMeta: metav1.ObjectMeta{Name: "cluster-2"},
			Status: clusterv1alpha1.ClusterStatus{
				Conditions: []clusterv1alpha1.ClusterCondition{
					{
						Type:   clusterv1alpha1.ClusterReady,
						Status: metav1.ConditionTrue,
					},
				},
			},
		},
	}
	schedulePolicies := []policyv1alpha1.SchedulePolicy{
		{
			ObjectMeta: metav1.ObjectMeta{Name: "policy-1"},
		},
	}

	cases := []struct {
		name           string
		newClient      func() client.Client
		clusters       []clusterv1alpha1.Cluster
		policies       []policyv1alpha1.SchedulePolicy
		expectedOutput string
		expectedError  bool
	}{
		{
			name: "no cluster connected",
			newClient: func() client.Client {
				fakeClient := runtimefake.NewClientBuilder().Build()
				assert.NoError(t, clusterv1alpha1.Install(fakeClient.Scheme()))
				assert.NoError(t, policyv1alpha1.Install(fakeClient.Scheme()))
				return fakeClient
			},
			clusters: []clusterv1alpha1.Cluster{},
			policies: schedulePolicies,
			expectedOutput: `Checking presence of Nova Custom Resource Definitions

* Cluster CRD presence... installed √
	0 workload clusters connected ‼
		please connect at least one Cluster, otherwise Nova does not have a target cluster to run your workloads. Connecting clusters can be done by running novactl install agent <cluster-name> in correct Kube context.
* SchedulePolicy CRD presence... installed √
	* 1 SchedulePolicies defined √
* ScheduleGroup CRD presence... installed √
`,
			expectedError: false,
		},
		{
			name: "no schedule policy defined",
			newClient: func() client.Client {
				fakeClient := runtimefake.NewClientBuilder().Build()
				assert.NoError(t, clusterv1alpha1.Install(fakeClient.Scheme()))
				assert.NoError(t, policyv1alpha1.Install(fakeClient.Scheme()))
				return fakeClient
			},
			clusters: clusters,
			policies: []policyv1alpha1.SchedulePolicy{},
			expectedOutput: `Checking presence of Nova Custom Resource Definitions

* Cluster CRD presence... installed √
	* Cluster cluster-1 connected and ready √
	* Cluster cluster-2 connected and ready √
* SchedulePolicy CRD presence... installed √
	* 0 SchedulePolicies defined ‼
		please create at least one SchedulePolicy, otherwise Nova does not know where to run your workloads. SchedulePolicy spec: https://docs.elotl.co/nova/intro
* ScheduleGroup CRD presence... installed √
`,
			expectedError: false,
		},
		{
			name: "all good",
			newClient: func() client.Client {
				fakeClient := runtimefake.NewClientBuilder().Build()
				assert.NoError(t, clusterv1alpha1.Install(fakeClient.Scheme()))
				assert.NoError(t, policyv1alpha1.Install(fakeClient.Scheme()))

				return fakeClient
			},
			clusters: clusters,
			policies: schedulePolicies,
			expectedOutput: `Checking presence of Nova Custom Resource Definitions

* Cluster CRD presence... installed √
	* Cluster cluster-1 connected and ready √
	* Cluster cluster-2 connected and ready √
* SchedulePolicy CRD presence... installed √
	* 1 SchedulePolicies defined √
* ScheduleGroup CRD presence... installed √
`,
			expectedError: false,
		},
	}

	for _, tc := range cases {
		testcase := tc
		t.Run(testcase.name, func(t *testing.T) {

			fakeClient := testcase.newClient()
			var b bytes.Buffer
			for _, p := range testcase.policies {
				pp := p.DeepCopy()
				pp.SetGroupVersionKind(schema.GroupVersionKind{Kind: "SchedulePolicy"})
				assert.NoError(t, fakeClient.Create(context.TODO(), pp))
			}
			for _, c := range testcase.clusters {
				cc := c.DeepCopy()
				cc.SetGroupVersionKind(schema.GroupVersionKind{Kind: "Cluster"})
				assert.NoError(t, fakeClient.Create(context.TODO(), cc))
			}
			err := checkNovaCRDs(context.TODO(), fakeClient, &b, 100*time.Millisecond)
			assert.Equal(t, testcase.expectedOutput, b.String())
			if testcase.expectedError {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}
