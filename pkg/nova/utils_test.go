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
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest/fake"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	runtimefake "sigs.k8s.io/controller-runtime/pkg/client/fake"

	novaresources "github.com/elotl-nova/elotl-nova/pkg/nova/resources"
)

// stripKlogPrefix removes the klog header (timestamp, pid, file:line)
// from the output, returning just the logged message.
func stripKlogPrefix(output string) string {
	idx := strings.Index(output, "] ")
	if idx < 0 {
		return output
	}
	return output[idx+2:]
}

func TestControlPlanePreFlightCheck(t *testing.T) {
	cases := []struct {
		name             string
		failExpected     bool
		createClient     func(ctx context.Context, t *testing.T) client.WithWatch
		createRESTClient func() *http.Client
		logOutputCheck   func(t *testing.T, output *bytes.Buffer)
	}{
		{
			name:         "all checks failed",
			failExpected: true,
			createClient: func(ctx context.Context, t *testing.T) client.WithWatch {
				return runtimefake.NewClientBuilder().Build()
			},
			createRESTClient: func() *http.Client {
				return fake.CreateHTTPClient(func(request *http.Request) (*http.Response, error) {
					return nil, errors.New("CRD not found")
				})
			},
			logOutputCheck: func(t *testing.T, output *bytes.Buffer) {
				assert.Equal(
					t,
					`PreFlight checks failed: cannot find required object in the Nova Control Plane: elotl/nova-cluster-init serviceaccounts "nova-cluster-init" not found; cannot find required object in the Nova Control Plane: elotl/nova:agent-init-role clusterroles.rbac.authorization.k8s.io "nova:agent-init-role" not found; cannot find required object in the Nova Control Plane: elotl/nova:agent-role clusterroles.rbac.authorization.k8s.io "nova:agent-role" not found; cannot find required object in the Nova Control Plane: elotl/nova:agent-init-role roles.rbac.authorization.k8s.io "nova:agent-init-role" not found; cannot find required object in the Nova Control Plane: elotl/nova:agent-init-role::nova-cluster-init clusterrolebindings.rbac.authorization.k8s.io "nova:agent-init-role::nova-cluster-init" not found; cannot find required object in the Nova Control Plane: elotl/nova:agent-init-role::nova-cluster-init rolebindings.rbac.authorization.k8s.io "nova:agent-init-role::nova-cluster-init" not found; cannot find required object in the Nova Control Plane: elotl/nova-cluster-init-kubeconfig secrets "nova-cluster-init-kubeconfig" not found; cannot find required object in the Nova Control Plane: elotl/nova-cluster-init-novatoken secrets "nova-cluster-init-novatoken" not found; cannot find required object in the Nova Control Plane: elotl/nova-validation-config validatingwebhookconfigurations.admissionregistration.k8s.io "nova-validation-config" not found; required CRD not installed in the Nova Control Plane: Get "https://localhost/apis/cluster.elotl.co/v1alpha1/clusters": Get "https://localhost/apis/cluster.elotl.co/v1alpha1/clusters": CRD not found; required CRD not installed in the Nova Control Plane: Get "https://localhost/apis/policy.elotl.co/v1alpha1/schedulegroups": Get "https://localhost/apis/policy.elotl.co/v1alpha1/schedulegroups": CRD not found; required CRD not installed in the Nova Control Plane: Get "https://localhost/apis/policy.elotl.co/v1alpha1/schedulepolicies": Get "https://localhost/apis/policy.elotl.co/v1alpha1/schedulepolicies": CRD not found; required CRD not installed in the Nova Control Plane: Get "https://localhost/apis/recovery.elotl.co/v1alpha1/recoveryplans": Get "https://localhost/apis/recovery.elotl.co/v1alpha1/recoveryplans": CRD not found; required CRD not installed in the Nova Control Plane: Get "https://localhost/apis/recovery.elotl.co/v1alpha1/recoveryruns": Get "https://localhost/apis/recovery.elotl.co/v1alpha1/recoveryruns": CRD not found; required CRD not installed in the Nova Control Plane: Get "https://localhost/apis/recovery.elotl.co/v1alpha1/receivedalerts": Get "https://localhost/apis/recovery.elotl.co/v1alpha1/receivedalerts": CRD not found`+crdHint,
					stripKlogPrefix(output.String()),
				)
			},
		},
		{
			name:         "rbac checks failed",
			failExpected: true,
			createClient: func(ctx context.Context, t *testing.T) client.WithWatch {
				return runtimefake.NewClientBuilder().Build()
			},
			createRESTClient: func() *http.Client {
				return fake.CreateHTTPClient(func(request *http.Request) (*http.Response, error) {
					resp := &http.Response{
						StatusCode: http.StatusOK,
						Body:       io.NopCloser(strings.NewReader("")),
					}
					return resp, nil
				})
			},
			logOutputCheck: func(t *testing.T, output *bytes.Buffer) {
				assert.Equal(
					t,
					`PreFlight checks failed: cannot find required object in the Nova Control Plane: elotl/nova-cluster-init serviceaccounts "nova-cluster-init" not found; cannot find required object in the Nova Control Plane: elotl/nova:agent-init-role clusterroles.rbac.authorization.k8s.io "nova:agent-init-role" not found; cannot find required object in the Nova Control Plane: elotl/nova:agent-role clusterroles.rbac.authorization.k8s.io "nova:agent-role" not found; cannot find required object in the Nova Control Plane: elotl/nova:agent-init-role roles.rbac.authorization.k8s.io "nova:agent-init-role" not found; cannot find required object in the Nova Control Plane: elotl/nova:agent-init-role::nova-cluster-init clusterrolebindings.rbac.authorization.k8s.io "nova:agent-init-role::nova-cluster-init" not found; cannot find required object in the Nova Control Plane: elotl/nova:agent-init-role::nova-cluster-init rolebindings.rbac.authorization.k8s.io "nova:agent-init-role::nova-cluster-init" not found; cannot find required object in the Nova Control Plane: elotl/nova-cluster-init-kubeconfig secrets "nova-cluster-init-kubeconfig" not found; cannot find required object in the Nova Control Plane: elotl/nova-cluster-init-novatoken secrets "nova-cluster-init-novatoken" not found; cannot find required object in the Nova Control Plane: elotl/nova-validation-config validatingwebhookconfigurations.admissionregistration.k8s.io "nova-validation-config" not found`+"\n",
					stripKlogPrefix(output.String()),
				)
			},
		},
		{
			name:         "crd checks failed",
			failExpected: true,
			createClient: func(ctx context.Context, t *testing.T) client.WithWatch {
				requiredObjs := []client.Object{
					&corev1.ServiceAccount{
						TypeMeta:   v1.TypeMeta{APIVersion: "/v1", Kind: "ServiceAccount"},
						ObjectMeta: v1.ObjectMeta{Name: novaresources.ClusterInitServiceAccountName},
					},
					&rbacv1.ClusterRole{
						TypeMeta:   v1.TypeMeta{APIVersion: "rbac.authorization.k8s.io/v1", Kind: "ClusterRole"},
						ObjectMeta: v1.ObjectMeta{Name: novaresources.NovaAgentInitName},
					},
					&rbacv1.ClusterRole{
						TypeMeta:   v1.TypeMeta{APIVersion: "rbac.authorization.k8s.io/v1", Kind: "ClusterRole"},
						ObjectMeta: v1.ObjectMeta{Name: AgentClusterRoleNameInControlPlane},
					},
					&rbacv1.Role{
						TypeMeta:   v1.TypeMeta{APIVersion: "rbac.authorization.k8s.io/v1", Kind: "Role"},
						ObjectMeta: v1.ObjectMeta{Name: novaresources.NovaAgentInitName},
					},

					&rbacv1.ClusterRoleBinding{
						TypeMeta:   v1.TypeMeta{APIVersion: "rbac.authorization.k8s.io/v1", Kind: "ClusterRoleBinding"},
						ObjectMeta: v1.ObjectMeta{Name: novaresources.ClusterInitClusterRoleBindingName},
					},
					&rbacv1.RoleBinding{
						TypeMeta:   v1.TypeMeta{APIVersion: "rbac.authorization.k8s.io/v1", Kind: "RoleBinding"},
						ObjectMeta: v1.ObjectMeta{Name: novaresources.ClusterInitRoleBindingName},
					},

					&corev1.Secret{
						TypeMeta:   v1.TypeMeta{APIVersion: "/v1", Kind: "Secret"},
						ObjectMeta: v1.ObjectMeta{Name: novaresources.ClusterInitKubeconfigSecretName},
					},
					&corev1.Secret{
						TypeMeta:   v1.TypeMeta{APIVersion: "/v1", Kind: "Secret"},
						ObjectMeta: v1.ObjectMeta{Name: novaresources.ClusterInitServiceAccountSecretName},
					},

					&admissionregistrationv1.ValidatingWebhookConfiguration{
						TypeMeta:   v1.TypeMeta{APIVersion: "admissionregistration.k8s.io/v1", Kind: "ValidatingWebhookConfiguration"},
						ObjectMeta: v1.ObjectMeta{Name: novaresources.ValidatingWebhookConfigName},
					},
				}
				fakeClient := runtimefake.NewClientBuilder().Build()
				for _, obj := range requiredObjs {
					obj.SetNamespace("elotl")
					assert.NoError(t, fakeClient.Create(ctx, obj))
				}
				return fakeClient
			},
			createRESTClient: func() *http.Client {
				return fake.CreateHTTPClient(func(request *http.Request) (*http.Response, error) {
					return nil, errors.New("CRD not found")
				})
			},
			logOutputCheck: func(t *testing.T, output *bytes.Buffer) {
				assert.Equal(
					t,
					`PreFlight checks failed: required CRD not installed in the Nova Control Plane: Get "https://localhost/apis/cluster.elotl.co/v1alpha1/clusters": Get "https://localhost/apis/cluster.elotl.co/v1alpha1/clusters": CRD not found; required CRD not installed in the Nova Control Plane: Get "https://localhost/apis/policy.elotl.co/v1alpha1/schedulegroups": Get "https://localhost/apis/policy.elotl.co/v1alpha1/schedulegroups": CRD not found; required CRD not installed in the Nova Control Plane: Get "https://localhost/apis/policy.elotl.co/v1alpha1/schedulepolicies": Get "https://localhost/apis/policy.elotl.co/v1alpha1/schedulepolicies": CRD not found; required CRD not installed in the Nova Control Plane: Get "https://localhost/apis/recovery.elotl.co/v1alpha1/recoveryplans": Get "https://localhost/apis/recovery.elotl.co/v1alpha1/recoveryplans": CRD not found; required CRD not installed in the Nova Control Plane: Get "https://localhost/apis/recovery.elotl.co/v1alpha1/recoveryruns": Get "https://localhost/apis/recovery.elotl.co/v1alpha1/recoveryruns": CRD not found; required CRD not installed in the Nova Control Plane: Get "https://localhost/apis/recovery.elotl.co/v1alpha1/receivedalerts": Get "https://localhost/apis/recovery.elotl.co/v1alpha1/receivedalerts": CRD not found`+crdHint,
					stripKlogPrefix(output.String()),
				)
			},
		},
		{
			name:         "all good",
			failExpected: false,
			createClient: func(ctx context.Context, t *testing.T) client.WithWatch {
				requiredObjs := []client.Object{
					&corev1.ServiceAccount{
						TypeMeta:   v1.TypeMeta{APIVersion: "/v1", Kind: "ServiceAccount"},
						ObjectMeta: v1.ObjectMeta{Name: novaresources.ClusterInitServiceAccountName},
					},
					&rbacv1.ClusterRole{
						TypeMeta:   v1.TypeMeta{APIVersion: "rbac.authorization.k8s.io/v1", Kind: "ClusterRole"},
						ObjectMeta: v1.ObjectMeta{Name: novaresources.NovaAgentInitName},
					},
					&rbacv1.ClusterRole{
						TypeMeta:   v1.TypeMeta{APIVersion: "rbac.authorization.k8s.io/v1", Kind: "ClusterRole"},
						ObjectMeta: v1.ObjectMeta{Name: AgentClusterRoleNameInControlPlane},
					},
					&rbacv1.Role{
						TypeMeta:   v1.TypeMeta{APIVersion: "rbac.authorization.k8s.io/v1", Kind: "Role"},
						ObjectMeta: v1.ObjectMeta{Name: novaresources.NovaAgentInitName},
					},

					&rbacv1.ClusterRoleBinding{
						TypeMeta:   v1.TypeMeta{APIVersion: "rbac.authorization.k8s.io/v1", Kind: "ClusterRoleBinding"},
						ObjectMeta: v1.ObjectMeta{Name: novaresources.ClusterInitClusterRoleBindingName},
					},
					&rbacv1.RoleBinding{
						TypeMeta:   v1.TypeMeta{APIVersion: "rbac.authorization.k8s.io/v1", Kind: "RoleBinding"},
						ObjectMeta: v1.ObjectMeta{Name: novaresources.ClusterInitRoleBindingName},
					},

					&corev1.Secret{
						TypeMeta:   v1.TypeMeta{APIVersion: "/v1", Kind: "Secret"},
						ObjectMeta: v1.ObjectMeta{Name: novaresources.ClusterInitKubeconfigSecretName},
					},
					&corev1.Secret{
						TypeMeta:   v1.TypeMeta{APIVersion: "/v1", Kind: "Secret"},
						ObjectMeta: v1.ObjectMeta{Name: novaresources.ClusterInitServiceAccountSecretName},
					},

					&admissionregistrationv1.ValidatingWebhookConfiguration{
						TypeMeta:   v1.TypeMeta{APIVersion: "admissionregistration.k8s.io/v1", Kind: "ValidatingWebhookConfiguration"},
						ObjectMeta: v1.ObjectMeta{Name: novaresources.ValidatingWebhookConfigName},
					},
				}
				fakeClient := runtimefake.NewClientBuilder().Build()
				for _, obj := range requiredObjs {
					obj.SetNamespace("elotl")
					assert.NoError(t, fakeClient.Create(ctx, obj))
				}
				return fakeClient
			},
			createRESTClient: func() *http.Client {
				return fake.CreateHTTPClient(func(request *http.Request) (*http.Response, error) {
					resp := &http.Response{
						StatusCode: http.StatusOK,
						Body:       io.NopCloser(strings.NewReader("")),
					}
					return resp, nil
				})
			},
			logOutputCheck: func(t *testing.T, output *bytes.Buffer) {
				assert.Equal(
					t,
					"Preflight check succeeded: Nova Control Plane is configured and ready.\n",
					stripKlogPrefix(output.String()),
				)
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.TODO())
			defer cancel()
			var output bytes.Buffer
			fakeClientSet := &fake.RESTClient{
				Client: tc.createRESTClient(),
			}
			klog.SetOutput(&output)
			klog.LogToStderr(false)
			assert.Equal(t, tc.failExpected, ControlPlanePreFlightCheck(
				ctx,
				tc.createClient(ctx, t),
				fakeClientSet,
				"elotl",
				AgentClusterRoleNameInControlPlane,
				cancel,
			))
			tc.logOutputCheck(t, &output)
		})
	}
}
