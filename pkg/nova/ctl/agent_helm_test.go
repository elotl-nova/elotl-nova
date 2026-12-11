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
	"errors"
	"testing"

	clusterv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/cluster/v1alpha1"
	"github.com/elotl-nova/elotl-nova/pkg/generated/clientset/versioned/fake"
	"github.com/stretchr/testify/assert"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"
)

func TestDeleteAgentCRDFromCP(t *testing.T) {
	ctx := context.Background()

	t.Run("deletes the Cluster", func(t *testing.T) {
		client := fake.NewSimpleClientset(&clusterv1alpha1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "wlc-1"}})

		assert.NoError(t, DeleteAgentCRDFromCP(ctx, client, "wlc-1"))

		_, err := client.ClusterV1alpha1().Clusters().Get(ctx, "wlc-1", metav1.GetOptions{})
		assert.True(t, apierrors.IsNotFound(err), "Cluster should be gone, got %v", err)
	})

	t.Run("already gone is not an error", func(t *testing.T) {
		assert.NoError(t, DeleteAgentCRDFromCP(ctx, fake.NewSimpleClientset(), "wlc-1"))
	})

	t.Run("delete fails", func(t *testing.T) {
		client := fake.NewSimpleClientset(&clusterv1alpha1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "wlc-1"}})
		apiErr := errors.New("api server unavailable")
		client.PrependReactor("delete", "clusters", func(k8stesting.Action) (bool, runtime.Object, error) {
			return true, nil, apiErr
		})

		assert.ErrorIs(t, DeleteAgentCRDFromCP(ctx, client, "wlc-1"), apiErr)
	})
}
