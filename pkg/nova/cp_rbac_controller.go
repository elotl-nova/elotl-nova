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
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"text/template"
	"time"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	authenticationv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	novaresources "github.com/elotl-nova/elotl-nova/pkg/nova/resources"
)

const RBACResources = `---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata:
  name: nova:agent-init-role
  labels:
    nova.elotl.co/system-resource-managed-by-nova: "true"
rules:
- apiGroups:
  - cluster.elotl.co
  resources:
  - clusters
  verbs:
  - get
  - update
  - create
  - list
  - watch
---
apiVersion: v1
kind: ServiceAccount
metadata:
  name: nova-cluster-init
  namespace: {{ .Namespace }}
  labels:
    nova.elotl.co/system-resource-managed-by-nova: "true"
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata:
  name: nova:agent-init-role::nova-cluster-init
  labels:
    nova.elotl.co/system-resource-managed-by-nova: "true"
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: ClusterRole
  name: nova:agent-init-role
subjects:
- kind: ServiceAccount
  name: nova-cluster-init
  namespace: {{ .Namespace }}
---
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata:
  name: nova:agent-init-role
  namespace: {{ .Namespace }}
  labels:
    nova.elotl.co/system-resource-managed-by-nova: "true"
rules:
- apiGroups:
  - ""
  resources:
  - secrets
  verbs:
  - get
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata:
  name: nova:agent-init-role::nova-cluster-init
  namespace: {{ .Namespace }}
  labels:
    nova.elotl.co/system-resource-managed-by-nova: "true"
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: Role
  name: nova:agent-init-role
subjects:
- kind: ServiceAccount
  name: nova-cluster-init
  namespace: {{ .Namespace }}
---
apiVersion: v1
kind: Secret
metadata:
  annotations:
    kubernetes.io/service-account.name: nova-cluster-init
  labels:
    nova.elotl.co/cluster-secret-token: "true"
    nova.elotl.co/system-resource-managed-by-nova: "true"
  name: nova-cluster-init-novatoken
  namespace: {{ .Namespace }}
type: kubernetes.io/service-account-token
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata:
  name: nova:agent-role
  labels:
    nova.elotl.co/system-resource-managed-by-nova: "true"
rules:
- apiGroups:
  - '*'
  resources:
  - '*'
  verbs:
  - get
  - list
  - watch
  - create
  - update
  - patch
  - delete
  - deletecollection
---
apiVersion: admissionregistration.k8s.io/v1
kind: ValidatingWebhookConfiguration
metadata:
  name: nova-validation-config
  labels:
    nova.elotl.co/system-resource-managed-by-nova: "true"
webhooks:
- admissionReviewVersions:
  - v1
  clientConfig:
    url: https://nova-webhook.{{ .Namespace }}.svc:443/validate-schedulepolicy
    caBundle: {{ .WebhookCA }}
  failurePolicy: Fail
  name: schedulepolicy.nova.co
  rules:
  - apiGroups:
    - policy.elotl.co
    apiVersions:
    - '*'
    operations:
    - CREATE
    - UPDATE
    resources:
    - schedulepolicies
    scope: Cluster
  sideEffects: None
  timeoutSeconds: 3
- admissionReviewVersions:
  - v1
  clientConfig:
    url: https://nova-webhook.{{ .Namespace }}.svc:443/validate-recoveryplan
    caBundle: {{ .WebhookCA }}
  failurePolicy: Fail
  name: recoveryplan.nova.co
  rules:
  - apiGroups:
    - recovery.elotl.co
    apiVersions:
    - '*'
    operations:
    - CREATE
    - UPDATE
    resources:
    - recoveryplans
    scope: Cluster
  sideEffects: None
  timeoutSeconds: 3
---
apiVersion: admissionregistration.k8s.io/v1
kind: MutatingWebhookConfiguration
metadata:
  name: nova-mutation-config
  labels:
    nova.elotl.co/system-resource-managed-by-nova: "true"
webhooks:
- admissionReviewVersions:
  - v1
  clientConfig:
    url: https://nova-webhook.{{ .Namespace }}.svc:443/enable-luna
    caBundle: {{ .WebhookCA }}
  failurePolicy: Ignore
  name: enableluna.nova.co
  rules:
  - apiGroups:
    - '*'
    apiVersions:
    - '*'
    operations:
    - CREATE
    resources:
    - '*'
  sideEffects: None
`

type ControlPlaneRBACController struct {
	client                                 client.Client
	ctx                                    context.Context
	namespace                              string
	agentInitClusterRole, agentClusterRole *rbacv1.ClusterRole
	clusterInitSA                          *corev1.ServiceAccount
	initClusterRoleBinding                 *rbacv1.ClusterRoleBinding
	agentInitRole                          *rbacv1.Role
	agentInitRoleBinding                   *rbacv1.RoleBinding
	saTokenSecret                          *corev1.Secret
	validatingWebhookConfig                *admissionregistrationv1.ValidatingWebhookConfiguration
	mutatingWebhookConfig                  *admissionregistrationv1.MutatingWebhookConfiguration
	hostingClient                          client.Client
	webhookCAFilePath                      string
	apiServerOverride                      string
}

const logLevel = 4
const higherLogLevel = 5

// clusterSecretTokenLabel marks every legacy service-account token Secret
// nova mints -- the shared nova-cluster-init token and each per-workload-
// cluster agent token -- so they can all be found and healed in one List
// call instead of iterating Clusters or hardcoding names.
const clusterSecretTokenLabel = "nova.elotl.co/cluster-secret-token"

type RbacSyncError struct {
	errs []error
}

func (r *RbacSyncError) Error() string {
	errMsg := "RBACSyncErr: "
	for _, e := range r.errs {
		errMsg += e.Error()
	}
	return errMsg
}

func (r *RbacSyncError) writeErr(err error) {
	if err != nil {
		r.errs = append(r.errs, err)
	}
}

func (r *RbacSyncError) logOnErr() {
	if len(r.errs) == 0 {
		klog.V(higherLogLevel).Infoln("rbac controller sync successful")
		return
	}
	klog.Error(r.Error())
}

func NewControlPlaneRBACController(ctx context.Context, c, hostingClient client.Client, namespace, webhookCAFilePath, apiServerOverride string) (*ControlPlaneRBACController, error) {
	controller := &ControlPlaneRBACController{
		client:            c,
		namespace:         namespace,
		ctx:               ctx,
		hostingClient:     hostingClient,
		webhookCAFilePath: webhookCAFilePath,
		apiServerOverride: apiServerOverride,
	}
	if err := controller.loadDesiredObjects(); err != nil {
		return nil, err
	}

	return controller, nil

}

func (c *ControlPlaneRBACController) loadDesiredObjects() error {
	var output bytes.Buffer
	resources, err := template.New("").Parse(RBACResources)
	if err != nil {
		return err
	}
	webhookCA, err := os.ReadFile(c.webhookCAFilePath) // this is mounted from a secret
	if err != nil {
		return err
	}

	err = resources.Execute(&output, struct {
		Namespace string
		WebhookCA string
	}{
		Namespace: c.namespace,
		WebhookCA: base64.StdEncoding.EncodeToString(webhookCA),
	})
	klog.V(logLevel).Infof("webhook config:\n %s", output.String())
	if err != nil {
		return err
	}

	decoder := scheme.Codecs.UniversalDeserializer()
	for _, resourceYAML := range strings.Split(output.String(), "---") {
		if len(resourceYAML) == 0 {
			continue
		}
		obj, groupVersionKind, err := decoder.Decode(
			[]byte(resourceYAML),
			nil,
			nil)
		if err != nil {
			return err
		}
		c.decodeObj(obj, groupVersionKind.Kind)
	}
	return nil
}

func (c *ControlPlaneRBACController) decodeObj(obj runtime.Object, kind string) {
	switch kind {
	case "ServiceAccount":
		c.clusterInitSA = obj.(*corev1.ServiceAccount)
		klog.V(logLevel).Infoln("clusterInitSA loaded")
	case "Role":
		c.agentInitRole = obj.(*rbacv1.Role)
		klog.V(logLevel).Infoln("agentInitRole loaded")
	case "RoleBinding":
		c.agentInitRoleBinding = obj.(*rbacv1.RoleBinding)
		klog.V(logLevel).Infoln("agentInitRoleBinding loaded")
	case "ValidatingWebhookConfiguration":
		c.validatingWebhookConfig = obj.(*admissionregistrationv1.ValidatingWebhookConfiguration)
		klog.V(logLevel).Infoln("validatingWebhookConfig loaded")
	case "MutatingWebhookConfiguration":
		c.mutatingWebhookConfig = obj.(*admissionregistrationv1.MutatingWebhookConfiguration)
		klog.V(logLevel).Infoln("mutatingWebhookConfig loaded")
	case "ClusterRoleBinding":
		c.initClusterRoleBinding = obj.(*rbacv1.ClusterRoleBinding)
		klog.V(logLevel).Infoln("initClusterRoleBinding loaded")
	case "ClusterRole":
		cr := obj.(*rbacv1.ClusterRole)
		if cr.GetName() == novaresources.NovaAgentInitName {
			c.agentInitClusterRole = cr
			klog.V(logLevel).Infoln("agentInitClusterRole loaded")
		} else if cr.GetName() == AgentClusterRoleNameInControlPlane {
			c.agentClusterRole = cr
			klog.V(logLevel).Infoln("agentClusterRole loaded")
		}
	case "Secret":
		c.saTokenSecret = obj.(*corev1.Secret)
		klog.V(logLevel).Infoln("SATokenSecret loaded")
	}
}

func createOrUpdateAPIServerEndpointReadyEvent(ctx context.Context, clusterClient client.Client, ns string) error {
	name := "NovaAPIServerEndpointReady"
	event := &corev1.Event{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: ns,
			Labels: map[string]string{
				"nova.elotl.co/ready-event-apiserver": "yes",
			},
		},
		InvolvedObject: corev1.ObjectReference{
			Kind:      "Deployment",
			Namespace: ns,
			Name:      novaresources.APIServerName,
		},
		FirstTimestamp:      metav1.Now(),
		Reason:              name,
		Message:             "Nova APIServer endpoint is installed and ready",
		Type:                corev1.EventTypeNormal,
		ReportingController: "nova-scheduler",
	}
	freshEvent := &corev1.Event{}
	if apierrors.IsNotFound(clusterClient.Get(ctx, types.NamespacedName{Name: name, Namespace: ns}, freshEvent)) {
		return clusterClient.Create(ctx, event)
	} else {
		return clusterClient.Update(ctx, event)
	}

}

func (c *ControlPlaneRBACController) Sync() {
	rbacErr := &RbacSyncError{errs: make([]error, 0)}

	rbacErr.writeErr(c.syncNamespace())

	rbacErr.writeErr(c.syncClusterRoles())

	rbacErr.writeErr(c.syncServiceAccount())
	rbacErr.writeErr(c.syncSecret())
	rbacErr.writeErr(c.healStaleTokenSecrets())

	rbacErr.writeErr(c.syncRole())
	rbacErr.writeErr(c.syncClusterRoleBinding())
	rbacErr.writeErr(c.syncRoleBinding())
	rbacErr.writeErr(c.syncValidationWebhookConfiguration())
	rbacErr.writeErr(c.syncMutationWebhookConfiguration())

	rbacErr.writeErr(c.syncNovaClusterInitKubeconfig())
	if len(rbacErr.errs) == 0 {
		if err := createOrUpdateAPIServerEndpointReadyEvent(c.ctx, c.hostingClient, os.Getenv("POD_NAMESPACE")); err != nil {
			klog.Warningf("%s", err)
		}
	}
	rbacErr.logOnErr()

}

func (c *ControlPlaneRBACController) syncNamespace() error {
	klog.V(logLevel).Infoln("syncing namespace...")
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: c.namespace}}
	err := c.client.Get(c.ctx, types.NamespacedName{Name: c.namespace}, ns)

	if apierrors.IsNotFound(err) {
		return c.client.Create(c.ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: c.namespace}})
	}
	return err
}

func (c *ControlPlaneRBACController) syncClusterRoles() error {
	klog.V(logLevel).Infoln("syncing cluster roles...")
	var errs []error

	if err := c.doSyncClusterRole(c.agentInitClusterRole); err != nil {
		errs = append(errs, err)
	}

	if err := c.doSyncClusterRole(c.agentClusterRole); err != nil {
		errs = append(errs, err)
	}
	if len(errs) > 0 {
		combinedErrMsg := "cannot sync ClusterRoles: "
		for _, err := range errs {
			combinedErrMsg += err.Error()
		}
		return errors.New(combinedErrMsg)
	}
	return nil

}

func (c *ControlPlaneRBACController) doSyncClusterRole(cr *rbacv1.ClusterRole) error {
	existingCR := &rbacv1.ClusterRole{}
	if err := c.client.Get(c.ctx, types.NamespacedName{Name: cr.GetName()}, existingCR); err != nil {
		if apierrors.IsNotFound(err) {
			return c.client.Create(c.ctx, cr)
		}
		return err
	}
	if !reflect.DeepEqual(existingCR.Rules, cr.Rules) {
		return c.client.Update(c.ctx, cr)
	}
	return nil
}

func (c *ControlPlaneRBACController) syncRole() error {
	klog.V(logLevel).Infoln("syncing role...")
	existingRole := &rbacv1.Role{}
	if err := c.client.Get(c.ctx, types.NamespacedName{Name: c.agentInitRole.GetName(), Namespace: c.agentInitRole.GetNamespace()}, existingRole); err != nil {
		if apierrors.IsNotFound(err) {
			return c.client.Create(c.ctx, c.agentInitRole)
		}
		return err
	}
	if !reflect.DeepEqual(existingRole.Rules, c.agentInitRole.Rules) {
		return c.client.Update(c.ctx, c.agentInitRole)
	}
	return nil

}
func (c *ControlPlaneRBACController) syncServiceAccount() error {
	klog.V(logLevel).Infoln("syncing service account...")
	existingSA := &corev1.ServiceAccount{}
	if err := c.client.Get(c.ctx, types.NamespacedName{Name: c.clusterInitSA.GetName(), Namespace: c.clusterInitSA.GetNamespace()}, existingSA); err != nil {
		if apierrors.IsNotFound(err) {
			return c.client.Create(c.ctx, c.clusterInitSA)
		}
		return err
	}
	return nil

}
func (c *ControlPlaneRBACController) syncClusterRoleBinding() error {
	klog.V(logLevel).Infoln("syncing cluster role bindings...")
	existingClusterRoleBinding := &rbacv1.ClusterRoleBinding{}
	if err := c.client.Get(c.ctx, types.NamespacedName{Name: c.initClusterRoleBinding.GetName()}, existingClusterRoleBinding); err != nil {
		if apierrors.IsNotFound(err) {
			return c.client.Create(c.ctx, c.initClusterRoleBinding)
		}
		return err
	}
	if !reflect.DeepEqual(existingClusterRoleBinding.RoleRef, c.initClusterRoleBinding.RoleRef) || !reflect.DeepEqual(existingClusterRoleBinding.Subjects, c.initClusterRoleBinding.Subjects) {
		return c.client.Update(c.ctx, c.initClusterRoleBinding)
	}
	return nil
}
func (c *ControlPlaneRBACController) syncRoleBinding() error {
	klog.V(logLevel).Infoln("syncing role binding...")
	existingRoleBinding := &rbacv1.RoleBinding{}
	if err := c.client.Get(c.ctx, types.NamespacedName{Name: c.agentInitRoleBinding.GetName(), Namespace: c.agentInitRoleBinding.GetNamespace()}, existingRoleBinding); err != nil {
		if apierrors.IsNotFound(err) {
			return c.client.Create(c.ctx, c.agentInitRoleBinding)
		}
		return err
	}
	if !reflect.DeepEqual(existingRoleBinding.RoleRef, c.agentInitRoleBinding.RoleRef) || !reflect.DeepEqual(existingRoleBinding.Subjects, c.agentInitRoleBinding.Subjects) {
		return c.client.Update(c.ctx, c.agentInitRoleBinding)
	}
	return nil
}

func (c *ControlPlaneRBACController) syncSecret() error {
	klog.V(logLevel).Infoln("syncing service-account secret...")
	existingSecret := &corev1.Secret{}
	if err := c.client.Get(c.ctx, types.NamespacedName{Name: c.saTokenSecret.GetName(), Namespace: c.saTokenSecret.GetNamespace()}, existingSecret); err != nil {
		if apierrors.IsNotFound(err) {
			return c.client.Create(c.ctx, c.saTokenSecret)
		}
		return err
	}
	key := "kubernetes.io/service-account.name"
	if existingSecret.GetAnnotations()[key] != c.saTokenSecret.GetAnnotations()[key] {
		return c.client.Update(c.ctx, c.saTokenSecret)
	}
	return nil
}

// saSigningKeyFingerprintAnnotation records, on a legacy service-account
// token Secret, a fingerprint of the sa.pub that signed its token. The
// built-in serviceaccount-token controller only ever populates a legacy
// token Secret's data once; if the signing key in NovaCertName is later
// regenerated (e.g. a control-plane reinstall), an already-populated token
// keeps validating against the old key forever unless something notices the
// drift and clears the Secret so a fresh token gets minted.
const saSigningKeyFingerprintAnnotation = "nova.elotl.co/sa-signing-key-fingerprint"

// saSigningKeyPendingAnnotation records a hash of a legacy token that passed
// exactly one TokenReview against the current signing key. A Secret is only
// promoted to saSigningKeyFingerprintAnnotation -- and trusted forever, since
// a matching fingerprint short-circuits future checks -- once the *same*
// token authenticates again on a later Sync pass. A single successful review
// can race the apiserver's own internal secret-lookup cache still warming up
// right after a restart, which looks identical to a genuinely healthy token;
// requiring two passes a Sync interval apart gives that cache time to catch
// up before the result is trusted permanently.
const saSigningKeyPendingAnnotation = "nova.elotl.co/sa-signing-key-pending"

// currentSAKeyFingerprint returns a fingerprint of the service-account
// public key currently in use, so staleness of already-minted legacy
// tokens can be detected without parsing/verifying JWTs.
func (c *ControlPlaneRBACController) currentSAKeyFingerprint() (string, error) {
	return computeSAKeyFingerprint(c.ctx, c.hostingClient, c.namespace)
}

// computeSAKeyFingerprint fingerprints the sa.pub in NovaCertName, which
// lives in the hosting cluster under the control plane's namespace.
func computeSAKeyFingerprint(ctx context.Context, hostingClient client.Client, novaNamespace string) (string, error) {
	novaCert := &corev1.Secret{}
	if err := hostingClient.Get(ctx, types.NamespacedName{Name: novaresources.NovaCertName, Namespace: novaNamespace}, novaCert); err != nil {
		return "", err
	}
	pub, ok := novaCert.Data["sa.pub"]
	if !ok {
		return "", fmt.Errorf("secret %s/%s has no sa.pub", novaNamespace, novaresources.NovaCertName)
	}
	sum := sha256.Sum256(pub)
	return hex.EncodeToString(sum[:]), nil
}

// healStaleTokenSecrets finds every legacy-token Secret nova has minted --
// the shared nova-cluster-init token and each per-workload-cluster agent
// token, both labeled with clusterSecretTokenLabel -- and heals any whose
// token was signed by a since-rotated key. It is the single owner of this
// healing behavior: both ControlPlaneRBACController's own secret and every
// per-cluster agent secret created by ClusterRegistrationController are
// handled here, on the existing 45s Sync cadence, rather than in two
// separate code paths.
func (c *ControlPlaneRBACController) healStaleTokenSecrets() error {
	fingerprint, err := c.currentSAKeyFingerprint()
	if err != nil {
		klog.Warningf("cannot determine current service-account signing key fingerprint, skipping stale-token healing: %v", err)
		return nil
	}

	var secrets corev1.SecretList
	if err := c.client.List(c.ctx, &secrets, client.MatchingLabels{clusterSecretTokenLabel: "true"}); err != nil {
		return fmt.Errorf("listing cluster secret token secrets failed: %w", err)
	}

	for i := range secrets.Items {
		c.healStaleTokenSecret(&secrets.Items[i], fingerprint)
	}
	return nil
}

// healStaleTokenSecret brings one legacy-token Secret in line with the
// current signing key fingerprint. A Secret already annotated with a
// mismatched fingerprint is known-stale (a real rotation happened since it
// was last healed) and gets its data cleared in place so the built-in
// serviceaccount-token controller mints a fresh token within seconds; no
// delete+recreate, so there's no window where the object doesn't exist and
// no AlreadyExists race with a concurrent Reconcile-triggered create.
//
// Whether the Secret predates this feature (no annotation) or was last
// healed against a since-rotated key (stale annotation), the only reliable
// signal is whether the token it currently holds actually authenticates.
// The current fingerprint is recorded only once it does, so a Secret whose
// freshly re-minted token is still bad -- e.g. the control plane's
// kube-controller-manager has not yet reloaded the rotated signing key --
// keeps being re-checked on later passes instead of being marked healed and
// never looked at again.
func (c *ControlPlaneRBACController) healStaleTokenSecret(existing *corev1.Secret, fingerprint string) {
	existingFingerprint, annotated := existing.GetAnnotations()[saSigningKeyFingerprintAnnotation]
	if annotated && existingFingerprint == fingerprint {
		return
	}

	token := existing.Data["token"]
	if len(token) == 0 {
		// Not minted yet (or already cleared and awaiting repopulation);
		// next Sync pass will re-check.
		return
	}

	authenticated, err := c.tokenStillAuthenticates(token)
	if err != nil {
		klog.Warningf("token review for %s/%s failed, leaving it for next sync pass: %v", existing.Namespace, existing.Name, err)
		return
	}
	if !authenticated {
		c.clearStaleToken(existing)
		return
	}

	tokenHash := sha256Hex(token)
	if existing.GetAnnotations()[saSigningKeyPendingAnnotation] != tokenHash {
		// First pass this token has authenticated -- not trusted yet, see
		// saSigningKeyPendingAnnotation. Record it as a candidate and
		// require it to pass again next Sync pass before stamping.
		c.stampPendingToken(existing, tokenHash)
		return
	}

	c.stampTokenFingerprint(existing, fingerprint)
}

func (c *ControlPlaneRBACController) tokenStillAuthenticates(token []byte) (bool, error) {
	tr := &authenticationv1.TokenReview{
		Spec: authenticationv1.TokenReviewSpec{Token: string(token)},
	}
	if err := c.client.Create(c.ctx, tr); err != nil {
		return false, err
	}
	return tr.Status.Authenticated, nil
}

func (c *ControlPlaneRBACController) stampTokenFingerprint(existing *corev1.Secret, fingerprint string) {
	patch := client.MergeFrom(existing.DeepCopy())
	if existing.Annotations == nil {
		existing.Annotations = map[string]string{}
	}
	existing.Annotations[saSigningKeyFingerprintAnnotation] = fingerprint
	delete(existing.Annotations, saSigningKeyPendingAnnotation)
	if err := c.client.Patch(c.ctx, existing, patch); err != nil {
		klog.Warningf("stamping signing-key fingerprint on %s/%s failed: %v", existing.Namespace, existing.Name, err)
	}
}

// stampPendingToken records tokenHash as a not-yet-trusted candidate: this
// token authenticated once, but is only promoted to
// saSigningKeyFingerprintAnnotation if it authenticates again, unchanged, on
// a later Sync pass. See saSigningKeyPendingAnnotation.
func (c *ControlPlaneRBACController) stampPendingToken(existing *corev1.Secret, tokenHash string) {
	patch := client.MergeFrom(existing.DeepCopy())
	if existing.Annotations == nil {
		existing.Annotations = map[string]string{}
	}
	existing.Annotations[saSigningKeyPendingAnnotation] = tokenHash
	if err := c.client.Patch(c.ctx, existing, patch); err != nil {
		klog.Warningf("recording pending signing-key check on %s/%s failed: %v", existing.Namespace, existing.Name, err)
	}
}

// sha256Hex returns the hex-encoded SHA-256 digest of b.
func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// clearStaleToken empties the token data so the built-in serviceaccount-token
// controller re-mints it. It deliberately does not record the current
// fingerprint: the re-minted token is trusted only once a later pass has
// TokenReview'd it, otherwise a Secret re-minted with a still-stale key
// (kube-controller-manager lagging the rotation) would be marked healed
// while holding an invalid token.
func (c *ControlPlaneRBACController) clearStaleToken(existing *corev1.Secret) {
	klog.Infof("service-account signing key has changed since %s/%s was minted; clearing it so a freshly-signed token is issued", existing.Namespace, existing.Name)
	patch := client.MergeFrom(existing.DeepCopy())
	delete(existing.Data, "token")
	delete(existing.Data, "ca.crt")
	delete(existing.Annotations, saSigningKeyPendingAnnotation)
	if err := c.client.Patch(c.ctx, existing, patch); err != nil {
		klog.Warningf("clearing stale token %s/%s failed: %v", existing.Namespace, existing.Name, err)
	}
}

func (c *ControlPlaneRBACController) syncValidationWebhookConfiguration() error {
	klog.V(logLevel).Infoln("syncing validation webhook configuration...")
	validatingWebhookConfig := &admissionregistrationv1.ValidatingWebhookConfiguration{}
	err := c.client.Get(c.ctx, types.NamespacedName{Name: c.validatingWebhookConfig.GetName(), Namespace: c.validatingWebhookConfig.GetNamespace()}, validatingWebhookConfig)

	if apierrors.IsNotFound(err) {
		return c.client.Create(c.ctx, c.validatingWebhookConfig)
	}

	if err != nil {
		return err
	}

	if !reflect.DeepEqual(validatingWebhookConfig.Webhooks[0].Rules, c.validatingWebhookConfig.Webhooks[0].Rules) {
		validatingWebhookConfig.Webhooks[0].Rules = c.validatingWebhookConfig.Webhooks[0].Rules
		return c.client.Update(c.ctx, validatingWebhookConfig)
	}
	return nil

}

func (c *ControlPlaneRBACController) syncMutationWebhookConfiguration() error {
	klog.V(logLevel).Infoln("syncing mutation webhook configuration...")
	mutatingWebhookConfig := &admissionregistrationv1.MutatingWebhookConfiguration{}
	err := c.client.Get(c.ctx, types.NamespacedName{Name: c.mutatingWebhookConfig.GetName(), Namespace: c.mutatingWebhookConfig.GetNamespace()}, mutatingWebhookConfig)

	if apierrors.IsNotFound(err) {
		return c.client.Create(c.ctx, c.mutatingWebhookConfig)
	}

	if err != nil {
		return err
	}

	if !reflect.DeepEqual(mutatingWebhookConfig.Webhooks[0].Rules, c.mutatingWebhookConfig.Webhooks[0].Rules) {
		mutatingWebhookConfig.Webhooks[0].Rules = c.mutatingWebhookConfig.Webhooks[0].Rules
		return c.client.Update(c.ctx, mutatingWebhookConfig)
	}
	return nil

}

func (c *ControlPlaneRBACController) syncNovaClusterInitKubeconfig() error {
	klog.V(logLevel).Infoln("syncing nova cluster init kubeconfig...")
	tokenSecret := &corev1.Secret{}
	err := wait.PollUntilContextTimeout(c.ctx, time.Second, 90*time.Second, true, func(ctx context.Context) (bool, error) {
		if err := c.client.Get(ctx, types.NamespacedName{Name: novaresources.ClusterInitServiceAccountSecretName, Namespace: c.namespace}, tokenSecret); err != nil {
			return false, err
		}
		return len(tokenSecret.Data["token"]) > 0 && len(tokenSecret.Data["ca.crt"]) > 0, nil
	})
	token, caCrt := tokenSecret.Data["token"], tokenSecret.Data["ca.crt"]
	if err != nil || len(token) == 0 || len(caCrt) == 0 {
		// Token not minted yet -- e.g. just healed by healStaleTokenSecrets
		// and awaiting repopulation. Skip this pass; the next 45s pass will
		// pick it up once the built-in serviceaccount-token controller has
		// populated it.
		klog.V(logLevel).Infof("%s/%s has no token yet, will retry next sync pass", tokenSecret.Namespace, tokenSecret.Name)
		return nil
	}

	kubeconfigSecret, err := c.createNovaInitKubeconfigSecret(token, caCrt)
	if err != nil {
		return err
	}

	existingSecret := &corev1.Secret{}
	err = c.client.Get(c.ctx, types.NamespacedName{Name: novaresources.ClusterInitKubeconfigSecretName, Namespace: c.namespace}, existingSecret)
	if apierrors.IsNotFound(err) {
		return c.client.Create(c.ctx, kubeconfigSecret)
	}
	if err != nil {
		return err
	}
	if existingSecret.Data == nil || !bytes.Equal(existingSecret.Data["kubeconfig"], kubeconfigSecret.Data["kubeconfig"]) {
		klog.Warningf("Updating nova cluster init kubeconfig; any existing agent using the previous version needs updating")
		return c.client.Update(c.ctx, kubeconfigSecret)
	}
	return nil
}

func (c *ControlPlaneRBACController) discoverNovaAPIServerAddress() (string, error) {
	klog.V(logLevel).Infoln("discovering apiserver address...")
	apiServerSvc := &corev1.Service{}

	err := c.hostingClient.Get(c.ctx, types.NamespacedName{Namespace: c.namespace, Name: novaresources.APIServerName}, apiServerSvc)
	if err != nil {
		return "", err
	}
	address, err := DiscoverNovaAPIServerAddress(apiServerSvc)
	klog.V(logLevel).Infof("apiserver address: %s", address)
	return address, err
}

func DiscoverNovaAPIServerAddress(apiServerSvc *corev1.Service) (string, error) {
	if len(apiServerSvc.Status.LoadBalancer.Ingress) == 0 {
		return "", fmt.Errorf("apiserver does not have loadbalancer ingress allocated")
	}
	address := apiServerSvc.Status.LoadBalancer.Ingress[0].IP
	if address == "" {
		address = apiServerSvc.Status.LoadBalancer.Ingress[0].Hostname
	}
	address = "https://" + address
	return address, nil
}

func (c *ControlPlaneRBACController) createNovaInitKubeconfigSecret(token, caCrt []byte) (*corev1.Secret, error) {
	var server string
	var err error
	if c.apiServerOverride != "" {
		server = "https://" + c.apiServerOverride
	} else {
		server, err = c.discoverNovaAPIServerAddress()
		if err != nil {
			return nil, err
		}
	}

	kubeconfig := &clientcmdapi.Config{
		Kind: "Config",
		Clusters: map[string]*clientcmdapi.Cluster{
			"nova": {
				CertificateAuthorityData: caCrt,
				Server:                   server,
			},
		},
		Contexts: map[string]*clientcmdapi.Context{
			"nova": {
				Cluster:  "nova",
				AuthInfo: novaresources.ClusterInitServiceAccountName,
			},
		},
		CurrentContext: "nova",
		AuthInfos: map[string]*clientcmdapi.AuthInfo{
			novaresources.ClusterInitServiceAccountName: {
				Token: string(token),
			},
		},
	}

	kubeconfigBytes, err := clientcmd.Write(*kubeconfig)
	if err != nil {
		return nil, err
	}
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      novaresources.ClusterInitKubeconfigSecretName,
			Namespace: c.namespace,
		},
		Data: map[string][]byte{
			"kubeconfig": kubeconfigBytes,
		},
	}, nil
}
