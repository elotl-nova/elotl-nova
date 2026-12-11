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
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/elotl-nova/elotl-nova/pkg/e2etest"

	"github.com/elotl-nova/elotl-nova/pkg/nova"
	"k8s.io/apimachinery/pkg/labels"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"k8s.io/apimachinery/pkg/types"

	policyv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/policy/v1alpha1"
	recoveryv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/recovery/v1alpha1"
	elotlk8s "github.com/elotl-nova/elotl-nova/pkg/kubernetes"
	"github.com/stretchr/testify/assert"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/scheme"
)

func TestPerconaDR(t *testing.T) {

	t.Skip("//FIXME when Nova for DR is prioritized. Skipping test")
	clients := getKubeClients(t)
	ctx, cancel := defaultContext()
	defer cancel()
	crds := loadPerconaCRDs(t)

	filesDir := "testdata/disaster-recovery/percona-minio/"

	// install Percona Operator & CRDs on all clusters

	ns := &corev1.Namespace{}
	elotlk8s.LoadResourceFromYaml(t, filesDir+"ns.yaml", ns)
	percona := loadPerconaOperator(t, ns.GetName())

	sp := &policyv1alpha1.SchedulePolicy{}
	elotlk8s.LoadResourceFromYaml(t, filesDir+"schedule-policy-all.yaml", sp)

	spCluster1 := &policyv1alpha1.SchedulePolicy{}
	spCluster2 := &policyv1alpha1.SchedulePolicy{}
	elotlk8s.LoadResourceFromYaml(t, filesDir+"schedule-policy-1.yaml", spCluster1)
	elotlk8s.LoadResourceFromYaml(t, filesDir+"schedule-policy-2.yaml", spCluster2)

	recoveryPlan := &recoveryv1alpha1.RecoveryPlan{}
	elotlk8s.LoadResourceFromYaml(t, filesDir+"recovery-plan.yaml", recoveryPlan)

	HAProxyCM := &corev1.ConfigMap{}
	elotlk8s.LoadResourceFromYaml(t, filesDir+"haproxy_cm.yaml", HAProxyCM)

	alert := &recoveryv1alpha1.ReceivedAlert{}
	elotlk8s.LoadResourceFromYaml(t, filesDir+"alert.yaml", alert)

	pgClusterGVK := schema.GroupVersionKind{
		Group:   "pg.percona.com",
		Version: "v2beta1",
		Kind:    "PerconaPGCluster",
	}
	cluster1 := &unstructured.Unstructured{
		Object: map[string]interface{}{},
	}

	cluster1.SetGroupVersionKind(pgClusterGVK)

	cluster2 := &unstructured.Unstructured{
		Object: map[string]interface{}{},
	}

	cluster2.SetGroupVersionKind(pgClusterGVK)

	elotlk8s.LoadResourceFromYaml(t, filesDir+"cluster_1_cr.yaml", cluster1)
	elotlk8s.LoadResourceFromYaml(t, filesDir+"cluster_2_cr.yaml", cluster2)

	assert.NoError(t, clients.novaRuntimeClient.Create(ctx, sp))
	assert.NoError(t, clients.novaRuntimeClient.Create(ctx, spCluster1))
	assert.NoError(t, clients.novaRuntimeClient.Create(ctx, spCluster2))

	for _, crd := range crds {
		_ = clients.novaRuntimeClient.Create(ctx, crd)
	}

	require.NoError(t, clients.novaRuntimeClient.Create(ctx, ns))

	require.NoError(t, clients.novaRuntimeClient.Create(ctx, percona.serviceAccount))
	require.NoError(t, clients.novaRuntimeClient.Create(ctx, percona.role))
	require.NoError(t, clients.novaRuntimeClient.Create(ctx, percona.roleBinding))
	require.NoError(t, clients.novaRuntimeClient.Create(ctx, percona.deployment))

	// check if percona operator is running in workload clusters
	timeout := 240 * time.Second
	require.NoError(t, waitForDeploymentRunning(
		ctx, t, clients.workload1ClusterClient, percona.deployment.GetNamespace(),
		percona.deployment.GetName(), *percona.deployment.Spec.Replicas, timeout,
	))
	require.NoError(t, waitForDeploymentRunning(
		ctx, t, clients.workload2ClusterClient, percona.deployment.GetNamespace(),
		percona.deployment.GetName(), *percona.deployment.Spec.Replicas, timeout,
	))

	// percona operator installed on all workload clusters

	// create PGClusters

	assert.NoError(t, clients.novaRuntimeClient.Create(ctx, cluster1))
	assert.NoError(t, clients.novaRuntimeClient.Create(ctx, cluster2))

	// create recovery plan
	assert.NoError(t, clients.novaRuntimeClient.Create(ctx, recoveryPlan))

	// create HA Proxy configmap
	assert.NoError(t, clients.novaRuntimeClient.Create(ctx, HAProxyCM))

	// wait for percona cluster host
	cluster2Host := "dummy"
	t.Logf("waiting for perconapgcluster %s .status.pgbouncer.ready == 3", cluster2.GetName())
	assert.NoError(t, e2etest.PollUntilTimeout(ctx, time.Second*2, timeout, false, func(ctx context.Context) (bool, error) {
		cluster := &unstructured.Unstructured{
			Object: map[string]interface{}{},
		}

		cluster.SetGroupVersionKind(pgClusterGVK)
		assert.NoError(t, clients.workload2RuntimeClient.Get(ctx, types.NamespacedName{Namespace: cluster2.GetNamespace(), Name: cluster2.GetName()}, cluster))
		ready, _, err := unstructured.NestedInt64(cluster.UnstructuredContent(), "status", "pgbouncer", "ready")
		assert.NoError(t, err)
		if ready == 3 {
			t.Logf(".status.pgbouncer.ready is %v", ready)
			cluster2Host, _, err = unstructured.NestedString(cluster.UnstructuredContent(), "status", "host")
			if err != nil {
				return false, err
			}
			return true, nil
		}
		return false, err
	}))

	// simulate alert trigger
	t.Logf("creating alert %#v", alert)
	assert.NoError(t, clients.novaRuntimeClient.Create(ctx, alert))

	// wait for HAProxy ConfigMap change
	t.Logf("waiting for configmap %s/%s patch", HAProxyCM.GetNamespace(), HAProxyCM.GetName())
	assert.NoError(t, e2etest.PollUntilTimeout(ctx, time.Second*2, timeout, false, func(ctx context.Context) (bool, error) {
		cm := &corev1.ConfigMap{}

		err := clients.novaRuntimeClient.Get(ctx, types.NamespacedName{Namespace: HAProxyCM.GetNamespace(), Name: HAProxyCM.GetName()}, cm)
		if err != nil {
			return false, err
		}
		if strings.Contains(cm.Data["haproxy.cfg"], cluster2Host) {
			return true, nil
		}
		return false, err
	}))

	// verify that recovery run happened
	mapSel := map[string]string{
		nova.RecoveryPlanNameLabel: recoveryPlan.GetName(),
	}

	recoveryRunList := &recoveryv1alpha1.RecoveryRunList{}
	assert.NoError(t, clients.novaRuntimeClient.List(ctx, recoveryRunList, &client.ListOptions{LabelSelector: labels.SelectorFromSet(mapSel)}))
	assert.Len(t, recoveryRunList.Items, 1)
	recoveryRun := recoveryRunList.Items[0]
	assert.Equal(t, recoveryv1alpha1.RecoveryCompleted, recoveryRun.Status.Phase)

	// cleanup

	assert.NoError(t, clients.novaRuntimeClient.Delete(ctx, cluster1))
	assert.NoError(t, clients.novaRuntimeClient.Delete(ctx, cluster2))
	assert.NoError(t, clients.novaRuntimeClient.Delete(ctx, recoveryPlan))
	assert.NoError(t, clients.novaRuntimeClient.Delete(ctx, HAProxyCM))

	assert.NoError(t, clients.novaRuntimeClient.Delete(ctx, alert))

	assert.NoError(t, clients.novaRuntimeClient.Delete(ctx, percona.deployment))
	assert.NoError(t, clients.novaRuntimeClient.Delete(ctx, percona.roleBinding))
	assert.NoError(t, clients.novaRuntimeClient.Delete(ctx, percona.role))
	assert.NoError(t, clients.novaRuntimeClient.Delete(ctx, percona.serviceAccount))

	assert.NoError(t, waitForObjectDeletion(ctx, t, clients.novaRuntimeClient, percona.deployment.GetNamespace(), percona.deployment.GetName(), deployGvk, timeout))
	assert.NoError(t, waitForObjectDeletion(ctx, t, clients.workload1RuntimeClient, percona.deployment.GetNamespace(), percona.deployment.GetName(), deployGvk, timeout))
	assert.NoError(t, waitForObjectDeletion(ctx, t, clients.workload2RuntimeClient, percona.deployment.GetNamespace(), percona.deployment.GetName(), deployGvk, timeout))

	assert.NoError(t, clients.novaRuntimeClient.Delete(ctx, sp))
	assert.NoError(t, clients.novaRuntimeClient.Delete(ctx, spCluster1))
	assert.NoError(t, clients.novaRuntimeClient.Delete(ctx, spCluster2))

}

type perconaOperator struct {
	serviceAccount *corev1.ServiceAccount
	role           *rbacv1.Role
	roleBinding    *rbacv1.RoleBinding
	deployment     *appsv1.Deployment
}

func loadPerconaOperator(t *testing.T, overrideNamespace string) *perconaOperator {
	t.Helper()
	fname := "testdata/disaster-recovery/percona-minio/percona_operator2.yaml"
	data, err := os.ReadFile(fname)
	if err != nil {
		t.Fatal(err)
	}
	decoder := scheme.Codecs.UniversalDeserializer()
	result := &perconaOperator{}

	for _, resourceYAML := range strings.Split(string(data), "---") {

		// skip empty documents, `Decode` will fail on them
		if len(resourceYAML) == 0 {
			continue
		}

		// - obj is the API object (e.g., Deployment)
		// - groupVersionKind is a generic object that allows
		//   detecting the API type we are dealing with, for
		//   accurate type casting later.
		obj, groupVersionKind, err := decoder.Decode(
			[]byte(resourceYAML),
			nil,
			nil)
		if err != nil {
			t.Log(err)
			continue
		}
		switch groupVersionKind.Kind {
		case "Deployment":
			result.deployment = obj.(*appsv1.Deployment)
			if overrideNamespace != "" {
				result.deployment.SetNamespace(overrideNamespace)
			}
		case "Role":
			result.role = obj.(*rbacv1.Role)
			if overrideNamespace != "" {
				result.role.SetNamespace(overrideNamespace)
			}
		case "RoleBinding":
			result.roleBinding = obj.(*rbacv1.RoleBinding)
			if overrideNamespace != "" {
				result.roleBinding.SetNamespace(overrideNamespace)
			}
		case "ServiceAccount":
			result.serviceAccount = obj.(*corev1.ServiceAccount)
			if overrideNamespace != "" {
				result.serviceAccount.SetNamespace(overrideNamespace)
			}

		}

	}
	return result
}

func loadPerconaCRDs(t *testing.T) []*apiextensionsv1.CustomResourceDefinition {
	t.Helper()
	fname := "testdata/disaster-recovery/percona-minio/percona_crds.yaml"
	data, err := os.ReadFile(fname)
	if err != nil {
		t.Fatal(err)
	}
	assert.NoError(t, apiextensionsv1.AddToScheme(scheme.Scheme))
	decoder := scheme.Codecs.UniversalDeserializer()
	result := []*apiextensionsv1.CustomResourceDefinition{}

	for _, resourceYAML := range strings.Split(string(data), "---") {

		// skip empty documents, `Decode` will fail on them
		if len(resourceYAML) == 0 {
			continue
		}

		obj, _, err := decoder.Decode(
			[]byte(resourceYAML),
			nil,
			nil)
		if err != nil {
			t.Log(err)
			continue
		}
		crd := obj.(*apiextensionsv1.CustomResourceDefinition)
		result = append(result, crd)
	}
	return result
}
