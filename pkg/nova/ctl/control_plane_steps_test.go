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

package ctl

import (
	"context"
	"net/http"
	"sync/atomic"
	"testing"

	novaresources "github.com/elotl-nova/elotl-nova/pkg/nova/resources"
	"github.com/stretchr/testify/assert"
	appsv1 "k8s.io/api/apps/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	schedulerDeploymentPath = "/apis/apps/v1/namespaces/elotl/deployments/" + novaresources.NovaSchedulerName
	agentInitRolePath       = "/apis/rbac.authorization.k8s.io/v1/clusterroles/" + novaresources.NovaAgentInitName
	agentInitBindingPath    = "/apis/rbac.authorization.k8s.io/v1/clusterrolebindings/" + novaresources.NovaAgentInitName
	elotlSecretPath         = "/api/v1/namespaces/elotl/secrets/elotl"
)

func TestCheckIsCPCluster(t *testing.T) {
	t.Run("succeeds when nova-scheduler is deployed", func(t *testing.T) {
		cs := newFakeAPIServer(t, map[string]http.HandlerFunc{
			"GET " + schedulerDeploymentPath: respondWith(appsv1.Deployment{
				TypeMeta:   metav1.TypeMeta{Kind: "Deployment", APIVersion: "apps/v1"},
				ObjectMeta: metav1.ObjectMeta{Name: novaresources.NovaSchedulerName, Namespace: "elotl"},
			}),
		})

		err := CheckIsCPCluster(context.Background(), &ProcessInput{Namespace: "elotl", ClusterClient: cs})

		assert.NoError(t, err)
	})

	t.Run("returns NotFound otherwise", func(t *testing.T) {
		cs := newFakeAPIServer(t, map[string]http.HandlerFunc{"GET " + schedulerDeploymentPath: notFound})

		err := CheckIsCPCluster(context.Background(), &ProcessInput{Namespace: "elotl", ClusterClient: cs})

		assert.True(t, apierrors.IsNotFound(err), "expected NotFound, got %v", err)
	})
}

func TestDeleteCPClusterRoles(t *testing.T) {
	t.Run("deletes the role and the binding", func(t *testing.T) {
		cs := newFakeAPIServer(t, map[string]http.HandlerFunc{
			"DELETE " + agentInitRolePath:    deleted,
			"DELETE " + agentInitBindingPath: deleted,
		})

		assert.NoError(t, DeleteCPClusterRoles(context.Background(), &ProcessInput{ClusterClient: cs}))
	})

	t.Run("ignores a role and binding that are already gone", func(t *testing.T) {
		cs := newFakeAPIServer(t, map[string]http.HandlerFunc{
			"DELETE " + agentInitRolePath:    notFound,
			"DELETE " + agentInitBindingPath: notFound,
		})

		assert.NoError(t, DeleteCPClusterRoles(context.Background(), &ProcessInput{ClusterClient: cs}))
	})

	t.Run("still deletes the binding when deleting the role fails", func(t *testing.T) {
		var bindingDeleted atomic.Bool
		cs := newFakeAPIServer(t, map[string]http.HandlerFunc{
			"DELETE " + agentInitRolePath: internalError,
			"DELETE " + agentInitBindingPath: func(w http.ResponseWriter, r *http.Request) {
				bindingDeleted.Store(true)
				deleted(w, r)
			},
		})

		err := DeleteCPClusterRoles(context.Background(), &ProcessInput{ClusterClient: cs})

		assert.ErrorContains(t, err, "InternalError")
		assert.True(t, bindingDeleted.Load())
	})

	t.Run("returns both errors when both deletes fail", func(t *testing.T) {
		cs := newFakeAPIServer(t, map[string]http.HandlerFunc{
			"DELETE " + agentInitRolePath:    internalError,
			"DELETE " + agentInitBindingPath: forbidden,
		})

		err := DeleteCPClusterRoles(context.Background(), &ProcessInput{ClusterClient: cs})

		assert.ErrorContains(t, err, "InternalError")
		assert.ErrorContains(t, err, "Forbidden")
	})
}

func TestDeleteSecret(t *testing.T) {
	t.Run("deletes the secret", func(t *testing.T) {
		cs := newFakeAPIServer(t, map[string]http.HandlerFunc{"DELETE " + elotlSecretPath: deleted})

		assert.NoError(t, DeleteSecret(context.Background(), &ProcessInput{Namespace: "elotl", ClusterClient: cs}))
	})

	t.Run("ignores a secret that is already gone", func(t *testing.T) {
		cs := newFakeAPIServer(t, map[string]http.HandlerFunc{"DELETE " + elotlSecretPath: notFound})

		assert.NoError(t, DeleteSecret(context.Background(), &ProcessInput{Namespace: "elotl", ClusterClient: cs}))
	})

	t.Run("returns other errors", func(t *testing.T) {
		cs := newFakeAPIServer(t, map[string]http.HandlerFunc{"DELETE " + elotlSecretPath: internalError})

		err := DeleteSecret(context.Background(), &ProcessInput{Namespace: "elotl", ClusterClient: cs})

		assert.True(t, apierrors.IsInternalError(err), "expected InternalError, got %v", err)
	})
}
