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

	"github.com/stretchr/testify/assert"
	corev1 "k8s.io/api/core/v1"
	v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
)

func TestGetKubeConfigOutput(t *testing.T) {
	ctx := context.TODO()

	defaultSecretData := map[string][]byte{
		caCrtKey:              []byte("ca-crt-data"),
		apiserverClientKey:    []byte("apiserver-client-key-data"),
		apiserverClientCrtKey: []byte("apiserver-client-crt-key-data"),
	}
	defaultIngress := []corev1.LoadBalancerIngress{{IP: "172.255.200"}}

	createNovaCert := func(c kubernetes.Interface, data map[string][]byte) error {
		_, err := c.CoreV1().Secrets("elotl").Create(ctx, &corev1.Secret{
			ObjectMeta: v1.ObjectMeta{Name: "nova-cert"},
			Data:       data,
		}, v1.CreateOptions{})
		return err
	}

	createApiServerService := func(c kubernetes.Interface, ings []corev1.LoadBalancerIngress) error {
		_, err := c.CoreV1().Services("elotl").Create(ctx, &corev1.Service{
			ObjectMeta: v1.ObjectMeta{
				Name:      "apiserver",
				Namespace: "elotl",
				Labels:    map[string]string{"component": "apiserver"},
			},
			Spec: corev1.ServiceSpec{
				Ports: []corev1.ServicePort{
					{
						Name: "apiserver",
						Port: 6443,
					},
				},
				Selector: map[string]string{"component": "apiserver"},
				Type:     corev1.ServiceTypeLoadBalancer,
			},
			Status: corev1.ServiceStatus{
				LoadBalancer: corev1.LoadBalancerStatus{
					Ingress: ings,
				},
			},
		}, v1.CreateOptions{})
		return err
	}

	cases := []struct {
		name                  string
		createNeededResources func(ctx context.Context, t *testing.T, c kubernetes.Interface)
		expectedOutput        string
		checkErr              func(t *testing.T, err error)
	}{
		{
			name: "happy path",
			createNeededResources: func(ctx context.Context, t *testing.T, c kubernetes.Interface) {
				assert.NoError(t, createApiServerService(c, defaultIngress))
				assert.NoError(t, createNovaCert(c, defaultSecretData))
			},
			checkErr: func(t *testing.T, err error) {
				assert.NoError(t, err)
			},
			expectedOutput: `
# generated from elotl/nova-cert secret, resource-version:  uid: 
apiVersion: v1
clusters:
  - cluster:
      certificate-authority-data: "Y2EtY3J0LWRhdGE="
      server: "https://172.255.200"
    name: nova
contexts:
  - context:
      cluster: nova
      user: nova-admin
    name: nova
current-context: nova
kind: Config
preferences: {}
users:
  - name: nova-admin
    user:
      client-certificate-data: "YXBpc2VydmVyLWNsaWVudC1jcnQta2V5LWRhdGE="
      client-key-data: "YXBpc2VydmVyLWNsaWVudC1rZXktZGF0YQ=="
`,
		},
		{
			name: "happy path #2",
			createNeededResources: func(ctx context.Context, t *testing.T, c kubernetes.Interface) {
				assert.NoError(t, createApiServerService(c, defaultIngress))
				assert.NoError(t, createNovaCert(c, defaultSecretData))
			},
			checkErr: func(t *testing.T, err error) {
				assert.NoError(t, err)
			},
			expectedOutput: `
# generated from elotl/nova-cert secret, resource-version:  uid: 
apiVersion: v1
clusters:
  - cluster:
      certificate-authority-data: "Y2EtY3J0LWRhdGE="
      server: "https://172.255.200"
    name: nova
contexts:
  - context:
      cluster: nova
      user: nova-admin
    name: nova
current-context: nova
kind: Config
preferences: {}
users:
  - name: nova-admin
    user:
      client-certificate-data: "YXBpc2VydmVyLWNsaWVudC1jcnQta2V5LWRhdGE="
      client-key-data: "YXBpc2VydmVyLWNsaWVudC1rZXktZGF0YQ=="
`,
		},
		{
			name: "error path #1",
			createNeededResources: func(ctx context.Context, t *testing.T, c kubernetes.Interface) {
				assert.NoError(t, createApiServerService(c, defaultIngress))
			},
			checkErr: func(t *testing.T, err error) {
				assert.Error(t, err)
				assert.Equal(t, `secrets "nova-cert" not found`, err.Error())
			},
			expectedOutput: "",
		},
		{
			name: "error path #2",
			createNeededResources: func(ctx context.Context, t *testing.T, c kubernetes.Interface) {
				assert.NoError(t, createNovaCert(c, nil))
			},
			checkErr: func(t *testing.T, err error) {
				assert.Error(t, err)
				assert.Equal(t, `secret elotl/nova-cert is misformatted (expected ca.crt, apiserver-client.crt & apiserver-client.key in .Data)`, err.Error())
			},
			expectedOutput: "",
		},
		{
			name: "error path #3",
			createNeededResources: func(ctx context.Context, t *testing.T, c kubernetes.Interface) {
				assert.NoError(t, createNovaCert(c, defaultSecretData))
			},
			checkErr: func(t *testing.T, err error) {
				assert.Error(t, err)
				assert.Equal(t, "cannot find apiserver in elotl namespace with component=apiserver label selector", err.Error())
			},
			expectedOutput: "",
		},
		{
			name: "error path #4",
			createNeededResources: func(ctx context.Context, t *testing.T, c kubernetes.Interface) {
				assert.NoError(t, createNovaCert(c, defaultSecretData))
				assert.NoError(t, createApiServerService(c, []corev1.LoadBalancerIngress{}))
			},
			checkErr: func(t *testing.T, err error) {
				assert.Error(t, err)
				assert.Equal(t, "service: elotl/apiserver does not have loadbalancer ingress allocated", err.Error())
			},
			expectedOutput: "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fakeClientSet := fake.NewClientset()
			tc.createNeededResources(ctx, t, fakeClientSet)
			output, err := GetKubeConfigOutput(ctx, fakeClientSet, "elotl")
			tc.checkErr(t, err)
			assert.Equal(t, tc.expectedOutput, output)
		})
	}
}
