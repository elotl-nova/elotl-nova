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
	"os"
	"path/filepath"
	"testing"

	novaresources "github.com/elotl-nova/elotl-nova/pkg/nova/resources"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const novaCertPath = "/api/v1/namespaces/elotl/secrets/" + novaresources.NovaCertName

var respondNovaCert = respondWith(corev1.Secret{
	TypeMeta:   metav1.TypeMeta{Kind: "Secret", APIVersion: "v1"},
	ObjectMeta: metav1.ObjectMeta{Name: novaresources.NovaCertName, Namespace: "elotl"},
	Data: map[string][]byte{
		"ca.crt":               []byte("test-ca"),
		"apiserver-client.crt": []byte("test-client-cert"),
		"apiserver-client.key": []byte("test-client-key"),
	},
})

func TestBuildNovaKubeconfig(t *testing.T) {
	t.Run("writes a kubeconfig for the Nova API server", func(t *testing.T) {
		cs := newFakeAPIServer(t, map[string]http.HandlerFunc{"GET " + novaCertPath: respondNovaCert})
		input := &ProcessInput{
			Namespace:     "elotl",
			ClusterName:   "nova",
			ClusterClient: cs,
			CertsConfig:   CertsConfig{APIServerPublicEndpoint: "203.0.113.10:6443"},
			cpDir:         t.TempDir(),
		}

		clientConfig, err := buildNovaKubeconfig(context.Background(), input)

		require.NoError(t, err)
		assert.FileExists(t, filepath.Join(input.cpDir, "nova-kubeconfig"))
		config, err := clientConfig.RawConfig()
		require.NoError(t, err)
		assert.Equal(t, "nova", config.CurrentContext)
		assert.Equal(t, "nova", config.Contexts["nova"].Cluster)
		assert.Equal(t, "nova-admin", config.Contexts["nova"].AuthInfo)
		assert.Equal(t, "https://203.0.113.10:6443", config.Clusters["nova"].Server)
		assert.Equal(t, []byte("test-ca"), config.Clusters["nova"].CertificateAuthorityData)
		assert.Equal(t, []byte("test-client-cert"), config.AuthInfos["nova-admin"].ClientCertificateData)
		assert.Equal(t, []byte("test-client-key"), config.AuthInfos["nova-admin"].ClientKeyData)
	})

	t.Run("keeps an endpoint that already has the https scheme", func(t *testing.T) {
		cs := newFakeAPIServer(t, map[string]http.HandlerFunc{"GET " + novaCertPath: respondNovaCert})
		input := &ProcessInput{
			Namespace:     "elotl",
			ClusterName:   "nova",
			ClusterClient: cs,
			CertsConfig:   CertsConfig{APIServerPublicEndpoint: "https://nova.example.com"},
			cpDir:         t.TempDir(),
		}

		clientConfig, err := buildNovaKubeconfig(context.Background(), input)

		require.NoError(t, err)
		restConfig, err := clientConfig.ClientConfig()
		require.NoError(t, err)
		assert.Equal(t, "https://nova.example.com", restConfig.Host)
	})

	t.Run("returns an error when the nova-cert secret is missing", func(t *testing.T) {
		cs := newFakeAPIServer(t, map[string]http.HandlerFunc{"GET " + novaCertPath: notFound})
		input := &ProcessInput{Namespace: "elotl", ClusterName: "nova", ClusterClient: cs, cpDir: t.TempDir()}

		_, err := buildNovaKubeconfig(context.Background(), input)

		assert.True(t, apierrors.IsNotFound(err), "expected NotFound, got %v", err)
	})

	t.Run("returns an error when the kubeconfig cannot be written", func(t *testing.T) {
		cs := newFakeAPIServer(t, map[string]http.HandlerFunc{"GET " + novaCertPath: respondNovaCert})
		// A regular file where the control plane directory should be.
		notADir := filepath.Join(t.TempDir(), "file")
		require.NoError(t, os.WriteFile(notADir, nil, 0o600))
		input := &ProcessInput{
			Namespace:     "elotl",
			ClusterName:   "nova",
			ClusterClient: cs,
			CertsConfig:   CertsConfig{APIServerPublicEndpoint: "203.0.113.10:6443"},
			cpDir:         notADir,
		}

		_, err := buildNovaKubeconfig(context.Background(), input)

		assert.Error(t, err)
	})
}
