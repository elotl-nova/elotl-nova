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
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	clusterv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/cluster/v1alpha1"
)

func TestEnvtest_ClusterCRD_CreateAndGetCluster(t *testing.T) {
	ctx, cl := newEnvtestClient(t)

	cluster := newEnvtestCluster("test-cluster-1")
	require.NoError(t, cl.Create(ctx, cluster))

	fetched := &clusterv1alpha1.Cluster{}
	require.NoError(t, cl.Get(ctx, types.NamespacedName{Name: cluster.Name}, fetched))
	require.Equal(t, cluster.Name, fetched.Name)
	require.Equal(t, cluster.Spec.Name, fetched.Spec.Name)
}

func TestEnvtest_ClusterCRD_UpdateClusterStatus(t *testing.T) {
	ctx, cl := newEnvtestClient(t)

	cluster := newEnvtestCluster("test-cluster-status")
	require.NoError(t, cl.Create(ctx, cluster))

	// Update status subresource.
	fetched := &clusterv1alpha1.Cluster{}
	require.NoError(t, cl.Get(ctx, types.NamespacedName{Name: cluster.Name}, fetched))

	fetched.Status.ReadyStatus = "True"
	fetched.Status.Conditions = []clusterv1alpha1.ClusterCondition{}
	fetched.Status.LastUpdateTime = metav1.Now()
	require.NoError(t, cl.Status().Update(ctx, fetched))

	updated := &clusterv1alpha1.Cluster{}
	require.NoError(t, cl.Get(ctx, types.NamespacedName{Name: cluster.Name}, updated))
	require.Equal(t, "True", updated.Status.ReadyStatus)
}

func TestEnvtest_ClusterCRD_ListClusters(t *testing.T) {
	ctx, cl := newEnvtestClient(t)

	cluster := newEnvtestCluster("cluster-list-test")
	require.NoError(t, cl.Create(ctx, cluster))

	clusterList := &clusterv1alpha1.ClusterList{}
	require.NoError(t, cl.List(ctx, clusterList))
	require.NotEmpty(t, clusterList.Items)
}

func BenchmarkEnvtest_ClusterCRD_CreateGetDelete(b *testing.B) {
	cfg := startBenchEnv()

	cl, err := client.New(cfg, client.Options{Scheme: NewEnvtestScheme()})
	require.NoError(b, err)

	ctx := context.Background()

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		cluster := newEnvtestCluster(fmt.Sprintf("bench-cluster-%d", i))
		require.NoError(b, cl.Create(ctx, cluster))

		fetched := &clusterv1alpha1.Cluster{}
		require.NoError(b, cl.Get(ctx, types.NamespacedName{Name: cluster.Name}, fetched))

		require.NoError(b, cl.Delete(ctx, cluster))
	}
}

func TestEnvtest_ClusterCRD_ControllerManagerIntegration(t *testing.T) {
	_, cfg := StartEnvTest(t, crdDirectory)

	ctx, cl := startManager(t, cfg)

	cluster := newEnvtestCluster("mgr-cluster-test")
	require.NoError(t, cl.Create(ctx, cluster))

	fetched := &clusterv1alpha1.Cluster{}
	require.NoError(t, cl.Get(ctx, types.NamespacedName{Name: cluster.Name}, fetched))
	require.Equal(t, cluster.Name, fetched.Name)
}
