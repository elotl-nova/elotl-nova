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

//go:build envtest

package nova

import (
	"testing"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	clusterv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/cluster/v1alpha1"
	policyv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/policy/v1alpha1"
)

func TestEnvtest_SchedulePolicy_CRDCreateAndGet(t *testing.T) {
	ctx, cl := newEnvtestClient(t)

	policy := newEnvtestSchedulePolicy("test-policy")
	require.NoError(t, cl.Create(ctx, policy))

	fetched := &policyv1alpha1.SchedulePolicy{}
	require.NoError(t, cl.Get(ctx, types.NamespacedName{Name: policy.Name}, fetched))
	require.Equal(t, policy.Name, fetched.Name)
}

func TestEnvtest_ScheduleGroup_CRDCreateAndGet(t *testing.T) {
	ctx, cl := newEnvtestClient(t)

	group := &policyv1alpha1.ScheduleGroup{
		ObjectMeta: metav1.ObjectMeta{Name: "test-schedule-group"},
		ObjectRefs: []policyv1alpha1.ObjectRef{
			{
				GroupVersionKind: metav1.GroupVersionKind{
					Group:   "",
					Version: "v1",
					Kind:    "Pod",
				},
				NamespacedName: policyv1alpha1.NamespacedName{
					Namespace: "default",
					Name:      "test-pod",
				},
			},
		},
		Policy: policyv1alpha1.NamespacedName{Name: "test-policy"},
	}

	require.NoError(t, cl.Create(ctx, group))

	fetched := &policyv1alpha1.ScheduleGroup{}
	require.NoError(t, cl.Get(ctx, types.NamespacedName{Name: group.Name}, fetched))
	require.Equal(t, group.Name, fetched.Name)
	require.Equal(t, "test-policy", fetched.Policy.Name)
}

func TestEnvtest_ScheduleGroup_UpdateScheduledField(t *testing.T) {
	ctx, cl := newEnvtestClient(t)

	group := &policyv1alpha1.ScheduleGroup{
		ObjectMeta: metav1.ObjectMeta{Name: "sg-scheduled-test"},
		Policy:     policyv1alpha1.NamespacedName{Name: "test-policy"},
	}

	require.NoError(t, cl.Create(ctx, group))

	// Update the Scheduled field (top-level field, not a status subresource).
	fetched := &policyv1alpha1.ScheduleGroup{}
	require.NoError(t, cl.Get(ctx, types.NamespacedName{Name: group.Name}, fetched))

	fetched.Scheduled = true
	require.NoError(t, cl.Update(ctx, fetched))

	updated := &policyv1alpha1.ScheduleGroup{}
	require.NoError(t, cl.Get(ctx, types.NamespacedName{Name: group.Name}, updated))
	require.True(t, updated.Scheduled)
}

func TestEnvtest_SchedulerFullWorkflow(t *testing.T) {
	_, cfg := StartEnvTest(t, crdDirectory)

	ctx, cl := startManager(t, cfg)

	cluster := newEnvtestCluster("workload-cluster-1")
	require.NoError(t, cl.Create(ctx, cluster))

	policy := newEnvtestSchedulePolicy("scheduler-test-policy")
	require.NoError(t, cl.Create(ctx, policy))

	configMap := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "schedule-config",
			Namespace: "default",
			Labels:    map[string]string{ScheduleLabelKey: "true"},
		},
	}
	require.NoError(t, cl.Create(ctx, configMap))

	fetchedCluster := &clusterv1alpha1.Cluster{}
	require.NoError(t, cl.Get(ctx, types.NamespacedName{Name: cluster.Name}, fetchedCluster))
	require.Equal(t, cluster.Name, fetchedCluster.Name)

	fetchedPolicy := &policyv1alpha1.SchedulePolicy{}
	require.NoError(t, cl.Get(ctx, types.NamespacedName{Name: policy.Name}, fetchedPolicy))
	require.Equal(t, policy.Name, fetchedPolicy.Name)
}
