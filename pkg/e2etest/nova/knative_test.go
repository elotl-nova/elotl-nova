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
	"strings"
	"testing"
	"time"

	policyv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/policy/v1alpha1"
	"github.com/elotl-nova/elotl-nova/pkg/e2etest"
	elotlk8s "github.com/elotl-nova/elotl-nova/pkg/kubernetes"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"

	"github.com/stretchr/testify/require"
	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

func TestKnativeStack(t *testing.T) {
	skipOnCloudProvider(t)
	f := NewKindFixture(t, 1)
	cp := f.ControlPlane()
	agent := f.Agent(1)
	novaRuntimeClient := cp.RuntimeClient()
	ctx, cancel := defaultContext()
	defer cancel()

	knativeNamespace := "knative-serving"
	kourierNamespace := "kourier-system"

	// remove leftover namespaces (Terminating on a reused pool
	// cluster would break the namespace Creates below)
	deleteNamespaceByName(t, novaRuntimeClient, knativeNamespace)
	deleteNamespaceByName(t, novaRuntimeClient, kourierNamespace)
	deleteNamespaceByName(t, agent.Runtime(), knativeNamespace)
	deleteNamespaceByName(t, agent.Runtime(), kourierNamespace)

	// create namespaces
	ns := &v1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: knativeNamespace,
		},
	}
	require.NoError(t, novaRuntimeClient.Create(ctx, ns))
	ns.SetResourceVersion("")
	require.NoError(t, agent.Runtime().Create(ctx, ns))

	ns2 := &v1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: kourierNamespace,
		},
	}
	require.NoError(t, novaRuntimeClient.Create(ctx, ns2))
	ns2.SetResourceVersion("")
	require.NoError(t, agent.Runtime().Create(ctx, ns2))

	// Load schedule policy
	knativePolicy := &policyv1alpha1.SchedulePolicy{}
	elotlk8s.LoadResourceFromYaml(t, "testdata/knative-policy.yaml", knativePolicy)
	// The testdata targets kind-workload-1 from the old fixed
	// three-cluster topology; retarget it to the leased agent.
	knativePolicy.Spec.ClusterSelector.MatchLabels["kubernetes.io/metadata.name"] = agent.ClusterName()
	require.NoError(t, novaRuntimeClient.Create(ctx, knativePolicy))
	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), cleanupTimeout)
		defer cleanCancel()
		_ = novaRuntimeClient.Delete(cleanCtx, knativePolicy)
	})
	waitForPolicyGrouping(ctx, t, novaRuntimeClient, knativePolicy.GetName())

	// TODO: do not use exec.Cmd, find a way to load a manifests with multiple resources
	kubeconfigEnvVar := fmt.Sprintf("KUBECONFIG=%s", f.NovaKubeconfig())

	// cleanup: registered in reverse of execution order so manifests
	// are deleted before the namespaces holding their resources;
	// namespaces are deleted from both the Nova API and the agent
	// cluster, where they were created explicitly
	t.Cleanup(func() {
		deleteNamespaceByName(t, novaRuntimeClient, knativeNamespace)
		deleteNamespaceByName(t, novaRuntimeClient, kourierNamespace)
		deleteNamespaceByName(t, agent.Runtime(), knativeNamespace)
		deleteNamespaceByName(t, agent.Runtime(), kourierNamespace)
	})
	t.Cleanup(func() {
		kubectlDelete(t, "testdata/serving-crds.yaml", kubeconfigEnvVar)
	})
	t.Cleanup(func() {
		kubectlDelete(t, "testdata/serving-core.yaml", kubeconfigEnvVar)
	})
	t.Cleanup(func() {
		kubectlDelete(t, "testdata/kourier.yaml", kubeconfigEnvVar)
	})

	// create knative stack
	kubectlApply(t, "testdata/serving-crds.yaml", kubeconfigEnvVar)

	// serving-core creates one caching.internal.knative.dev/Image.
	// We need to ensure that this API is ready before we apply that kind of object.
	require.NoError(t, e2etest.PollUntilTimeout(ctx, time.Second, 90*time.Second, true, func(ctx context.Context) (done bool, err error) {
		u := &unstructured.Unstructured{}
		u.SetGroupVersionKind(schema.GroupVersionKind{
			Group:   "caching.internal.knative.dev",
			Version: "v1alpha1",
			Kind:    "Image",
		})

		err = novaRuntimeClient.Get(ctx, types.NamespacedName{Name: "non-existing", Namespace: "default"}, u)
		if err != nil {
			if strings.Contains(err.Error(), "no matches for kind") {
				return false, nil
			}
			if apierrors.IsNotFound(err) {
				return true, nil
			}
		}

		return false, nil
	}))
	kubectlApply(t, "testdata/serving-core.yaml", kubeconfigEnvVar)
	kubectlApply(t, "testdata/kourier.yaml", kubeconfigEnvVar)
	t.Logf("waiting for all knative-serving deployment being available")
	require.NoError(t, e2etest.PollUntilTimeout(ctx, 3*time.Second, waitTimeout, true, func(ctx context.Context) (bool, error) {
		// let's verify if all deployments are running at the same time.
		list, err := agent.Cluster().
			AppsV1().
			Deployments(knativeNamespace).
			List(ctx, metav1.ListOptions{LabelSelector: "app.kubernetes.io/name=knative-serving"})
		if err != nil {
			return true, err
		}
		if len(list.Items) == 0 {
			return false, nil
		}

		for _, deploy := range list.Items {
			if deploy.Status.AvailableReplicas != deploy.Status.Replicas {
				return false, err
			}
		}
		t.Logf("all knative deployments (%d) are running", len(list.Items))
		return true, err
	}))

	require.NoError(t, e2etest.PollUntilTimeout(ctx, 3*time.Second, 300*time.Second, true, func(ctx context.Context) (bool, error) {
		// let's verify if all deployments are running at the same time.
		list, err := agent.Cluster().
			AppsV1().
			Deployments(kourierNamespace).
			List(ctx, metav1.ListOptions{LabelSelector: "app.kubernetes.io/name=knative-serving"})
		if err != nil {
			return true, err
		}
		if len(list.Items) == 0 {
			return false, nil
		}

		for _, deploy := range list.Items {
			if deploy.Status.AvailableReplicas != deploy.Status.Replicas {
				return false, err
			}
		}
		t.Logf("all kourier-system deployments (%d) are running", len(list.Items))
		return true, err
	}))
}
