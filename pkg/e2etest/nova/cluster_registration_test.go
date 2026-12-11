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
	"testing"
	"time"

	"github.com/elotl-nova/elotl-nova/pkg/e2etest"

	v1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/elotl-nova/elotl-nova/pkg/nova"
	"github.com/stretchr/testify/assert"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
)

func TestClusterRegistrationAndRemoval(t *testing.T) {
	f := NewKindFixture(t, 0)
	cp := f.ControlPlane()
	novaClient := cp.RuntimeClient()
	clusterCRDClient := cp.ClusterCRDClient()
	clusterName := "cluster-registration-test"
	ctx := t.Context()
	saName := nova.AgentServiceAccountInCPName(clusterName)
	agentNamespace := kindNovaNamespace
	clusterNamespace := scheduleNamespace(clusterName)
	crbName := "nova:agent-role:cluster-registration-test"
	secretName := "cluster-registration-test-kubecfg"

	// The cluster is never contacted, so its details are placeholders. They do
	// not have to be usable by the JIT path: CreateCluster only rejects a name
	// the API server would reject (see pkg/nova/cluster_validation.go).
	_, err := nova.CreateCluster(ctx, clusterCRDClient, clusterName, &nova.ClusterDetails{
		KubernetesVersion: "non-existing",
		Provider:          "non-existing",
		Region:            "non-existing",
		Zone:              "non-existing",
		KubernetesCluster: "",
		NovaCreated:       false,
		AgentNamespace:    agentNamespace,
	})
	assert.NoError(t, err)
	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), cleanupTimeout)
		defer cleanCancel()
		if err := clusterCRDClient.ClusterV1alpha1().Clusters().Delete(cleanCtx, clusterName, v1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
			t.Errorf("cleanup: delete cluster: %v", err)
		}
	})

	// check if RBAC objects for cluster were created.  The
	// SA, role binding, secret and per-cluster namespace are created
	// by different reconcile paths that can land a few milliseconds
	// apart, so poll for all of them instead of one-shot Gets.
	ns := &corev1.Namespace{}
	sa := &corev1.ServiceAccount{}
	crb := &rbacv1.ClusterRoleBinding{}
	secret := &corev1.Secret{}
	assert.NoError(t, e2etest.PollUntilTimeout(ctx, time.Second, clusterRegistrationTimeout, false, func(ctx context.Context) (bool, error) {
		err := novaClient.Get(ctx, types.NamespacedName{Namespace: agentNamespace, Name: saName}, sa)
		if err == nil {
			return true, nil
		}
		return false, err
	}))
	assert.NoError(t, e2etest.PollUntilTimeout(ctx, time.Second, clusterRegistrationTimeout, false, func(ctx context.Context) (bool, error) {
		if err := novaClient.Get(ctx, types.NamespacedName{Name: crbName}, crb); err != nil {
			return false, nil
		}
		if err := novaClient.Get(ctx, types.NamespacedName{Name: secretName, Namespace: agentNamespace}, secret); err != nil {
			return false, nil
		}
		if err := novaClient.Get(ctx, types.NamespacedName{Name: clusterNamespace}, ns); err != nil {
			return false, nil
		}
		return true, nil
	}), "cluster role binding %s, secret %s and namespace %s should be created", crbName, secretName, clusterNamespace)

	assert.NoError(t, clusterCRDClient.ClusterV1alpha1().Clusters().Delete(ctx, clusterName, v1.DeleteOptions{}))

	// check if RBAC objects for cluster were deleted
	assert.NoError(t, waitForObjectDeletion(ctx, t, novaClient, agentNamespace, saName, schema.GroupVersionKind{Group: "", Version: "v1", Kind: "ServiceAccount"}, clusterRegistrationTimeout))
	assert.NoError(t, waitForObjectDeletion(ctx, t, novaClient, agentNamespace, secretName, schema.GroupVersionKind{Group: "", Version: "v1", Kind: "Secret"}, clusterRegistrationTimeout))
	assert.NoError(t, e2etest.PollUntilTimeout(ctx, time.Second, clusterRegistrationTimeout, false, func(ctx context.Context) (bool, error) {
		err := novaClient.Get(ctx, types.NamespacedName{Name: crbName}, crb)
		if apierrors.IsNotFound(err) {
			return true, nil
		}
		return false, err
	}), "cluster role binding %s should be deleted", crbName)
}
