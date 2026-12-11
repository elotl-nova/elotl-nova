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
	"net/http/httptest"
	"runtime"
	"testing"
	"time"

	novaresources "github.com/elotl-nova/elotl-nova/pkg/nova/resources"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const apiServerServicePath = "/api/v1/namespaces/elotl/services/" + novaresources.APIServerName

// respondAPIServerService answers with the apiserver Service, with the given load balancer ingress.
func respondAPIServerService(ingress ...corev1.LoadBalancerIngress) http.HandlerFunc {
	return respondWith(corev1.Service{
		TypeMeta:   metav1.TypeMeta{Kind: "Service", APIVersion: "v1"},
		ObjectMeta: metav1.ObjectMeta{Name: novaresources.APIServerName, Namespace: "elotl"},
		Status:     corev1.ServiceStatus{LoadBalancer: corev1.LoadBalancerStatus{Ingress: ingress}},
	})
}

// shortContext is used to end waits that would otherwise poll for minutes.
func shortContext(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	t.Cleanup(cancel)
	return ctx
}

func TestGetApiServerEndpoint(t *testing.T) {
	endpoint := func(t *testing.T, handler http.HandlerFunc) (string, error) {
		cs := newFakeAPIServer(t, map[string]http.HandlerFunc{"GET " + apiServerServicePath: handler})
		return getApiServerEndpoint(context.Background(), cs, "elotl")
	}

	t.Run("returns the hostname", func(t *testing.T) {
		got, err := endpoint(t, respondAPIServerService(corev1.LoadBalancerIngress{Hostname: "nova.elb.example.com"}))
		require.NoError(t, err)
		assert.Equal(t, "nova.elb.example.com", got)
	})

	t.Run("returns the IP", func(t *testing.T) {
		got, err := endpoint(t, respondAPIServerService(corev1.LoadBalancerIngress{IP: "203.0.113.10"}))
		require.NoError(t, err)
		assert.Equal(t, "203.0.113.10", got)
	})

	t.Run("prefers the hostname over the IP", func(t *testing.T) {
		got, err := endpoint(t, respondAPIServerService(
			corev1.LoadBalancerIngress{IP: "203.0.113.10"},
			corev1.LoadBalancerIngress{Hostname: "nova.elb.example.com"},
		))
		require.NoError(t, err)
		assert.Equal(t, "nova.elb.example.com", got)
	})

	t.Run("returns empty before an endpoint is assigned", func(t *testing.T) {
		got, err := endpoint(t, respondAPIServerService())
		require.NoError(t, err)
		assert.Empty(t, got)
	})

	t.Run("returns an error when the service is missing", func(t *testing.T) {
		_, err := endpoint(t, notFound)
		assert.Error(t, err)
	})
}

func TestWaitForAPIServerService(t *testing.T) {
	t.Run("returns the endpoint once assigned", func(t *testing.T) {
		cs := newFakeAPIServer(t, map[string]http.HandlerFunc{
			"GET " + apiServerServicePath: respondAPIServerService(corev1.LoadBalancerIngress{IP: "203.0.113.10"}),
		})

		got, err := waitForAPIServerService(context.Background(), cs, "elotl")

		require.NoError(t, err)
		assert.Equal(t, "203.0.113.10", got)
	})

	t.Run("keeps waiting while no endpoint is assigned", func(t *testing.T) {
		cs := newFakeAPIServer(t, map[string]http.HandlerFunc{"GET " + apiServerServicePath: respondAPIServerService()})

		_, err := waitForAPIServerService(shortContext(t), cs, "elotl")

		assert.ErrorContains(t, err, "failed to get external IP/hostname")
	})

	t.Run("keeps waiting while the service is missing", func(t *testing.T) {
		cs := newFakeAPIServer(t, map[string]http.HandlerFunc{"GET " + apiServerServicePath: notFound})

		_, err := waitForAPIServerService(shortContext(t), cs, "elotl")

		assert.ErrorContains(t, err, "failed to get external IP/hostname")
	})
}

func TestApplyAPIServerServiceEndpoint(t *testing.T) {
	// publicEndpoint runs ApplyAPIServerServiceEndpoint for a cluster whose apiserver Service has
	// hostname "nova.elb.example.com" and returns the public endpoint it set.
	publicEndpoint := func(t *testing.T, kubeContext string) string {
		cs := newFakeAPIServer(t, map[string]http.HandlerFunc{
			"GET " + apiServerServicePath: respondAPIServerService(corev1.LoadBalancerIngress{Hostname: "nova.elb.example.com"}),
		})
		input := &ProcessInput{Namespace: "elotl", ClusterClient: cs, kubeContext: kubeContext}
		require.NoError(t, ApplyAPIServerServiceEndpoint(context.Background(), input))
		return input.CertsConfig.APIServerPublicEndpoint
	}

	t.Run("uses the load balancer endpoint", func(t *testing.T) {
		assert.Equal(t, "nova.elb.example.com", publicEndpoint(t, "gke_project_zone_cp"))
	})

	t.Run("uses 0.0.0.0 for a kind cluster on macOS", func(t *testing.T) {
		want := "nova.elb.example.com"
		if runtime.GOOS == "darwin" {
			want = "0.0.0.0"
		}
		assert.Equal(t, want, publicEndpoint(t, "kind-cp"))
	})

	t.Run("uses NOVA_API_PUBLIC_HOST_OVERRIDE on macOS", func(t *testing.T) {
		t.Setenv("NOVA_API_PUBLIC_HOST_OVERRIDE", "198.51.100.7")
		want := "nova.elb.example.com"
		if runtime.GOOS == "darwin" {
			want = "198.51.100.7"
		}
		assert.Equal(t, want, publicEndpoint(t, "kind-cp"))
	})

	t.Run("returns an error when no endpoint is assigned in time", func(t *testing.T) {
		cs := newFakeAPIServer(t, map[string]http.HandlerFunc{"GET " + apiServerServicePath: respondAPIServerService()})
		input := &ProcessInput{Namespace: "elotl", ClusterClient: cs}

		assert.Error(t, ApplyAPIServerServiceEndpoint(shortContext(t), input))
	})
}

func TestWaitForNovaControlPlaneApi(t *testing.T) {
	// An unauthenticated request to a ready kube-apiserver is answered with 403 Forbidden.
	t.Run("returns when the API server answers 403", func(t *testing.T) {
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusForbidden)
		}))
		defer srv.Close()
		input := &ProcessInput{CertsConfig: CertsConfig{APIServerPublicEndpoint: srv.Listener.Addr().String()}}

		assert.NoError(t, WaitForNovaControlPlaneApi(context.Background(), input))
	})

	t.Run("keeps waiting while the API server answers otherwise", func(t *testing.T) {
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
		}))
		defer srv.Close()
		input := &ProcessInput{CertsConfig: CertsConfig{APIServerPublicEndpoint: srv.Listener.Addr().String()}}

		assert.Error(t, WaitForNovaControlPlaneApi(shortContext(t), input))
	})

	t.Run("keeps waiting while the API server is unreachable", func(t *testing.T) {
		srv := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
		srv.Close()
		input := &ProcessInput{CertsConfig: CertsConfig{APIServerPublicEndpoint: srv.Listener.Addr().String()}}

		assert.Error(t, WaitForNovaControlPlaneApi(shortContext(t), input))
	})
}

// ApplyKubeAPIServerObjects checks APISERVER_ENDPOINT_PATCH before installing anything.
func TestApplyKubeAPIServerObjectsRejectsInvalidEndpointPatch(t *testing.T) {
	input := &ProcessInput{Namespace: "elotl", CertsConfig: CertsConfig{APIServerPublicEndpoint: "nova.example.com"}}

	t.Run("without a port", func(t *testing.T) {
		t.Setenv("APISERVER_ENDPOINT_PATCH", "203.0.113.10")
		assert.Error(t, ApplyKubeAPIServerObjects(context.Background(), input))
	})

	t.Run("with a non-numeric port", func(t *testing.T) {
		t.Setenv("APISERVER_ENDPOINT_PATCH", "203.0.113.10:https")
		assert.Error(t, ApplyKubeAPIServerObjects(context.Background(), input))
	})
}
