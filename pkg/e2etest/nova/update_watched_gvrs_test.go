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
	"strings"
	"testing"
	"time"

	policyv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/policy/v1alpha1"
	"github.com/elotl-nova/elotl-nova/pkg/e2etest"
	elotlk8s "github.com/elotl-nova/elotl-nova/pkg/kubernetes"
	"github.com/stretchr/testify/require"
	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

type updatingAllWatchedGVRsFixture struct {
	cm            *corev1.ConfigMap
	ns            *corev1.Namespace
	pvc           *corev1.PersistentVolumeClaim
	pod           *corev1.Pod
	secret        *corev1.Secret
	sa            *corev1.ServiceAccount
	svc           *corev1.Service
	ingressClass  *networkingv1.IngressClass
	ingress       *networkingv1.Ingress
	networkPolicy *networkingv1.NetworkPolicy
	cr            *rbacv1.ClusterRole
	crb           *rbacv1.ClusterRoleBinding
	rb            *rbacv1.RoleBinding
	r             *rbacv1.Role
	mwc           *admissionregistrationv1.MutatingWebhookConfiguration
	vwc           *admissionregistrationv1.ValidatingWebhookConfiguration
	job           *batchv1.Job
	cronJob       *batchv1.CronJob
	// hpa           *autoscaling.HorizontalPodAutoscaler
}

func newEmptyFixture() *updatingAllWatchedGVRsFixture {
	return &updatingAllWatchedGVRsFixture{
		cm:            &corev1.ConfigMap{},
		ns:            &corev1.Namespace{},
		pvc:           &corev1.PersistentVolumeClaim{},
		pod:           &corev1.Pod{},
		secret:        &corev1.Secret{},
		sa:            &corev1.ServiceAccount{},
		svc:           &corev1.Service{},
		ingressClass:  &networkingv1.IngressClass{},
		ingress:       &networkingv1.Ingress{},
		networkPolicy: &networkingv1.NetworkPolicy{},
		cr:            &rbacv1.ClusterRole{},
		crb:           &rbacv1.ClusterRoleBinding{},
		rb:            &rbacv1.RoleBinding{},
		r:             &rbacv1.Role{},
		mwc:           &admissionregistrationv1.MutatingWebhookConfiguration{},
		vwc:           &admissionregistrationv1.ValidatingWebhookConfiguration{},
		job:           &batchv1.Job{},
		cronJob:       &batchv1.CronJob{},
		// hpa:           &autoscaling.HorizontalPodAutoscaler{},
	}
}

//nolint:cyclop
func TestUpdatingAllWatchedGVRs(t *testing.T) {
	skipOnCloudProvider(t)
	f := NewKindFixture(t, 1)
	cp := f.ControlPlane()
	agent := f.Agent(1)
	novaClient := cp.RuntimeClient()
	novaCPClient := cp.NovaClient()
	agentRuntime := agent.Runtime()

	ctx := context.Background()
	timeout := 120 * time.Second
	sp := loadRetargetedPolicy(t, "testdata/update-test/policy.yaml", agent.ClusterName(), agent.ClusterName())

	fixture := newEmptyFixture()

	elotlk8s.LoadResourceFromYaml(t, "testdata/update-test/initial/configmap.yaml", fixture.cm)
	elotlk8s.LoadResourceFromYaml(t, "testdata/update-test/initial/namespace.yaml", fixture.ns)
	elotlk8s.LoadResourceFromYaml(t, "testdata/update-test/initial/persistentvolumeclaim.yaml", fixture.pvc)
	elotlk8s.LoadResourceFromYaml(t, "testdata/update-test/initial/pod.yaml", fixture.pod)
	elotlk8s.LoadResourceFromYaml(t, "testdata/update-test/initial/secret.yaml", fixture.secret)
	elotlk8s.LoadResourceFromYaml(t, "testdata/update-test/initial/serviceaccount.yaml", fixture.sa)
	elotlk8s.LoadResourceFromYaml(t, "testdata/update-test/initial/service.yaml", fixture.svc)
	elotlk8s.LoadResourceFromYaml(t, "testdata/update-test/initial/ingressclass.yaml", fixture.ingressClass)
	elotlk8s.LoadResourceFromYaml(t, "testdata/update-test/initial/ingress.yaml", fixture.ingress)
	elotlk8s.LoadResourceFromYaml(t, "testdata/update-test/initial/networkpolicy.yaml", fixture.networkPolicy)
	elotlk8s.LoadResourceFromYaml(t, "testdata/update-test/initial/clusterrole.yaml", fixture.cr)
	elotlk8s.LoadResourceFromYaml(t, "testdata/update-test/initial/clusterrolebinding.yaml", fixture.crb)
	elotlk8s.LoadResourceFromYaml(t, "testdata/update-test/initial/rolebinding.yaml", fixture.rb)
	elotlk8s.LoadResourceFromYaml(t, "testdata/update-test/initial/role.yaml", fixture.r)
	elotlk8s.LoadResourceFromYaml(t, "testdata/update-test/initial/mutatingwebhookconfiguration.yaml", fixture.mwc)
	elotlk8s.LoadResourceFromYaml(t, "testdata/update-test/initial/validatingwebhookconfiguration.yaml", fixture.vwc)
	elotlk8s.LoadResourceFromYaml(t, "testdata/update-test/initial/job.yaml", fixture.job)
	elotlk8s.LoadResourceFromYaml(t, "testdata/update-test/initial/cronjob.yaml", fixture.cronJob)
	// elotlk8s.LoadResourceFromYaml(t, "testdata/update-test/initial/hpa.yaml", fixture.hpa)

	// create policy
	require.NoError(t, novaClient.Create(ctx, sp))
	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), cleanupTimeout)
		defer cleanCancel()
		if err := client.IgnoreNotFound(novaClient.Delete(cleanCtx, sp)); err != nil {
			t.Errorf("cleanup: delete sp: %v", err)
		}
	})

	require.NoError(t, novaClient.Create(ctx, fixture.ns))
	require.NoError(t, novaClient.Create(ctx, fixture.cm))
	require.NoError(t, novaClient.Create(ctx, fixture.pvc))

	require.NoError(t, novaClient.Create(ctx, fixture.secret))
	require.NoError(t, novaClient.Create(ctx, fixture.sa))
	require.NoError(t, novaClient.Create(ctx, fixture.cr))
	require.NoError(t, novaClient.Create(ctx, fixture.crb))
	require.NoError(t, novaClient.Create(ctx, fixture.rb))
	require.NoError(t, novaClient.Create(ctx, fixture.r))

	require.NoError(t, novaClient.Create(ctx, fixture.pod))

	require.NoError(t, novaClient.Create(ctx, fixture.svc))
	require.NoError(t, novaClient.Create(ctx, fixture.ingressClass))
	require.NoError(t, novaClient.Create(ctx, fixture.ingress))
	require.NoError(t, novaClient.Create(ctx, fixture.networkPolicy))
	require.NoError(t, novaClient.Create(ctx, fixture.mwc))
	require.NoError(t, novaClient.Create(ctx, fixture.vwc))

	require.NoError(t, novaClient.Create(ctx, fixture.job))
	require.NoError(t, novaClient.Create(ctx, fixture.cronJob))
	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), cleanupTimeout)
		defer cleanCancel()
		if err := client.IgnoreNotFound(novaClient.Delete(cleanCtx, fixture.cm)); err != nil {
			t.Errorf("cleanup: delete fixture.cm: %v", err)
		}
		if err := client.IgnoreNotFound(novaClient.Delete(cleanCtx, fixture.pvc)); err != nil {
			t.Errorf("cleanup: delete fixture.pvc: %v", err)
		}
		if err := client.IgnoreNotFound(novaClient.Delete(cleanCtx, fixture.secret)); err != nil {
			t.Errorf("cleanup: delete fixture.secret: %v", err)
		}
		if err := client.IgnoreNotFound(novaClient.Delete(cleanCtx, fixture.sa)); err != nil {
			t.Errorf("cleanup: delete fixture.sa: %v", err)
		}
		if err := client.IgnoreNotFound(novaClient.Delete(cleanCtx, fixture.svc)); err != nil {
			t.Errorf("cleanup: delete fixture.svc: %v", err)
		}
		if err := client.IgnoreNotFound(novaClient.Delete(cleanCtx, fixture.ingressClass)); err != nil {
			t.Errorf("cleanup: delete fixture.ingressClass: %v", err)
		}
		if err := client.IgnoreNotFound(novaClient.Delete(cleanCtx, fixture.ingress)); err != nil {
			t.Errorf("cleanup: delete fixture.ingress: %v", err)
		}
		if err := client.IgnoreNotFound(novaClient.Delete(cleanCtx, fixture.networkPolicy)); err != nil {
			t.Errorf("cleanup: delete fixture.networkPolicy: %v", err)
		}
		if err := client.IgnoreNotFound(novaClient.Delete(cleanCtx, fixture.cr)); err != nil {
			t.Errorf("cleanup: delete fixture.cr: %v", err)
		}
		if err := client.IgnoreNotFound(novaClient.Delete(cleanCtx, fixture.crb)); err != nil {
			t.Errorf("cleanup: delete fixture.crb: %v", err)
		}
		if err := client.IgnoreNotFound(novaClient.Delete(cleanCtx, fixture.rb)); err != nil {
			t.Errorf("cleanup: delete fixture.rb: %v", err)
		}
		if err := client.IgnoreNotFound(novaClient.Delete(cleanCtx, fixture.r)); err != nil {
			t.Errorf("cleanup: delete fixture.r: %v", err)
		}
		if err := client.IgnoreNotFound(novaClient.Delete(cleanCtx, fixture.mwc)); err != nil {
			t.Errorf("cleanup: delete fixture.mwc: %v", err)
		}
		if err := client.IgnoreNotFound(novaClient.Delete(cleanCtx, fixture.vwc)); err != nil {
			t.Errorf("cleanup: delete fixture.vwc: %v", err)
		}
		if err := client.IgnoreNotFound(novaClient.Delete(cleanCtx, fixture.pod)); err != nil {
			t.Errorf("cleanup: delete fixture.pod: %v", err)
		}
		if err := client.IgnoreNotFound(novaClient.Delete(cleanCtx, fixture.job)); err != nil {
			t.Errorf("cleanup: delete fixture.job: %v", err)
		}
		if err := client.IgnoreNotFound(novaClient.Delete(cleanCtx, fixture.cronJob)); err != nil {
			t.Errorf("cleanup: delete fixture.cronJob: %v", err)
		}
		if err := client.IgnoreNotFound(novaClient.Delete(cleanCtx, fixture.ns)); err != nil {
			t.Errorf("cleanup: delete fixture.ns: %v", err)
		}
	})
	// require.NoError(t, novaClient.Create(ctx, fixture.hpa))

	// check resources in the workload cluster
	require.NoError(t, e2etest.WaitForPodInPhase(ctx, t, novaCPClient, fixture.pod.GetNamespace(), fixture.pod.GetName(), corev1.PodRunning, timeout))

	require.NoError(t, e2etest.PollUntilTimeout(ctx, time.Second, timeout, true, func(ctx context.Context) (bool, error) {
		if err := agentRuntime.Get(ctx, types.NamespacedName{Name: fixture.cm.GetName(), Namespace: fixture.cm.GetNamespace()}, &corev1.ConfigMap{}); err != nil {
			return false, nil
		}
		return true, nil
	}))
	require.NoError(t, e2etest.PollUntilTimeout(ctx, time.Second, timeout, true, func(ctx context.Context) (bool, error) {
		if err := agentRuntime.Get(ctx, types.NamespacedName{Name: fixture.ns.GetName()}, &corev1.Namespace{}); err != nil {
			return false, nil
		}
		return true, nil
	}))
	require.NoError(t, e2etest.PollUntilTimeout(ctx, time.Second, timeout, true, func(ctx context.Context) (bool, error) {
		if err := agentRuntime.Get(ctx, types.NamespacedName{Name: fixture.pvc.GetName(), Namespace: fixture.pvc.GetNamespace()}, &corev1.PersistentVolumeClaim{}); err != nil {
			return false, nil
		}
		return true, nil
	}))
	require.NoError(t, e2etest.PollUntilTimeout(ctx, time.Second, timeout, true, func(ctx context.Context) (bool, error) {
		if err := agentRuntime.Get(ctx, types.NamespacedName{Name: fixture.secret.GetName(), Namespace: fixture.secret.GetNamespace()}, &corev1.Secret{}); err != nil {
			return false, nil
		}
		return true, nil
	}))
	require.NoError(t, e2etest.PollUntilTimeout(ctx, time.Second, timeout, true, func(ctx context.Context) (bool, error) {
		if err := agentRuntime.Get(ctx, types.NamespacedName{Name: fixture.sa.GetName(), Namespace: fixture.sa.GetNamespace()}, &corev1.ServiceAccount{}); err != nil {
			return false, nil
		}
		return true, nil
	}))
	require.NoError(t, e2etest.PollUntilTimeout(ctx, time.Second, timeout, true, func(ctx context.Context) (bool, error) {
		if err := agentRuntime.Get(ctx, types.NamespacedName{Name: fixture.svc.GetName(), Namespace: fixture.svc.GetNamespace()}, &corev1.Service{}); err != nil {
			return false, nil
		}
		return true, nil
	}))
	require.NoError(t, e2etest.PollUntilTimeout(ctx, time.Second, timeout, true, func(ctx context.Context) (bool, error) {
		if err := agentRuntime.Get(ctx, types.NamespacedName{Name: fixture.ingressClass.GetName()}, &networkingv1.IngressClass{}); err != nil {
			return false, nil
		}
		return true, nil
	}))
	require.NoError(t, e2etest.PollUntilTimeout(ctx, time.Second, timeout, true, func(ctx context.Context) (bool, error) {
		if err := agentRuntime.Get(ctx, types.NamespacedName{Name: fixture.ingress.GetName(), Namespace: fixture.ingress.GetNamespace()}, &networkingv1.Ingress{}); err != nil {
			return false, nil
		}
		return true, nil
	}))
	require.NoError(t, e2etest.PollUntilTimeout(ctx, time.Second, timeout, true, func(ctx context.Context) (bool, error) {
		if err := agentRuntime.Get(ctx, types.NamespacedName{Name: fixture.networkPolicy.GetName(), Namespace: fixture.networkPolicy.GetNamespace()}, &networkingv1.NetworkPolicy{}); err != nil {
			return false, nil
		}
		return true, nil
	}))
	require.NoError(t, e2etest.PollUntilTimeout(ctx, time.Second, timeout, true, func(ctx context.Context) (bool, error) {
		if err := agentRuntime.Get(ctx, types.NamespacedName{Name: fixture.cr.GetName()}, &rbacv1.ClusterRole{}); err != nil {
			return false, nil
		}
		return true, nil
	}))
	require.NoError(t, e2etest.PollUntilTimeout(ctx, time.Second, timeout, true, func(ctx context.Context) (bool, error) {
		if err := agentRuntime.Get(ctx, types.NamespacedName{Name: fixture.crb.GetName()}, &rbacv1.ClusterRoleBinding{}); err != nil {
			return false, nil
		}
		return true, nil
	}))
	require.NoError(t, e2etest.PollUntilTimeout(ctx, time.Second, timeout, true, func(ctx context.Context) (bool, error) {
		if err := agentRuntime.Get(ctx, types.NamespacedName{Name: fixture.r.GetName(), Namespace: fixture.r.GetNamespace()}, &rbacv1.Role{}); err != nil {
			return false, nil
		}
		return true, nil
	}))
	require.NoError(t, e2etest.PollUntilTimeout(ctx, time.Second, timeout, true, func(ctx context.Context) (bool, error) {
		if err := agentRuntime.Get(ctx, types.NamespacedName{Name: fixture.rb.GetName(), Namespace: fixture.rb.GetNamespace()}, &rbacv1.RoleBinding{}); err != nil {
			return false, nil
		}
		return true, nil
	}))
	require.NoError(t, e2etest.PollUntilTimeout(ctx, time.Second, timeout, true, func(ctx context.Context) (bool, error) {
		if err := agentRuntime.Get(ctx, types.NamespacedName{Name: fixture.mwc.GetName()}, &admissionregistrationv1.MutatingWebhookConfiguration{}); err != nil {
			return false, nil
		}
		return true, nil
	}))

	require.NoError(t, e2etest.PollUntilTimeout(ctx, time.Second, timeout, true, func(ctx context.Context) (bool, error) {
		if err := agentRuntime.Get(ctx, types.NamespacedName{Name: fixture.vwc.GetName()}, &admissionregistrationv1.ValidatingWebhookConfiguration{}); err != nil {
			return false, nil
		}
		return true, nil
	}))

	require.NoError(t, e2etest.PollUntilTimeout(ctx, time.Second, timeout, true, func(ctx context.Context) (bool, error) {
		if err := agentRuntime.Get(ctx, types.NamespacedName{Name: fixture.job.GetName(), Namespace: fixture.job.GetNamespace()}, &batchv1.Job{}); err != nil {
			return false, nil
		}
		return true, nil

	}))

	require.NoError(t, e2etest.PollUntilTimeout(ctx, time.Second, timeout, true, func(ctx context.Context) (bool, error) {
		if err := agentRuntime.Get(ctx, types.NamespacedName{Name: fixture.cronJob.GetName(), Namespace: fixture.cronJob.GetNamespace()}, &batchv1.CronJob{}); err != nil {
			return false, nil
		}
		return true, nil
	}))

	// require.NoError(t, e2etest.PollUntilTimeout(ctx, time.Second, timeout, true, func(ctx context.Context) (bool, error) {
	//	if err := agentRuntime.Get(ctx, types.NamespacedName{Name: fixture.hpa.GetName(), Namespace: fixture.hpa.GetNamespace()}, &autoscaling.HorizontalPodAutoscaler{}); err != nil {
	//		return false, nil
	//	}
	//	return true, nil
	// }))

	// load updated versions
	updatedFixture := newEmptyFixture()
	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), cleanupTimeout)
		defer cleanCancel()
		if err := client.IgnoreNotFound(novaClient.Delete(cleanCtx, updatedFixture.cm)); err != nil {
			t.Errorf("cleanup: delete updatedFixture.cm: %v", err)
		}
		if err := client.IgnoreNotFound(novaClient.Delete(cleanCtx, updatedFixture.pod)); err != nil {
			t.Errorf("cleanup: delete updatedFixture.pod: %v", err)
		}
		if err := client.IgnoreNotFound(novaClient.Delete(cleanCtx, updatedFixture.secret)); err != nil {
			t.Errorf("cleanup: delete updatedFixture.secret: %v", err)
		}
		if err := client.IgnoreNotFound(novaClient.Delete(cleanCtx, updatedFixture.sa)); err != nil {
			t.Errorf("cleanup: delete updatedFixture.sa: %v", err)
		}
		if err := client.IgnoreNotFound(novaClient.Delete(cleanCtx, updatedFixture.svc)); err != nil {
			t.Errorf("cleanup: delete updatedFixture.svc: %v", err)
		}
		if err := client.IgnoreNotFound(novaClient.Delete(cleanCtx, updatedFixture.ingressClass)); err != nil {
			t.Errorf("cleanup: delete updatedFixture.ingressClass: %v", err)
		}
		if err := client.IgnoreNotFound(novaClient.Delete(cleanCtx, updatedFixture.ingress)); err != nil {
			t.Errorf("cleanup: delete updatedFixture.ingress: %v", err)
		}
		if err := client.IgnoreNotFound(novaClient.Delete(cleanCtx, updatedFixture.networkPolicy)); err != nil {
			t.Errorf("cleanup: delete updatedFixture.networkPolicy: %v", err)
		}
		if err := client.IgnoreNotFound(novaClient.Delete(cleanCtx, updatedFixture.cr)); err != nil {
			t.Errorf("cleanup: delete updatedFixture.cr: %v", err)
		}
		if err := client.IgnoreNotFound(novaClient.Delete(cleanCtx, updatedFixture.crb)); err != nil {
			t.Errorf("cleanup: delete updatedFixture.crb: %v", err)
		}
		if err := client.IgnoreNotFound(novaClient.Delete(cleanCtx, updatedFixture.rb)); err != nil {
			t.Errorf("cleanup: delete updatedFixture.rb: %v", err)
		}
		if err := client.IgnoreNotFound(novaClient.Delete(cleanCtx, updatedFixture.r)); err != nil {
			t.Errorf("cleanup: delete updatedFixture.r: %v", err)
		}
		if err := client.IgnoreNotFound(novaClient.Delete(cleanCtx, updatedFixture.mwc)); err != nil {
			t.Errorf("cleanup: delete updatedFixture.mwc: %v", err)
		}
		if err := client.IgnoreNotFound(novaClient.Delete(cleanCtx, updatedFixture.vwc)); err != nil {
			t.Errorf("cleanup: delete updatedFixture.vwc: %v", err)
		}
		if err := client.IgnoreNotFound(novaClient.Delete(cleanCtx, updatedFixture.job)); err != nil {
			t.Errorf("cleanup: delete updatedFixture.job: %v", err)
		}
		if err := client.IgnoreNotFound(novaClient.Delete(cleanCtx, updatedFixture.cronJob)); err != nil {
			t.Errorf("cleanup: delete updatedFixture.cronJob: %v", err)
		}
		if err := client.IgnoreNotFound(novaClient.Delete(cleanCtx, updatedFixture.ns)); err != nil {
			t.Errorf("cleanup: delete updatedFixture.ns: %v", err)
		}
	})
	elotlk8s.LoadResourceFromYaml(t, "testdata/update-test/updated/configmap.yaml", updatedFixture.cm)
	elotlk8s.LoadResourceFromYaml(t, "testdata/update-test/updated/namespace.yaml", updatedFixture.ns)
	elotlk8s.LoadResourceFromYaml(t, "testdata/update-test/updated/pod.yaml", updatedFixture.pod)
	elotlk8s.LoadResourceFromYaml(t, "testdata/update-test/updated/secret.yaml", updatedFixture.secret)
	elotlk8s.LoadResourceFromYaml(t, "testdata/update-test/updated/serviceaccount.yaml", updatedFixture.sa)
	elotlk8s.LoadResourceFromYaml(t, "testdata/update-test/updated/service.yaml", updatedFixture.svc)
	elotlk8s.LoadResourceFromYaml(t, "testdata/update-test/updated/ingressclass.yaml", updatedFixture.ingressClass)
	elotlk8s.LoadResourceFromYaml(t, "testdata/update-test/updated/ingress.yaml", updatedFixture.ingress)
	elotlk8s.LoadResourceFromYaml(t, "testdata/update-test/updated/networkpolicy.yaml", updatedFixture.networkPolicy)
	elotlk8s.LoadResourceFromYaml(t, "testdata/update-test/updated/clusterrole.yaml", updatedFixture.cr)
	elotlk8s.LoadResourceFromYaml(t, "testdata/update-test/updated/clusterrolebinding.yaml", updatedFixture.crb)
	elotlk8s.LoadResourceFromYaml(t, "testdata/update-test/updated/rolebinding.yaml", updatedFixture.rb)
	elotlk8s.LoadResourceFromYaml(t, "testdata/update-test/updated/role.yaml", updatedFixture.r)
	elotlk8s.LoadResourceFromYaml(t, "testdata/update-test/updated/mutatingwebhookconfiguration.yaml", updatedFixture.mwc)
	elotlk8s.LoadResourceFromYaml(t, "testdata/update-test/updated/validatingwebhookconfiguration.yaml", updatedFixture.vwc)
	elotlk8s.LoadResourceFromYaml(t, "testdata/update-test/updated/job.yaml", updatedFixture.job)
	elotlk8s.LoadResourceFromYaml(t, "testdata/update-test/updated/cronjob.yaml", updatedFixture.cronJob)
	// elotlk8s.LoadResourceFromYaml(t, "testdata/update-test/updated/hpa.yaml", updatedFixture.hpa)

	require.NoError(t, novaClient.Update(ctx, updatedFixture.cm))
	require.NoError(t, novaClient.Update(ctx, updatedFixture.ns))
	require.NoError(t, novaClient.Update(ctx, updatedFixture.pod))
	require.NoError(t, novaClient.Update(ctx, updatedFixture.secret))
	require.NoError(t, novaClient.Update(ctx, updatedFixture.sa))
	require.NoError(t, novaClient.Update(ctx, updatedFixture.svc))
	require.NoError(t, novaClient.Update(ctx, updatedFixture.ingressClass))
	require.NoError(t, novaClient.Update(ctx, updatedFixture.ingress))
	require.NoError(t, novaClient.Update(ctx, updatedFixture.networkPolicy))
	require.NoError(t, novaClient.Update(ctx, updatedFixture.cr))
	require.NoError(t, novaClient.Update(ctx, updatedFixture.crb))
	require.NoError(t, novaClient.Update(ctx, updatedFixture.rb))
	require.NoError(t, novaClient.Update(ctx, updatedFixture.r))
	// for some weird reason MutatingWebhookConfiguration & ValidatingWebhookConfigration cannot be updated if resourceVersion is not set.
	// we need to fetch the latest MWC to get the latest resourceVersion
	mwcUpdated := &admissionregistrationv1.MutatingWebhookConfiguration{}
	vwcUpdated := &admissionregistrationv1.ValidatingWebhookConfiguration{}
	require.NoError(t, novaClient.Get(ctx, types.NamespacedName{Name: updatedFixture.mwc.GetName()}, mwcUpdated))
	require.NoError(t, novaClient.Get(ctx, types.NamespacedName{Name: updatedFixture.vwc.GetName()}, vwcUpdated))
	updatedFixture.mwc.SetResourceVersion(mwcUpdated.GetResourceVersion())
	updatedFixture.vwc.SetResourceVersion(vwcUpdated.GetResourceVersion())

	require.NoError(t, novaClient.Update(ctx, updatedFixture.mwc))
	require.NoError(t, novaClient.Update(ctx, updatedFixture.vwc))
	//

	// Job needs to have the same template and selector and parts of it are generated on creation so we just copy it
	readJob := &batchv1.Job{}
	require.NoError(t, novaClient.Get(ctx, types.NamespacedName{Name: updatedFixture.job.GetName(), Namespace: updatedFixture.job.GetNamespace()}, readJob))

	updatedFixture.job.Spec.Template = readJob.Spec.Template
	updatedFixture.job.Spec.Selector = readJob.Spec.Selector

	require.NoError(t, novaClient.Update(ctx, updatedFixture.job))
	require.NoError(t, novaClient.Update(ctx, updatedFixture.cronJob))

	// require.NoError(t, novaClient.Update(ctx, updatedFixture.hpa))

	//// check if resources got updated in the workload cluster

	sgList := &policyv1alpha1.ScheduleGroupList{}
	require.NoError(t, novaClient.List(ctx, sgList))
	var groupName string
	for _, group := range sgList.Items {
		if group.Policy.Name == sp.GetName() {
			groupName = group.GetName()
			break
		}
	}
	require.NotEmpty(t, groupName)
	waitForGroupStatus(ctx, t, novaClient, groupName, GroupScheduled)

	require.NoError(t, e2etest.WaitForPodInPhase(ctx, t, novaCPClient, updatedFixture.pod.GetNamespace(), updatedFixture.pod.GetName(), corev1.PodRunning, timeout))

	require.NoError(t, e2etest.PollUntilTimeout(ctx, time.Second, timeout, true, func(ctx context.Context) (bool, error) {
		fix := newEmptyFixture()
		if err := agentRuntime.Get(ctx, types.NamespacedName{Name: updatedFixture.cm.GetName(), Namespace: updatedFixture.cm.GetNamespace()}, fix.cm); err != nil {
			return false, nil
		}
		// checking if resources were updated
		if fix.cm.Data["foo"] != updatedFixture.cm.Data["foo"] {
			return false, nil
		}
		t.Log("configmap data[foo] updated")
		return true, nil
	}))
	require.NoError(t, e2etest.PollUntilTimeout(ctx, time.Second, timeout, true, func(ctx context.Context) (bool, error) {
		// if err := agentRuntime.Get(ctx, types.NamespacedName{Name: updatedFixture.ns.GetName()}, fix.ns); err != nil {
		//	return false, nil
		// }
		fix := newEmptyFixture()
		if err := agentRuntime.Get(ctx, types.NamespacedName{Name: updatedFixture.secret.GetName(), Namespace: updatedFixture.secret.GetNamespace()}, fix.secret); err != nil {
			return false, nil
		}
		if fix.secret.StringData["password"] != updatedFixture.secret.StringData["password"] {
			return false, nil
		}
		t.Log("secret.Data[password] updated")
		return true, nil
	}))
	require.NoError(t, e2etest.PollUntilTimeout(ctx, time.Second, timeout, true, func(ctx context.Context) (bool, error) {
		fix := newEmptyFixture()
		if err := agentRuntime.Get(ctx, types.NamespacedName{Name: updatedFixture.sa.GetName(), Namespace: updatedFixture.sa.GetNamespace()}, fix.sa); err != nil {
			return false, nil
		}
		if len(fix.sa.Secrets) == 0 || fix.sa.Secrets[0].Name != updatedFixture.sa.Secrets[0].Name {
			return false, nil
		}
		t.Log("serviceAccount.Secrets updated")
		return true, nil
	}))
	require.NoError(t, e2etest.PollUntilTimeout(ctx, time.Second, timeout, true, func(ctx context.Context) (bool, error) {
		fix := newEmptyFixture()
		if err := agentRuntime.Get(ctx, types.NamespacedName{Name: updatedFixture.svc.GetName(), Namespace: updatedFixture.svc.GetNamespace()}, fix.svc); err != nil {
			return false, nil
		}
		if len(fix.svc.Spec.Ports) != len(updatedFixture.svc.Spec.Ports) {
			return false, nil
		}
		t.Log("service.Spec.Ports updated")
		return true, nil
	}))
	require.NoError(t, e2etest.PollUntilTimeout(ctx, time.Second, timeout, true, func(ctx context.Context) (bool, error) {
		fix := newEmptyFixture()
		if err := agentRuntime.Get(ctx, types.NamespacedName{Name: updatedFixture.ingressClass.GetName()}, fix.ingressClass); err != nil {
			return false, nil
		}
		if fix.ingressClass.Spec.Parameters.Name != updatedFixture.ingressClass.Spec.Parameters.Name {
			return false, nil
		}
		t.Log("ingressClass.Spec.Controller updated")
		return true, nil
	}))
	require.NoError(t, e2etest.PollUntilTimeout(ctx, time.Second, timeout, true, func(ctx context.Context) (bool, error) {
		fix := newEmptyFixture()
		if err := agentRuntime.Get(ctx, types.NamespacedName{Name: updatedFixture.ingress.GetName(), Namespace: updatedFixture.ingress.GetNamespace()}, fix.ingress); err != nil {
			return false, nil
		}
		if fix.ingress.Spec.Rules[0].Host != updatedFixture.ingress.Spec.Rules[0].Host {
			return false, nil
		}
		t.Log("ingress.Spec.Rules[0].Host updated")
		return true, nil
	}))
	require.NoError(t, e2etest.PollUntilTimeout(ctx, time.Second, timeout, true, func(ctx context.Context) (bool, error) {
		fix := newEmptyFixture()
		if err := agentRuntime.Get(ctx, types.NamespacedName{Name: updatedFixture.networkPolicy.GetName(), Namespace: updatedFixture.networkPolicy.GetNamespace()}, fix.networkPolicy); err != nil {
			return false, nil
		}
		if len(fix.networkPolicy.Spec.PolicyTypes) != len(updatedFixture.networkPolicy.Spec.PolicyTypes) {
			return false, nil
		}
		t.Log("networkPolicy.Spec.PolicyTypes updated")
		return true, nil
	}))
	require.NoError(t, e2etest.PollUntilTimeout(ctx, time.Second, timeout, true, func(ctx context.Context) (bool, error) {
		fix := newEmptyFixture()
		if err := agentRuntime.Get(ctx, types.NamespacedName{Name: updatedFixture.cr.GetName()}, fix.cr); err != nil {
			return false, nil
		}
		if len(fix.cr.Rules) != len(updatedFixture.cr.Rules) {
			return false, nil
		}
		t.Log("ClusterRole.Rules updated")
		return true, nil
	}))
	require.NoError(t, e2etest.PollUntilTimeout(ctx, time.Second, timeout, true, func(ctx context.Context) (bool, error) {
		fix := newEmptyFixture()
		if err := agentRuntime.Get(ctx, types.NamespacedName{Name: updatedFixture.crb.GetName()}, fix.crb); err != nil {
			return false, nil
		}
		if len(fix.crb.Subjects) != len(updatedFixture.crb.Subjects) {
			return false, nil
		}
		t.Log("ClusterRoleBinding.Subjects updated")
		return true, nil
	}))
	require.NoError(t, e2etest.PollUntilTimeout(ctx, time.Second, timeout, true, func(ctx context.Context) (bool, error) {
		fix := newEmptyFixture()
		if err := agentRuntime.Get(ctx, types.NamespacedName{Name: updatedFixture.r.GetName(), Namespace: updatedFixture.r.GetNamespace()}, fix.r); err != nil {
			return false, nil
		}
		if len(fix.r.Rules) != len(updatedFixture.r.Rules) {
			return false, nil
		}
		t.Log("Role.Rules updated")

		return true, nil
	}))
	require.NoError(t, e2etest.PollUntilTimeout(ctx, time.Second, timeout, true, func(ctx context.Context) (bool, error) {
		fix := newEmptyFixture()
		if err := agentRuntime.Get(ctx, types.NamespacedName{Name: updatedFixture.rb.GetName(), Namespace: updatedFixture.rb.GetNamespace()}, fix.rb); err != nil {
			return false, nil
		}
		if len(fix.rb.Subjects) != len(updatedFixture.rb.Subjects) {
			return false, nil
		}
		t.Log("RoleBinding.Subjects updated")
		return true, nil
	}))
	require.NoError(t, e2etest.PollUntilTimeout(ctx, time.Second, timeout, true, func(ctx context.Context) (bool, error) {
		fix := newEmptyFixture()
		if err := agentRuntime.Get(ctx, types.NamespacedName{Name: updatedFixture.mwc.GetName()}, fix.mwc); err != nil {
			return false, nil
		}
		if len(fix.mwc.Webhooks[0].Rules[0].Operations) != len(updatedFixture.mwc.Webhooks[0].Rules[0].Operations) {
			return false, nil
		}
		t.Log("MutatingWebhookConfiguration.Webhooks.Rules.Operations updated")
		return true, nil
	}))
	require.NoError(t, e2etest.PollUntilTimeout(ctx, time.Second, timeout, true, func(ctx context.Context) (bool, error) {
		fix := newEmptyFixture()
		if err := agentRuntime.Get(ctx, types.NamespacedName{Name: updatedFixture.vwc.GetName()}, fix.vwc); err != nil {
			return false, nil
		}
		if len(fix.vwc.Webhooks[0].Rules[0].Operations) != len(updatedFixture.vwc.Webhooks[0].Rules[0].Operations) {
			return false, nil
		}
		t.Log("ValidatingWebhookConfiguration.Webhooks.Rules.Operations updated")

		return true, nil
	}))
	require.NoError(t, e2etest.PollUntilTimeout(ctx, time.Second, timeout, true, func(ctx context.Context) (bool, error) {
		fix := newEmptyFixture()
		if err := agentRuntime.Get(ctx, types.NamespacedName{Name: updatedFixture.job.GetName(), Namespace: updatedFixture.job.GetNamespace()}, fix.job); err != nil {
			return false, nil
		}
		if labelValue, exists := fix.job.Labels["test"]; !exists || labelValue != "updated" {
			return false, nil
		}
		t.Log("Job.Spec.Labels['test'] updated")

		if *fix.job.Spec.Parallelism != int32(1) {
			return false, nil
		}
		t.Log("Job.Spec.Parallelism not updated - not supported")
		return true, nil
	}))
	require.NoError(t, e2etest.PollUntilTimeout(ctx, time.Second, timeout, true, func(ctx context.Context) (bool, error) {
		fix := newEmptyFixture()
		if err := agentRuntime.Get(ctx, types.NamespacedName{Name: updatedFixture.cronJob.GetName(), Namespace: updatedFixture.cronJob.GetNamespace()}, fix.cronJob); err != nil {
			return false, nil
		}
		if !strings.Contains(strings.Join(fix.cronJob.Spec.JobTemplate.Spec.Template.Spec.Containers[0].Command, " "), "again") {
			return false, nil
		}
		t.Log("CronJob.Spec.Template.Spec.Containers[0].Command updated")
		return true, nil
	}))
	// require.NoError(t, e2etest.PollUntilTimeout(ctx, time.Second, timeout, true, func(ctx context.Context) (bool, error) {
	//	fix := newEmptyFixture()
	//	if err := agentRuntime.Get(ctx, types.NamespacedName{Name: updatedFixture.hpa.GetName(), Namespace: updatedFixture.hpa.GetNamespace()}, fix.hpa); err != nil {
	//		return false, nil
	//	}
	//	if fix.hpa.Spec.MaxReplicas != updatedFixture.hpa.Spec.MaxReplicas {
	//		return false, nil
	//	}
	//	t.Log("HorizontalPodAutoscaler.Spec.MaxReplicas updated!")
	//	return true, nil
	// }))

}
