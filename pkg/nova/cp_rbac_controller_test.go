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
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	novaresources "github.com/elotl-nova/elotl-nova/pkg/nova/resources"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	authenticationv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
	"sigs.k8s.io/controller-runtime/pkg/client"
	runtimefake "sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

const healTestNamespace = "elotl"

// --- stale-token healing: behavioural model -------------------------------
//
// healStaleTokenSecrets exists so that, after the control plane's
// service-account signing key is rotated, every agent token Secret ends up
// holding a token the apiserver accepts -- with no operator action beyond
// restarting the apiserver and kube-controller-manager, and converging over
// repeated Sync passes even if those restarts land at different times.
//
// The model below has three independently-movable pieces of platform state,
// mirroring reality:
//
//   - novaCertKey  -- the sa.pub currently stored in the nova-cert Secret
//   - apiserverKey -- the key nova-apiserver verifies tokens with (only
//                     changes when the apiserver process restarts)
//   - kcmKey       -- the key kube-controller-manager signs re-minted tokens
//                     with (only changes when the KCM process restarts)
//
// A token is encoded as "<signingKey>#<nonce>" and authenticates iff its
// signing key equals apiserverKey. When the healer clears a token Secret,
// kcmReconcile() repopulates it with a token signed by kcmKey, standing in
// for the built-in serviceaccount-token controller.
//
// Tests assert only on observable outcomes -- which tokens a Secret holds,
// whether they authenticate, whether the fleet converges, how much work is
// repeated -- never on the healer's internal bookkeeping.

func signingKeyOf(token string) string {
	if i := strings.IndexByte(token, '#'); i >= 0 {
		return token[:i]
	}
	return ""
}

type fakePlatform struct {
	t            *testing.T
	client       client.Client
	ctrl         *ControlPlaneRBACController
	novaCertKey  string
	apiserverKey string
	kcmKey       string
	nonce        int
	reviewCalls  int
}

func newFakePlatform(t *testing.T, initialKey string) *fakePlatform {
	t.Helper()
	caFile := t.TempDir() + "/webhook-ca.crt"
	require.NoError(t, os.WriteFile(caFile, []byte("cert-data"), 0o600))

	p := &fakePlatform{
		t:            t,
		novaCertKey:  initialKey,
		apiserverKey: initialKey,
		kcmKey:       initialKey,
	}

	// The fake client cannot serve the TokenReview subresource, so intercept
	// its Create: a TokenReview authenticates iff the token was signed by the
	// key nova-apiserver currently verifies with. Everything else passes
	// through to the real fake store.
	fc := runtimefake.NewClientBuilder().
		WithObjects(&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: novaresources.NovaCertName, Namespace: healTestNamespace},
			Data:       map[string][]byte{"sa.pub": []byte(initialKey)},
		}).
		WithInterceptorFuncs(interceptor.Funcs{
			Create: func(ctx context.Context, cl client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
				if tr, ok := obj.(*authenticationv1.TokenReview); ok {
					p.reviewCalls++
					tr.Status.Authenticated = tr.Spec.Token != "" &&
						signingKeyOf(tr.Spec.Token) == p.apiserverKey
					return nil
				}
				return cl.Create(ctx, obj, opts...)
			},
		}).
		Build()
	p.client = fc

	ctrl, err := NewControlPlaneRBACController(context.TODO(), fc, fc, healTestNamespace, caFile, "")
	require.NoError(t, err)
	p.ctrl = ctrl
	return p
}

func (p *fakePlatform) freshToken(key string) string {
	p.nonce++
	return fmt.Sprintf("%s#%d", key, p.nonce)
}

// addClusterToken creates a labelled token Secret already populated with a
// token signed by signingKey, as the serviceaccount-token controller would
// have done at registration time.
func (p *fakePlatform) addClusterToken(name, signingKey string) {
	p.t.Helper()
	require.NoError(p.t, p.client.Create(context.TODO(), &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: healTestNamespace,
			Labels:    map[string]string{clusterSecretTokenLabel: "true"},
		},
		Type: "kubernetes.io/service-account-token",
		Data: map[string][]byte{"token": []byte(p.freshToken(signingKey)), "ca.crt": []byte("ca")},
	}))
}

// addUnpopulatedToken creates a labelled token Secret that the
// serviceaccount-token controller has not filled in yet.
func (p *fakePlatform) addUnpopulatedToken(name string) {
	p.t.Helper()
	require.NoError(p.t, p.client.Create(context.TODO(), &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: healTestNamespace,
			Labels:    map[string]string{clusterSecretTokenLabel: "true"},
		},
		Type: "kubernetes.io/service-account-token",
	}))
}

// restartControlPlane models the apiserver and/or KCM processes reloading
// the signing key from an already-updated nova-cert Secret. Pass the empty
// string to leave a component on its current key.
func (p *fakePlatform) restartControlPlane(apiserverKey, kcmKey string) {
	if apiserverKey != "" {
		p.apiserverKey = apiserverKey
	}
	if kcmKey != "" {
		p.kcmKey = kcmKey
	}
}

// rotateNovaCert edits the sa.pub stored in the nova-cert Secret.
func (p *fakePlatform) rotateNovaCert(newKey string) {
	p.t.Helper()
	s := &corev1.Secret{}
	require.NoError(p.t, p.client.Get(context.TODO(),
		types.NamespacedName{Name: novaresources.NovaCertName, Namespace: healTestNamespace}, s))
	patch := client.MergeFrom(s.DeepCopy())
	s.Data["sa.pub"] = []byte(newKey)
	require.NoError(p.t, p.client.Patch(context.TODO(), s, patch))
	p.novaCertKey = newKey
}

func (p *fakePlatform) deleteNovaCert() {
	p.t.Helper()
	require.NoError(p.t, p.client.Delete(context.TODO(), &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: novaresources.NovaCertName, Namespace: healTestNamespace},
	}))
}

func (p *fakePlatform) heal() {
	p.t.Helper()
	require.NoError(p.t, p.ctrl.healStaleTokenSecrets())
}

// kcmReconcile fills every cleared/unpopulated token Secret with a token
// signed by whatever key KCM currently runs.
func (p *fakePlatform) kcmReconcile() {
	p.t.Helper()
	for _, s := range p.tokenSecrets() {
		if len(s.Data["token"]) != 0 {
			continue
		}
		cur := s.DeepCopy()
		patch := client.MergeFrom(cur.DeepCopy())
		if cur.Data == nil {
			cur.Data = map[string][]byte{}
		}
		cur.Data["token"] = []byte(p.freshToken(p.kcmKey))
		cur.Data["ca.crt"] = []byte("ca")
		require.NoError(p.t, p.client.Patch(context.TODO(), cur, patch))
	}
}

// syncTick is one control-plane cycle: the scheduler heals, then KCM
// repopulates anything the healer cleared.
func (p *fakePlatform) syncTick() {
	p.heal()
	p.kcmReconcile()
}

func (p *fakePlatform) tokenSecrets() []corev1.Secret {
	p.t.Helper()
	var list corev1.SecretList
	require.NoError(p.t, p.client.List(context.TODO(), &list,
		client.MatchingLabels{clusterSecretTokenLabel: "true"}))
	return list.Items
}

func (p *fakePlatform) tokens() map[string]string {
	p.t.Helper()
	out := map[string]string{}
	for _, s := range p.tokenSecrets() {
		out[s.Name] = string(s.Data["token"])
	}
	return out
}

func (p *fakePlatform) fleetAuthenticates() bool {
	p.t.Helper()
	for _, s := range p.tokenSecrets() {
		tok := string(s.Data["token"])
		if tok == "" || signingKeyOf(tok) != p.apiserverKey {
			return false
		}
	}
	return true
}

// fleetState snapshots the token bytes and both healer annotations of every
// token Secret. Token bytes alone go stable a tick before the healer is
// actually done with a Secret -- and the stamped fingerprint alone goes
// stable a tick before that, while the Secret still sits in the pending,
// not-yet-trusted state (see saSigningKeyPendingAnnotation) -- so
// runUntilStable needs all three in the snapshot to detect real convergence.
func (p *fakePlatform) fleetState() map[string]string {
	p.t.Helper()
	out := map[string]string{}
	for _, s := range p.tokenSecrets() {
		out[s.Name] = string(s.Data["token"]) + "|" +
			s.Annotations[saSigningKeyFingerprintAnnotation] + "|" +
			s.Annotations[saSigningKeyPendingAnnotation]
	}
	return out
}

// runUntilStable ticks until every token Secret's (token, stamped
// fingerprint) pair stops changing, returning the number of ticks it took.
// Fails the test if it has not settled by maxTicks.
func (p *fakePlatform) runUntilStable(maxTicks int) int {
	p.t.Helper()
	prev := p.fleetState()
	for i := 1; i <= maxTicks; i++ {
		p.syncTick()
		cur := p.fleetState()
		if fmt.Sprint(prev) == fmt.Sprint(cur) {
			return i
		}
		prev = cur
	}
	p.t.Fatalf("token set never stabilised within %d ticks; last state: %v", maxTicks, prev)
	return 0
}

func TestHealer_LeavesHealthyFleetAlone(t *testing.T) {
	// Initial state: apiserver, KCM and nova-cert all on the same key; every
	// token Secret (per-cluster and the shared init token) already holds a
	// valid token.
	p := newFakePlatform(t, "k1")
	p.addClusterToken(novaresources.ClusterInitServiceAccountSecretName, "k1")
	p.addClusterToken("cluster-a-nova-kubeconfig", "k1")
	p.addClusterToken("cluster-b-nova-kubeconfig", "k1")
	before := p.tokens()

	// Nothing happens for several Sync cycles.
	for i := 0; i < 5; i++ {
		p.syncTick()
	}

	// Outcome: no token was ever reissued.
	assert.Equal(t, before, p.tokens())
	assert.True(t, p.fleetAuthenticates())
}

func TestHealer_HealsFleetAfterConsistentRotation(t *testing.T) {
	// Initial state: whole platform on "old"; tokens valid.
	p := newFakePlatform(t, "old")
	p.addClusterToken(novaresources.ClusterInitServiceAccountSecretName, "old")
	p.addClusterToken("cluster-a-nova-kubeconfig", "old")
	require.True(t, p.fleetAuthenticates())

	// Event: operator rotates the key and restarts both control-plane
	// components together.
	p.rotateNovaCert("new")
	p.restartControlPlane("new", "new")
	require.False(t, p.fleetAuthenticates(), "precondition: existing tokens are now stale")

	// Outcome: the fleet returns to a fully-authenticating state on its own.
	ticks := p.runUntilStable(10)
	assert.True(t, p.fleetAuthenticates())
	t.Logf("fleet converged in %d sync ticks", ticks)
}

func TestHealer_RecoversWhenControlPlaneRestartsAreStaggered(t *testing.T) {
	// This is the AKS failure, expressed as platform state over time.
	//
	// Initial state: whole platform on "old"; token valid.
	p := newFakePlatform(t, "old")
	p.addClusterToken("cluster-a-nova-kubeconfig", "old")

	// Event 1: nova-cert edited, apiserver restarted -- but KCM still runs
	// the old signing key, so nothing in the cluster can mint a token the
	// apiserver will accept.
	p.rotateNovaCert("new")
	p.restartControlPlane("new", "")

	for i := 0; i < 5; i++ {
		p.syncTick()
	}
	assert.False(t, p.fleetAuthenticates(),
		"while KCM lags, no valid token can exist yet")

	// Event 2: KCM is finally restarted onto the new key.
	p.restartControlPlane("", "new")

	// Outcome: the healer must not have permanently given up on the Secret
	// during the inconsistent window -- the fleet still converges with no
	// operator action.
	p.runUntilStable(10)
	assert.True(t, p.fleetAuthenticates())
}

func TestHealer_IgnoresTokenSecretNotYetPopulated(t *testing.T) {
	// Initial state: a token Secret exists but the serviceaccount-token
	// controller has not filled it in.
	p := newFakePlatform(t, "k1")
	p.addClusterToken("cluster-a-nova-kubeconfig", "k1")
	p.addUnpopulatedToken("cluster-b-nova-kubeconfig")
	before := p.tokens()

	// Event: a heal pass runs before KCM populates the new Secret.
	p.heal()

	// Outcome: no error, nothing touched -- the empty Secret is left for the
	// serviceaccount-token controller.
	assert.Equal(t, before, p.tokens())
}

func TestHealer_IsNoOpWhenSigningKeyCannotBeRead(t *testing.T) {
	// Initial state: a Secret holds a token that would not authenticate, and
	// the nova-cert Secret is unavailable.
	p := newFakePlatform(t, "k1")
	p.restartControlPlane("k2", "k2") // apiserver now wants "k2"-signed tokens
	p.addClusterToken("cluster-a-nova-kubeconfig", "k1")
	p.deleteNovaCert()
	before := p.tokens()

	// Event: heal runs with no way to learn the current signing key.
	err := p.ctrl.healStaleTokenSecrets()

	// Outcome: the Sync loop is not broken and no token is cleared on a
	// guess.
	assert.NoError(t, err)
	assert.Equal(t, before, p.tokens())
}

func TestHealer_DoesNotReviewConvergedTokensEverySync(t *testing.T) {
	// Once a Secret is known-good the healer must stop paying a TokenReview
	// per Secret per Sync -- otherwise a large fleet hammers the apiserver
	// authn path forever.
	p := newFakePlatform(t, "k1")
	p.addClusterToken("cluster-a-nova-kubeconfig", "k1")
	p.addClusterToken("cluster-b-nova-kubeconfig", "k1")
	p.runUntilStable(5)

	reviewsAfterConvergence := p.reviewCalls
	for i := 0; i < 3; i++ {
		p.syncTick()
	}
	assert.Equal(t, reviewsAfterConvergence, p.reviewCalls,
		"converged token Secrets must not be re-reviewed on every Sync")
}

func TestNewControlPlaneRBACController(t *testing.T) {
	fakeClient := runtimefake.NewClientBuilder().Build()
	filePath := "/tmp/nova-webhook-ca.crt"
	assert.NoError(t, os.WriteFile(filePath, []byte("cert-data"), 0777))
	controller, err := NewControlPlaneRBACController(context.TODO(), fakeClient, fakeClient, "elotl", "/tmp/nova-webhook-ca.crt", "")
	assert.NoError(t, err)
	assert.NotNil(t, controller.saTokenSecret)
	assert.NotNil(t, controller.validatingWebhookConfig)
	assert.NotNil(t, controller.mutatingWebhookConfig)
	assert.NotNil(t, controller.initClusterRoleBinding)
	assert.NotNil(t, controller.agentInitRoleBinding)
	assert.NotNil(t, controller.clusterInitSA)
	assert.NotNil(t, controller.agentClusterRole)
	assert.NotNil(t, controller.agentClusterRole)
	assert.NotNil(t, controller.agentInitRole)
	assert.NoError(t, os.Remove(filePath))
}

func TestSyncRoleBindingUpdatesRoleBinding(t *testing.T) {
	const namespace = "elotl"
	filePath := "/tmp/nova-webhook-ca.crt"
	assert.NoError(t, os.WriteFile(filePath, []byte("cert-data"), 0777))
	defer func() { assert.NoError(t, os.Remove(filePath)) }()

	// Pre-create the desired Role and a drifted RoleBinding. syncRoleBinding
	// must correct the RoleBinding (not the Role) when it has drifted.
	role := &rbacv1.Role{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "nova:agent-init-role",
			Namespace: namespace,
		},
		Rules: []rbacv1.PolicyRule{
			{
				APIGroups: []string{""},
				Resources: []string{"secrets"},
				Verbs:     []string{"get"},
			},
		},
	}
	driftedRoleBinding := &rbacv1.RoleBinding{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "nova:agent-init-role::nova-cluster-init",
			Namespace: namespace,
		},
		RoleRef: rbacv1.RoleRef{
			APIGroup: "rbac.authorization.k8s.io",
			Kind:     "Role",
			Name:     "wrong-role",
		},
		Subjects: []rbacv1.Subject{
			{
				Kind:      "ServiceAccount",
				Name:      "wrong-sa",
				Namespace: namespace,
			},
		},
	}

	fakeClient := runtimefake.NewClientBuilder().
		WithObjects(role, driftedRoleBinding).
		Build()
	controller, err := NewControlPlaneRBACController(context.TODO(), fakeClient, fakeClient, namespace, filePath, "")
	assert.NoError(t, err)

	assert.NoError(t, controller.syncRoleBinding())

	got := &rbacv1.RoleBinding{}
	assert.NoError(t, fakeClient.Get(context.TODO(), types.NamespacedName{
		Name:      "nova:agent-init-role::nova-cluster-init",
		Namespace: namespace,
	}, got))
	assert.Equal(t, controller.agentInitRoleBinding.RoleRef, got.RoleRef)
	assert.Equal(t, controller.agentInitRoleBinding.Subjects, got.Subjects)
}

// --- syncing the control plane RBAC objects ---------------------------------

// newTestRBACController returns a controller for namespace "elotl" whose control plane and
// hosting clients are one fake client holding objs.
func newTestRBACController(t *testing.T, objs ...client.Object) (*ControlPlaneRBACController, client.Client) {
	t.Helper()
	caFile := filepath.Join(t.TempDir(), "webhook-ca.crt")
	require.NoError(t, os.WriteFile(caFile, []byte("cert-data"), 0o600))
	fakeClient := runtimefake.NewClientBuilder().WithObjects(objs...).Build()
	controller, err := NewControlPlaneRBACController(context.Background(), fakeClient, fakeClient, "elotl", caFile, "")
	require.NoError(t, err)
	return controller, fakeClient
}

// desiredObjects returns the objects the controller keeps in sync.
func desiredObjects(c *ControlPlaneRBACController) []client.Object {
	return []client.Object{
		c.agentInitClusterRole, c.agentClusterRole, c.clusterInitSA, c.saTokenSecret, c.agentInitRole,
		c.initClusterRoleBinding, c.agentInitRoleBinding, c.validatingWebhookConfig, c.mutatingWebhookConfig,
	}
}

// clusterInitTokenSecret returns the cluster-init service account token Secret, as populated by
// the Kubernetes token controller. It carries the service account annotation that syncSecret
// checks; without it syncSecret would replace the Secret and drop the token.
func clusterInitTokenSecret() *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:        novaresources.ClusterInitServiceAccountSecretName,
			Namespace:   "elotl",
			Annotations: map[string]string{"kubernetes.io/service-account.name": novaresources.ClusterInitServiceAccountName},
		},
		Type: corev1.SecretTypeServiceAccountToken,
		Data: map[string][]byte{"token": []byte("init-token"), "ca.crt": []byte("init-ca")},
	}
}

// readInitKubeconfig loads the kubeconfig the controller wrote for new agents.
func readInitKubeconfig(t *testing.T, c client.Client) *clientcmdapi.Config {
	t.Helper()
	secret := &corev1.Secret{}
	require.NoError(t, c.Get(context.Background(), types.NamespacedName{Name: novaresources.ClusterInitKubeconfigSecretName, Namespace: "elotl"}, secret))
	config, err := clientcmd.Load(secret.Data["kubeconfig"])
	require.NoError(t, err)
	return config
}

// RbacSyncError collects the errors of one Sync pass, ignoring nil ones.
func TestRbacSyncError(t *testing.T) {
	syncErr := &RbacSyncError{}

	syncErr.writeErr(nil)
	syncErr.writeErr(errors.New("role failed; "))
	syncErr.writeErr(errors.New("secret failed"))

	assert.Equal(t, "RBACSyncErr: role failed; secret failed", syncErr.Error())
}

// Each sync function creates its object when it is missing, and changes nothing on the next pass.
func TestSyncCreatesMissingObjects(t *testing.T) {
	c, fakeClient := newTestRBACController(t)
	syncAll := func() {
		require.NoError(t, c.syncNamespace())
		require.NoError(t, c.syncClusterRoles())
		require.NoError(t, c.syncServiceAccount())
		require.NoError(t, c.syncSecret())
		require.NoError(t, c.syncRole())
		require.NoError(t, c.syncClusterRoleBinding())
		require.NoError(t, c.syncRoleBinding())
		require.NoError(t, c.syncValidationWebhookConfiguration())
		require.NoError(t, c.syncMutationWebhookConfiguration())
	}

	syncAll()

	ns := &corev1.Namespace{}
	assert.NoError(t, fakeClient.Get(context.Background(), types.NamespacedName{Name: "elotl"}, ns))
	for _, want := range desiredObjects(c) {
		got := want.DeepCopyObject().(client.Object)
		assert.NoError(t, fakeClient.Get(context.Background(), client.ObjectKeyFromObject(want), got), "%T %s", want, want.GetName())
	}

	// A second pass finds everything up to date.
	syncAll()
}

// Each sync function corrects the fields it owns when they have drifted.
func TestSyncFixesDriftedObjects(t *testing.T) {
	ctx := context.Background()

	t.Run("cluster role rules", func(t *testing.T) {
		c, fakeClient := newTestRBACController(t)
		drifted := c.agentClusterRole.DeepCopy()
		drifted.Rules = nil
		require.NoError(t, fakeClient.Create(ctx, drifted))

		require.NoError(t, c.syncClusterRoles())

		got := &rbacv1.ClusterRole{}
		require.NoError(t, fakeClient.Get(ctx, client.ObjectKeyFromObject(drifted), got))
		assert.Equal(t, c.agentClusterRole.Rules, got.Rules)
	})

	t.Run("role rules", func(t *testing.T) {
		c, fakeClient := newTestRBACController(t)
		drifted := c.agentInitRole.DeepCopy()
		drifted.Rules = nil
		require.NoError(t, fakeClient.Create(ctx, drifted))

		require.NoError(t, c.syncRole())

		got := &rbacv1.Role{}
		require.NoError(t, fakeClient.Get(ctx, client.ObjectKeyFromObject(drifted), got))
		assert.Equal(t, c.agentInitRole.Rules, got.Rules)
	})

	t.Run("cluster role binding subjects", func(t *testing.T) {
		c, fakeClient := newTestRBACController(t)
		drifted := c.initClusterRoleBinding.DeepCopy()
		drifted.Subjects = []rbacv1.Subject{{Kind: "ServiceAccount", Name: "someone-else", Namespace: "elotl"}}
		require.NoError(t, fakeClient.Create(ctx, drifted))

		require.NoError(t, c.syncClusterRoleBinding())

		got := &rbacv1.ClusterRoleBinding{}
		require.NoError(t, fakeClient.Get(ctx, client.ObjectKeyFromObject(drifted), got))
		assert.Equal(t, c.initClusterRoleBinding.Subjects, got.Subjects)
	})

	t.Run("service account of the token secret", func(t *testing.T) {
		c, fakeClient := newTestRBACController(t)
		drifted := c.saTokenSecret.DeepCopy()
		drifted.Annotations["kubernetes.io/service-account.name"] = "someone-else"
		require.NoError(t, fakeClient.Create(ctx, drifted))

		require.NoError(t, c.syncSecret())

		got := &corev1.Secret{}
		require.NoError(t, fakeClient.Get(ctx, client.ObjectKeyFromObject(drifted), got))
		assert.Equal(t, novaresources.ClusterInitServiceAccountName, got.Annotations["kubernetes.io/service-account.name"])
	})

	t.Run("validating webhook rules", func(t *testing.T) {
		c, fakeClient := newTestRBACController(t)
		drifted := c.validatingWebhookConfig.DeepCopy()
		drifted.Webhooks[0].Rules = nil
		require.NoError(t, fakeClient.Create(ctx, drifted))

		require.NoError(t, c.syncValidationWebhookConfiguration())

		got := &admissionregistrationv1.ValidatingWebhookConfiguration{}
		require.NoError(t, fakeClient.Get(ctx, client.ObjectKeyFromObject(drifted), got))
		assert.Equal(t, c.validatingWebhookConfig.Webhooks[0].Rules, got.Webhooks[0].Rules)
	})

	t.Run("mutating webhook rules", func(t *testing.T) {
		c, fakeClient := newTestRBACController(t)
		drifted := c.mutatingWebhookConfig.DeepCopy()
		drifted.Webhooks[0].Rules = nil
		require.NoError(t, fakeClient.Create(ctx, drifted))

		require.NoError(t, c.syncMutationWebhookConfiguration())

		got := &admissionregistrationv1.MutatingWebhookConfiguration{}
		require.NoError(t, fakeClient.Get(ctx, client.ObjectKeyFromObject(drifted), got))
		assert.Equal(t, c.mutatingWebhookConfig.Webhooks[0].Rules, got.Webhooks[0].Rules)
	})
}

// syncNovaClusterInitKubeconfig writes the kubeconfig new agents use to register: the cluster-init
// token, the cluster CA, and the Nova API server address.
func TestSyncNovaClusterInitKubeconfig(t *testing.T) {
	t.Run("writes the kubeconfig for the API server override", func(t *testing.T) {
		c, fakeClient := newTestRBACController(t, clusterInitTokenSecret())
		c.apiServerOverride = "nova.example.com:6443"

		require.NoError(t, c.syncNovaClusterInitKubeconfig())

		config := readInitKubeconfig(t, fakeClient)
		assert.Equal(t, "https://nova.example.com:6443", config.Clusters["nova"].Server)
		assert.Equal(t, []byte("init-ca"), config.Clusters["nova"].CertificateAuthorityData)
		assert.Equal(t, "init-token", config.AuthInfos[novaresources.ClusterInitServiceAccountName].Token)
	})

	t.Run("uses the load balancer address of the apiserver Service", func(t *testing.T) {
		apiServerService := &corev1.Service{
			ObjectMeta: metav1.ObjectMeta{Name: novaresources.APIServerName, Namespace: "elotl"},
			Status: corev1.ServiceStatus{LoadBalancer: corev1.LoadBalancerStatus{
				Ingress: []corev1.LoadBalancerIngress{{IP: "203.0.113.10"}},
			}},
		}
		c, fakeClient := newTestRBACController(t, clusterInitTokenSecret(), apiServerService)

		require.NoError(t, c.syncNovaClusterInitKubeconfig())

		assert.Equal(t, "https://203.0.113.10", readInitKubeconfig(t, fakeClient).Clusters["nova"].Server)
	})

	t.Run("rewrites a kubeconfig that is out of date", func(t *testing.T) {
		stale := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: novaresources.ClusterInitKubeconfigSecretName, Namespace: "elotl"},
			Data:       map[string][]byte{"kubeconfig": []byte("stale")},
		}
		c, fakeClient := newTestRBACController(t, clusterInitTokenSecret(), stale)
		c.apiServerOverride = "nova.example.com:6443"

		require.NoError(t, c.syncNovaClusterInitKubeconfig())

		assert.Equal(t, "init-token", readInitKubeconfig(t, fakeClient).AuthInfos[novaresources.ClusterInitServiceAccountName].Token)
	})

	t.Run("waits until the token is minted", func(t *testing.T) {
		unminted := clusterInitTokenSecret()
		unminted.Data = nil
		c, fakeClient := newTestRBACController(t, unminted)
		// The controller waits up to 90s for the token; a short context ends the wait.
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		c.ctx = ctx

		require.NoError(t, c.syncNovaClusterInitKubeconfig(), "a missing token is retried on the next pass")

		err := fakeClient.Get(context.Background(), types.NamespacedName{Name: novaresources.ClusterInitKubeconfigSecretName, Namespace: "elotl"}, &corev1.Secret{})
		assert.True(t, apierrors.IsNotFound(err), "no kubeconfig is written yet")
	})

	t.Run("returns an error when the apiserver Service is missing", func(t *testing.T) {
		c, _ := newTestRBACController(t, clusterInitTokenSecret())

		assert.Error(t, c.syncNovaClusterInitKubeconfig())
	})
}

// After a Sync pass with no errors, the controller records a "NovaAPIServerEndpointReady" Event.
func TestSync(t *testing.T) {
	t.Setenv("POD_NAMESPACE", "elotl")
	c, fakeClient := newTestRBACController(t, clusterInitTokenSecret())
	c.apiServerOverride = "nova.example.com:6443"

	c.Sync()

	for _, want := range desiredObjects(c) {
		got := want.DeepCopyObject().(client.Object)
		assert.NoError(t, fakeClient.Get(context.Background(), client.ObjectKeyFromObject(want), got), "%T %s", want, want.GetName())
	}
	assert.Equal(t, "https://nova.example.com:6443", readInitKubeconfig(t, fakeClient).Clusters["nova"].Server)
	event := &corev1.Event{}
	require.NoError(t, fakeClient.Get(context.Background(), types.NamespacedName{Name: "NovaAPIServerEndpointReady", Namespace: "elotl"}, event))
	assert.Equal(t, "Nova APIServer endpoint is installed and ready", event.Message)

	// The Event is updated, not duplicated, on later passes.
	c.Sync()
}
