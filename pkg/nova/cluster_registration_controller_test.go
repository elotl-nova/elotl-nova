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

	clusterv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/cluster/v1alpha1"
	policyv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/policy/v1alpha1"
	"github.com/stretchr/testify/assert"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	runtimefake "sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

// fakeClusterLister implements clusterlisterv1alpha1.ClusterLister for testing.
// It delegates to a client.Client so the lister stays in sync with the fake client.
type fakeClusterLister struct {
	client client.Client
}

func newFakeClusterLister(c client.Client) *fakeClusterLister {
	return &fakeClusterLister{client: c}
}

func (f *fakeClusterLister) List(selector labels.Selector) ([]*clusterv1alpha1.Cluster, error) {
	list := &clusterv1alpha1.ClusterList{}
	err := f.client.List(context.Background(), list)
	if err != nil {
		return nil, err
	}
	var res []*clusterv1alpha1.Cluster
	for i := range list.Items {
		if selector.Matches(labels.Set(list.Items[i].Labels)) {
			res = append(res, &list.Items[i])
		}
	}
	return res, nil
}

func (f *fakeClusterLister) Get(name string) (*clusterv1alpha1.Cluster, error) {
	cluster := &clusterv1alpha1.Cluster{}
	err := f.client.Get(context.Background(), types.NamespacedName{Name: name}, cluster)
	if err != nil {
		if apierrors.IsNotFound(err) {
			return nil, apierrors.NewNotFound(clusterv1alpha1.Resource("cluster"), name)
		}
		return nil, err
	}
	return cluster.DeepCopy(), nil
}

func newClusterRegistrationTestScheme() *runtime.Scheme {
	s := runtime.NewScheme()
	_ = corev1.AddToScheme(s)
	_ = rbacv1.AddToScheme(s)
	_ = clusterv1alpha1.Install(s)
	_ = policyv1alpha1.Install(s)
	return s
}

func newTestClusterRegistrationController(objs ...client.Object) (*ClusterRegistrationController, client.Client) {
	s := newClusterRegistrationTestScheme()
	fakeClient := runtimefake.NewClientBuilder().
		WithScheme(s).
		WithObjects(objs...).
		Build()
	return &ClusterRegistrationController{
		Client:        fakeClient,
		EventRecorder: &eventRecorderMock{},
		ClusterLister: newFakeClusterLister(fakeClient),
	}, fakeClient
}

func newTestCluster(name, agentNamespace string) *clusterv1alpha1.Cluster {
	return &clusterv1alpha1.Cluster{
		ObjectMeta: metav1.ObjectMeta{
			Name: name,
			Annotations: map[string]string{
				novaAgentNamespaceAnnotation: agentNamespace,
			},
		},
	}
}

func TestReconcile_ClusterNotFound(t *testing.T) {
	ctrl, _ := newTestClusterRegistrationController()
	result, err := ctrl.Reconcile(context.TODO(), reconcile.Request{
		NamespacedName: types.NamespacedName{Name: "nonexistent"},
	})
	assert.NoError(t, err)
	assert.Equal(t, reconcile.Result{}, result)
}

func TestReconcile_NewCluster_AddsFinalizerAndRegisters(t *testing.T) {
	cluster := newTestCluster("test-cluster", "elotl")
	ctrl, fakeClient := newTestClusterRegistrationController(cluster)

	result, err := ctrl.Reconcile(context.TODO(), reconcile.Request{
		NamespacedName: types.NamespacedName{Name: "test-cluster"},
	})
	assert.NoError(t, err)
	assert.Equal(t, reconcile.Result{}, result)

	// Verify finalizer was added
	updatedCluster := &clusterv1alpha1.Cluster{}
	assert.NoError(t, fakeClient.Get(context.TODO(), types.NamespacedName{Name: "test-cluster"}, updatedCluster))
	assert.True(t, controllerutil.ContainsFinalizer(updatedCluster, clusterRegistrationFinalizer))

	// Verify service account was created
	sa := &corev1.ServiceAccount{}
	assert.NoError(t, fakeClient.Get(context.TODO(), types.NamespacedName{
		Name:      AgentServiceAccountInCPName("test-cluster"),
		Namespace: "elotl",
	}, sa))

	// Verify cluster role binding was created
	crb := &rbacv1.ClusterRoleBinding{}
	crbMeta := getClusterRoleBindingMetadata("test-cluster")
	assert.NoError(t, fakeClient.Get(context.TODO(), types.NamespacedName{Name: crbMeta.Name}, crb))

	// Verify service account token secret was created
	secret := &corev1.Secret{}
	assert.NoError(t, fakeClient.Get(context.TODO(), types.NamespacedName{
		Name:      AgentKubeConfigSecretName("test-cluster"),
		Namespace: "elotl",
	}, secret))
	assert.Equal(t, corev1.SecretType("kubernetes.io/service-account-token"), secret.Type)
}

func TestReconcile_ExistingClusterWithFinalizer(t *testing.T) {
	cluster := newTestCluster("test-cluster", "elotl")
	controllerutil.AddFinalizer(cluster, clusterRegistrationFinalizer)
	ctrl, fakeClient := newTestClusterRegistrationController(cluster)

	result, err := ctrl.Reconcile(context.TODO(), reconcile.Request{
		NamespacedName: types.NamespacedName{Name: "test-cluster"},
	})
	assert.NoError(t, err)
	assert.Equal(t, reconcile.Result{}, result)

	// Verify resources were still created (idempotent registration)
	sa := &corev1.ServiceAccount{}
	assert.NoError(t, fakeClient.Get(context.TODO(), types.NamespacedName{
		Name:      AgentServiceAccountInCPName("test-cluster"),
		Namespace: "elotl",
	}, sa))

	crb := &rbacv1.ClusterRoleBinding{}
	crbMeta := getClusterRoleBindingMetadata("test-cluster")
	assert.NoError(t, fakeClient.Get(context.TODO(), types.NamespacedName{Name: crbMeta.Name}, crb))
}

func TestEnsureRegistration_CreatesAllResources(t *testing.T) {
	cluster := newTestCluster("test-cluster", "elotl")
	ctrl, fakeClient := newTestClusterRegistrationController(cluster)

	err := ctrl.ensureRegistration(context.TODO(), cluster)
	assert.NoError(t, err)

	// Verify service account
	sa := &corev1.ServiceAccount{}
	assert.NoError(t, fakeClient.Get(context.TODO(), types.NamespacedName{
		Name:      AgentServiceAccountInCPName("test-cluster"),
		Namespace: "elotl",
	}, sa))

	// Verify cluster role binding
	crb := &rbacv1.ClusterRoleBinding{}
	crbMeta := getClusterRoleBindingMetadata("test-cluster")
	assert.NoError(t, fakeClient.Get(context.TODO(), types.NamespacedName{Name: crbMeta.Name}, crb))
	assert.Equal(t, AgentClusterRoleNameInControlPlane, crb.RoleRef.Name)
	assert.Equal(t, "ServiceAccount", crb.Subjects[0].Kind)
	assert.Equal(t, AgentServiceAccountInCPName("test-cluster"), crb.Subjects[0].Name)
	assert.Equal(t, "elotl", crb.Subjects[0].Namespace)

	// Verify service account token secret
	secret := &corev1.Secret{}
	assert.NoError(t, fakeClient.Get(context.TODO(), types.NamespacedName{
		Name:      AgentKubeConfigSecretName("test-cluster"),
		Namespace: "elotl",
	}, secret))
	assert.Equal(t, corev1.SecretType("kubernetes.io/service-account-token"), secret.Type)
	assert.Equal(t, AgentServiceAccountInCPName("test-cluster"), secret.Annotations["kubernetes.io/service-account.name"])

	// Verify cluster namespace
	ns := &corev1.Namespace{}
	assert.NoError(t, fakeClient.Get(context.TODO(), types.NamespacedName{
		Name: clusterNamespace("test-cluster"),
	}, ns))
}

func TestEnsureRegistration_IdempotentWhenResourcesExist(t *testing.T) {
	cluster := newTestCluster("test-cluster", "elotl")
	ctrl, _ := newTestClusterRegistrationController(cluster)

	// First call creates all resources
	err := ctrl.ensureRegistration(context.TODO(), cluster)
	assert.NoError(t, err)

	// Second call should succeed (AlreadyExists is handled gracefully)
	err = ctrl.ensureRegistration(context.TODO(), cluster)
	assert.NoError(t, err)
}

func TestEnsureRegistration_EmitsSuccessEvent(t *testing.T) {
	cluster := newTestCluster("test-cluster", "elotl")
	recorder := &eventRecorderMock{}
	s := newClusterRegistrationTestScheme()
	fakeClient := runtimefake.NewClientBuilder().
		WithScheme(s).
		WithObjects(cluster).
		Build()
	ctrl := &ClusterRegistrationController{
		Client:        fakeClient,
		EventRecorder: recorder,
	}

	err := ctrl.ensureRegistration(context.TODO(), cluster)
	assert.NoError(t, err)
	assert.Len(t, recorder.events, 1)
	assert.Equal(t, corev1.EventTypeNormal, recorder.events[0].eventtype)
	assert.Equal(t, EventReasonClusterRegistrationSuccessful, recorder.events[0].reason)
}

func TestHandleDeletion_RemovesResourcesAndFinalizer(t *testing.T) {
	clusterName := "test-cluster"
	agentNs := "elotl"

	cluster := newTestCluster(clusterName, agentNs)
	controllerutil.AddFinalizer(cluster, clusterRegistrationFinalizer)

	// Pre-create resources that handleDeletion will clean up
	sa := &corev1.ServiceAccount{
		ObjectMeta: getServiceAccountMetadata(clusterName, agentNs),
	}
	crb := &rbacv1.ClusterRoleBinding{
		ObjectMeta: getClusterRoleBindingMetadata(clusterName),
		RoleRef: rbacv1.RoleRef{
			Kind:     "ClusterRole",
			Name:     AgentClusterRoleNameInControlPlane,
			APIGroup: "rbac.authorization.k8s.io",
		},
	}
	ns := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: clusterNamespace(clusterName),
		},
	}

	ctrl, fakeClient := newTestClusterRegistrationController(cluster, sa, crb, ns)

	// Get the cluster with proper ResourceVersion for Update
	storedCluster := &clusterv1alpha1.Cluster{}
	assert.NoError(t, fakeClient.Get(context.TODO(), types.NamespacedName{Name: clusterName}, storedCluster))

	result, err := ctrl.handleDeletion(context.TODO(), storedCluster)
	assert.NoError(t, err)
	assert.Equal(t, reconcile.Result{}, result)

	// Verify service account was deleted
	assert.True(t, apierrors.IsNotFound(
		fakeClient.Get(context.TODO(), types.NamespacedName{
			Name:      AgentServiceAccountInCPName(clusterName),
			Namespace: agentNs,
		}, &corev1.ServiceAccount{}),
	))

	// Verify cluster role binding was deleted
	crbMeta := getClusterRoleBindingMetadata(clusterName)
	assert.True(t, apierrors.IsNotFound(
		fakeClient.Get(context.TODO(), types.NamespacedName{Name: crbMeta.Name}, &rbacv1.ClusterRoleBinding{}),
	))

	// Verify namespace was deleted
	assert.True(t, apierrors.IsNotFound(
		fakeClient.Get(context.TODO(), types.NamespacedName{Name: clusterNamespace(clusterName)}, &corev1.Namespace{}),
	))

	// Verify finalizer was removed
	updatedCluster := &clusterv1alpha1.Cluster{}
	assert.NoError(t, fakeClient.Get(context.TODO(), types.NamespacedName{Name: clusterName}, updatedCluster))
	assert.False(t, controllerutil.ContainsFinalizer(updatedCluster, clusterRegistrationFinalizer))
}

func TestHandleDeletion_NoFinalizer(t *testing.T) {
	cluster := newTestCluster("test-cluster", "elotl")
	ctrl, _ := newTestClusterRegistrationController(cluster)

	result, err := ctrl.handleDeletion(context.TODO(), cluster)
	assert.NoError(t, err)
	assert.Equal(t, reconcile.Result{}, result)
}

func TestHandleDeletion_PartialFailure_ReturnsError(t *testing.T) {
	clusterName := "test-cluster"
	agentNs := "elotl"

	cluster := newTestCluster(clusterName, agentNs)
	controllerutil.AddFinalizer(cluster, clusterRegistrationFinalizer)

	// Only pre-create namespace but NOT the SA or CRB — deletions of SA/CRB will fail
	ns := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: clusterNamespace(clusterName),
		},
	}

	ctrl, fakeClient := newTestClusterRegistrationController(cluster, ns)

	storedCluster := &clusterv1alpha1.Cluster{}
	assert.NoError(t, fakeClient.Get(context.TODO(), types.NamespacedName{Name: clusterName}, storedCluster))

	_, err := ctrl.handleDeletion(context.TODO(), storedCluster)
	assert.Error(t, err)

	// Verify finalizer is NOT removed when deletion fails
	updatedCluster := &clusterv1alpha1.Cluster{}
	assert.NoError(t, fakeClient.Get(context.TODO(), types.NamespacedName{Name: clusterName}, updatedCluster))
	assert.True(t, controllerutil.ContainsFinalizer(updatedCluster, clusterRegistrationFinalizer))
}

func TestReconcile_DeletingCluster_RouteToHandleDeletion(t *testing.T) {
	clusterName := "test-cluster"
	agentNs := "elotl"

	cluster := newTestCluster(clusterName, agentNs)
	controllerutil.AddFinalizer(cluster, clusterRegistrationFinalizer)

	sa := &corev1.ServiceAccount{
		ObjectMeta: getServiceAccountMetadata(clusterName, agentNs),
	}
	crb := &rbacv1.ClusterRoleBinding{
		ObjectMeta: getClusterRoleBindingMetadata(clusterName),
		RoleRef: rbacv1.RoleRef{
			Kind:     "ClusterRole",
			Name:     AgentClusterRoleNameInControlPlane,
			APIGroup: "rbac.authorization.k8s.io",
		},
	}
	ns := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: clusterNamespace(clusterName),
		},
	}

	ctrl, fakeClient := newTestClusterRegistrationController(cluster, sa, crb, ns)

	// Delete the cluster — fake client sets DeletionTimestamp when a finalizer is present
	assert.NoError(t, fakeClient.Delete(context.TODO(), cluster))

	// Reconcile should route to handleDeletion, clean up resources, and remove the finalizer
	result, err := ctrl.Reconcile(context.TODO(), reconcile.Request{
		NamespacedName: types.NamespacedName{Name: clusterName},
	})
	assert.NoError(t, err)
	assert.Equal(t, reconcile.Result{}, result)

	// Verify RBAC resources were cleaned up
	assert.True(t, apierrors.IsNotFound(
		fakeClient.Get(context.TODO(), types.NamespacedName{
			Name:      AgentServiceAccountInCPName(clusterName),
			Namespace: agentNs,
		}, &corev1.ServiceAccount{}),
	))

	// After finalizer removal on a deleted object, the fake client fully removes it
	err = fakeClient.Get(context.TODO(), types.NamespacedName{Name: clusterName}, &clusterv1alpha1.Cluster{})
	assert.True(t, apierrors.IsNotFound(err))
}

func TestReconcile_EnsureRegistrationFailure_ReturnsError(t *testing.T) {
	// Create a cluster with an empty agent namespace annotation.
	// ensureRegistration will attempt to create a ServiceAccount with empty namespace,
	// which succeeds on the fake client. Instead, we verify error propagation by
	// calling ensureRegistration directly with a cluster whose annotation yields
	// an empty namespace, so applyClusterNamespace's retry loop returns an error
	// with an intercepted client.
	cluster := newTestCluster("test-cluster", "elotl")
	controllerutil.AddFinalizer(cluster, clusterRegistrationFinalizer)

	s := newClusterRegistrationTestScheme()
	errClient := &interceptingClient{
		Client:    runtimefake.NewClientBuilder().WithScheme(s).WithObjects(cluster).Build(),
		createErr: assert.AnError,
	}
	recorder := &eventRecorderMock{}
	ctrl := &ClusterRegistrationController{
		Client:        errClient,
		EventRecorder: recorder,
		ClusterLister: newFakeClusterLister(errClient),
	}

	_, err := ctrl.Reconcile(context.TODO(), reconcile.Request{
		NamespacedName: types.NamespacedName{Name: "test-cluster"},
	})
	// Reconcile should return an error so controller-runtime auto-requeues
	assert.Error(t, err)
	// Verify failure event was emitted
	assert.True(t, len(recorder.events) > 0)
	assert.Equal(t, corev1.EventTypeWarning, recorder.events[0].eventtype)
	assert.Equal(t, EventReasonClusterRegistrationFailed, recorder.events[0].reason)
}

// interceptingClient wraps a real client and injects errors on Create calls.
type interceptingClient struct {
	client.Client
	createErr error
}

func (c *interceptingClient) Create(ctx context.Context, obj client.Object, opts ...client.CreateOption) error {
	if c.createErr != nil {
		return c.createErr
	}
	return c.Client.Create(ctx, obj, opts...)
}

func TestDebouncedMarkSchedulePolicies(t *testing.T) {
	t.Parallel()

	policy := &policyv1alpha1.SchedulePolicy{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test-policy",
		},
	}
	ctrl, fakeClient := newTestClusterRegistrationController(policy)

	// Call debounced multiple times rapidly
	ctrl.debouncedMarkSchedulePolicies(context.TODO())
	ctrl.debouncedMarkSchedulePolicies(context.TODO())
	ctrl.debouncedMarkSchedulePolicies(context.TODO())

	// Immediately: no annotation yet (timer hasn't fired)
	freshPolicy := &policyv1alpha1.SchedulePolicy{}
	assert.NoError(t, fakeClient.Get(context.TODO(), types.NamespacedName{Name: "test-policy"}, freshPolicy))
	assert.Empty(t, freshPolicy.GetAnnotations()[novaClusterMembershipChanged])

	// Wait for debounce to fire using assert.Eventually for resilience
	assert.Eventually(t, func() bool {
		p := &policyv1alpha1.SchedulePolicy{}
		_ = fakeClient.Get(context.TODO(), types.NamespacedName{Name: "test-policy"}, p)
		return p.GetAnnotations()[novaClusterMembershipChanged] != ""
	}, 5*time.Second, 100*time.Millisecond)
}

func TestDebouncedMarkSchedulePolicies_MultiplePolicies(t *testing.T) {
	t.Parallel()

	policy1 := &policyv1alpha1.SchedulePolicy{
		ObjectMeta: metav1.ObjectMeta{
			Name: "policy-1",
		},
	}
	policy2 := &policyv1alpha1.SchedulePolicy{
		ObjectMeta: metav1.ObjectMeta{
			Name: "policy-2",
		},
	}
	ctrl, fakeClient := newTestClusterRegistrationController(policy1, policy2)

	ctrl.debouncedMarkSchedulePolicies(context.TODO())

	// Wait for debounce to fire using assert.Eventually for resilience
	assert.Eventually(t, func() bool {
		p1 := &policyv1alpha1.SchedulePolicy{}
		p2 := &policyv1alpha1.SchedulePolicy{}
		_ = fakeClient.Get(context.TODO(), types.NamespacedName{Name: "policy-1"}, p1)
		_ = fakeClient.Get(context.TODO(), types.NamespacedName{Name: "policy-2"}, p2)
		return p1.GetAnnotations()[novaClusterMembershipChanged] != "" &&
			p2.GetAnnotations()[novaClusterMembershipChanged] != ""
	}, 5*time.Second, 100*time.Millisecond)
}

func TestRegistrationError(t *testing.T) {
	re := &RegistrationError{prefix: "test prefix"}
	assert.Equal(t, "test prefix failed with: ", re.Error())

	re.AddErr(assert.AnError)
	assert.Contains(t, re.Error(), "test prefix failed with:")
	assert.Contains(t, re.Error(), assert.AnError.Error())
}
