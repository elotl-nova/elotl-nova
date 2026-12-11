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
	"maps"
	"sync"
	"time"

	clusterv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/cluster/v1alpha1"
	policyv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/policy/v1alpha1"
	clusterlisterv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/generated/listers/cluster/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/events"
	"k8s.io/klog/v2"
	controllerruntime "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

const (
	novaClusterMembershipChanged = "nova.elotl.co/cluster.membershipchanged"
	clusterRegistrationFinalizer = "nova.elotl.co/cluster-registration"
	policyDebounceInterval       = 2 * time.Second
)

// ClusterRegistrationController
// (Paweł): We should consider running this controller as a separate deployment for Nova Control Plane.
// It would unlock some usages, such us enabling this controller for a period of registering all
// workload cluster and then disabling it. This way user disables connecting new workload clusters
// which may be desired in some environments.
type ClusterRegistrationController struct {
	Client        client.Client
	EventRecorder events.EventRecorder
	ClusterLister clusterlisterv1alpha1.ClusterLister

	policyDebounceMu    sync.Mutex
	policyDebounceTimer *time.Timer
}

type RegistrationError struct {
	errs   []error
	prefix string
}

func (re *RegistrationError) AddErr(err error) {
	re.errs = append(re.errs, err)
}

func (re *RegistrationError) Error() string {
	errorsSummary := ""
	for _, err := range re.errs {
		errorsSummary += err.Error() + ";"
	}
	return fmt.Sprintf("%s failed with: %s", re.prefix, errorsSummary)
}

func (c *ClusterRegistrationController) Reconcile(ctx context.Context, req reconcile.Request) (reconcile.Result, error) {
	cachedCluster, err := c.ClusterLister.Get(req.Name)
	if apierrors.IsNotFound(err) {
		return reconcile.Result{}, nil
	}
	if err != nil {
		return reconcile.Result{}, err
	}

	cluster := cachedCluster.DeepCopy()
	if !cluster.DeletionTimestamp.IsZero() {
		return c.handleDeletion(ctx, cluster)
	}

	if !controllerutil.ContainsFinalizer(cluster, clusterRegistrationFinalizer) {
		patch := client.MergeFrom(cluster.DeepCopy())
		controllerutil.AddFinalizer(cluster, clusterRegistrationFinalizer)
		if err := c.Client.Patch(ctx, cluster, patch); err != nil {
			return reconcile.Result{}, err
		}
	}

	if err := c.ensureRegistration(ctx, cluster); err != nil {
		return reconcile.Result{}, err
	}

	c.debouncedMarkSchedulePolicies(ctx)
	return reconcile.Result{}, nil
}

func (c *ClusterRegistrationController) ensureRegistration(ctx context.Context, cluster *clusterv1alpha1.Cluster) error {
	clusterName := cluster.GetName()
	namespace := GetClusterAgentNamespace(cluster)
	errs := &RegistrationError{
		prefix: "workload cluster registration",
	}
	if err := createServiceAccount(ctx, c.Client, clusterName, namespace); err != nil {
		errs.AddErr(err)
	}
	if err := createClusterRoleBinding(ctx, c.Client, clusterName, namespace); err != nil {
		errs.AddErr(err)
	}
	if err := createServiceAccountTokenSecret(ctx, c.Client, clusterName, namespace); err != nil {
		errs.AddErr(err)
	}
	if err := applyClusterNamespace(ctx, c.Client, clusterName); err != nil {
		errs.AddErr(err)
	}

	if len(errs.errs) == 0 {
		c.EventRecorder.Eventf(
			cluster, nil,
			corev1.EventTypeNormal,
			EventReasonClusterRegistrationSuccessful,
			"cluster-registration",
			"cluster registered",
		)
		klog.Infof("cluster %s registered", clusterName)
		return nil
	}

	klog.Error(errs.Error())
	c.EventRecorder.Eventf(
		cluster,
		nil,
		corev1.EventTypeWarning,
		EventReasonClusterRegistrationFailed,
		"cluster-registration",
		errs.Error(),
	)
	return errs
}

func (c *ClusterRegistrationController) handleDeletion(ctx context.Context, cluster *clusterv1alpha1.Cluster) (reconcile.Result, error) {
	if !controllerutil.ContainsFinalizer(cluster, clusterRegistrationFinalizer) {
		return reconcile.Result{}, nil
	}

	clusterName := cluster.GetName()
	namespace := GetClusterAgentNamespace(cluster)
	errs := &RegistrationError{
		prefix: "workload cluster removal",
	}
	if err := deleteServiceAccount(ctx, c.Client, clusterName, namespace); err != nil {
		errs.AddErr(err)
	}
	if err := deleteClusterRoleBinding(ctx, c.Client, clusterName); err != nil {
		errs.AddErr(err)
	}
	if err := deleteClusterNamespace(ctx, c.Client, clusterName); err != nil {
		errs.AddErr(err)
	}
	if len(errs.errs) > 0 {
		klog.Error(errs.Error())
		return reconcile.Result{}, errs
	}
	klog.Infof("cluster %s removal successful", clusterName)

	patch := client.MergeFrom(cluster.DeepCopy())
	controllerutil.RemoveFinalizer(cluster, clusterRegistrationFinalizer)
	if err := c.Client.Patch(ctx, cluster, patch); err != nil {
		return reconcile.Result{}, err
	}

	c.debouncedMarkSchedulePolicies(ctx)
	return reconcile.Result{}, nil
}

func (c *ClusterRegistrationController) debouncedMarkSchedulePolicies(ctx context.Context) {
	c.policyDebounceMu.Lock()
	defer c.policyDebounceMu.Unlock()
	if c.policyDebounceTimer != nil {
		c.policyDebounceTimer.Stop()
	}
	c.policyDebounceTimer = time.AfterFunc(policyDebounceInterval, func() {
		c.markSchedulePolicies(ctx)
	})
}

func (c *ClusterRegistrationController) WithControllerManager(mgr controllerruntime.Manager) error {
	return controllerruntime.NewControllerManagedBy(mgr).
		For(&clusterv1alpha1.Cluster{}).
		WithEventFilter(predicate.Funcs{
			CreateFunc: func(e event.CreateEvent) bool {
				return true
			},
			UpdateFunc: func(e event.UpdateEvent) bool {
				if e.ObjectNew.GetDeletionTimestamp() != nil {
					return true
				}
				return !maps.Equal(e.ObjectOld.GetLabels(), e.ObjectNew.GetLabels())
			},
			DeleteFunc: func(e event.DeleteEvent) bool {
				return true
			},
		}).
		Complete(c)
}

// markSchedulePolicies is called on cluster membership change or labels changed;
// updates annotation on all schedule policies to trigger re-evaluation.
func (c *ClusterRegistrationController) markSchedulePolicies(ctx context.Context) {
	policyList := &policyv1alpha1.SchedulePolicyList{}
	policyErr := c.Client.List(ctx, policyList)
	if policyErr != nil {
		klog.Infof("Ignoring error getting schedule policy list in cluster registration controller: %v", policyErr)
		return
	}
	if len(policyList.Items) == 0 {
		return
	}
	klog.Infof("Cluster membership changed or labels changed: updating schedule policies to trigger re-evaluation")
	for _, policy := range policyList.Items {
		klog.Infof("policy: %v", policy)
		newPolicy := policy.DeepCopy()
		annotations := newPolicy.GetAnnotations()
		if annotations == nil {
			annotations = make(map[string]string, 1)
		}
		annotations[novaClusterMembershipChanged] = time.Now().Format(time.RFC3339)
		newPolicy.SetAnnotations(annotations)
		policyErr = c.Client.Update(ctx, newPolicy)
		if policyErr != nil {
			klog.Infof("Ignoring error updating schedule policy in cluster registration controller: %v", policyErr)
		}
	}
}

func getServiceAccountMetadata(clusterName, namespace string) metav1.ObjectMeta {
	name := AgentServiceAccountInCPName(clusterName)
	return metav1.ObjectMeta{
		Name:      name,
		Namespace: namespace,
	}
}

func createServiceAccount(ctx context.Context, c client.Client, clusterName, namespace string) error {
	sa := &corev1.ServiceAccount{
		ObjectMeta: getServiceAccountMetadata(clusterName, namespace),
	}
	err := c.Create(ctx, sa)
	if apierrors.IsAlreadyExists(err) {
		klog.Infof("service account %s/%s already exists", sa.GetNamespace(), sa.GetName())
		return nil
	}
	if err != nil {
		return fmt.Errorf("service account creation for cluster %s failed: %w", clusterName, err)
	}
	return nil
}

func deleteServiceAccount(ctx context.Context, c client.Client, clusterName, namespace string) error {
	sa := &corev1.ServiceAccount{
		ObjectMeta: getServiceAccountMetadata(clusterName, namespace),
	}
	err := c.Delete(ctx, sa)
	if err != nil {
		return fmt.Errorf("service account deletion for cluster %s failed: %w", clusterName, err)
	}
	return nil
}

func getClusterRoleBindingMetadata(clusterName string) metav1.ObjectMeta {
	clusterRoleHardcodedName := AgentClusterRoleNameInControlPlane
	saName := AgentServiceAccountInCPName(clusterName)
	return metav1.ObjectMeta{
		Name: fmt.Sprintf("%s:%s", clusterRoleHardcodedName, saName),
	}
}

const AgentClusterRoleNameInControlPlane = "nova:agent-role"

func createClusterRoleBinding(ctx context.Context, c client.Client, clusterName, namespace string) error {
	clusterRoleHardcodedName := AgentClusterRoleNameInControlPlane
	saMetadata := getServiceAccountMetadata(clusterName, namespace)
	crb := &rbacv1.ClusterRoleBinding{
		ObjectMeta: getClusterRoleBindingMetadata(clusterName),
		Subjects: []rbacv1.Subject{
			{
				Kind:      "ServiceAccount",
				Name:      saMetadata.GetName(),
				Namespace: saMetadata.GetNamespace(),
			},
		},
		RoleRef: rbacv1.RoleRef{
			Kind:     "ClusterRole",
			Name:     clusterRoleHardcodedName,
			APIGroup: "rbac.authorization.k8s.io",
		},
	}
	err := c.Create(ctx, crb)
	if apierrors.IsAlreadyExists(err) {
		klog.Infof("clusterrolebinding %s already exists", crb.GetName())
		return nil
	}
	if err != nil {
		return fmt.Errorf("clusterrolebinding creation for cluster %s failed: %w", clusterName, err)
	}
	return nil
}

func deleteClusterRoleBinding(ctx context.Context, c client.Client, clusterName string) error {
	crbMetadata := getClusterRoleBindingMetadata(clusterName)
	crb := &rbacv1.ClusterRoleBinding{ObjectMeta: crbMetadata}
	err := c.Delete(ctx, crb)
	if err != nil {
		return fmt.Errorf("clusterrolebinding deletion for cluster %s failed: %w", clusterName, err)
	}
	return nil
}

func getServiceAccountTokenMetadata(clusterName, namespace string) metav1.ObjectMeta {
	secretName := AgentKubeConfigSecretName(clusterName)
	saName := AgentServiceAccountInCPName(clusterName)
	return metav1.ObjectMeta{
		Namespace: namespace,
		Name:      secretName,
		Labels: map[string]string{
			clusterSecretTokenLabel: "true",
		},
		Annotations: map[string]string{
			"kubernetes.io/service-account.name": saName,
		},
	}
}

func createServiceAccountTokenSecret(ctx context.Context, c client.Client, clusterName, namespace string) error {
	secret := &corev1.Secret{
		ObjectMeta: getServiceAccountTokenMetadata(clusterName, namespace),
		Type:       "kubernetes.io/service-account-token",
	}
	err := c.Create(ctx, secret)
	if apierrors.IsAlreadyExists(err) {
		klog.Infof("secret %s/%s already exists", secret.GetNamespace(), secret.GetName())
		return nil
	}
	if err != nil {
		return fmt.Errorf("service account token secret creation for cluster %s failed: %w", clusterName, err)
	}
	return nil
}

func deleteClusterNamespace(ctx context.Context, c client.Client, clusterName string) error {
	namespace := clusterNamespace(clusterName)
	ns := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: namespace,
		},
	}
	err := c.Delete(ctx, ns)
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("namespace deletion for cluster %s failed: %w", clusterName, err)
	}
	if apierrors.IsNotFound(err) {
		klog.Infof("namespace %s for cluster %s already deleted", namespace, clusterName)
		return nil
	}
	klog.Infof("namespace %s for cluster %s deleted successfully", namespace, clusterName)
	return nil
}
