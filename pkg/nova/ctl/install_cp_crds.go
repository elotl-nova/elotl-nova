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
	"fmt"
	"strings"

	novaresources "github.com/elotl-nova/elotl-nova/pkg/nova/resources"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
	"k8s.io/klog/v2"
)

// buildNovaKubeconfig fetches the CA and client certificates from
// the nova-cert secret in the hosting cluster, writes an admin
// kubeconfig for the Nova API server to disk (so that the systest
// and other tooling can reuse it), and returns a client config for
// talking to the Nova API server.
func buildNovaKubeconfig(
	ctx context.Context,
	input *ProcessInput,
) (clientcmd.ClientConfig, error) {
	klog.V(2).Infof("Fetching nova-cert secret for kubeconfig generation")
	secret, err := input.ClusterClient.CoreV1().Secrets(input.Namespace).Get(
		ctx, novaresources.NovaCertName, metav1.GetOptions{},
	)
	if err != nil {
		return nil, err
	}

	server := input.CertsConfig.APIServerPublicEndpoint
	if !strings.HasPrefix(server, "https://") {
		server = fmt.Sprintf("https://%v", server)
	}

	kubeconfig := &clientcmdapi.Config{
		Kind: "Config",
		Clusters: map[string]*clientcmdapi.Cluster{
			input.ClusterName: {
				CertificateAuthorityData: secret.Data["ca.crt"],
				Server:                   server,
			},
		},
		Contexts: map[string]*clientcmdapi.Context{
			input.ClusterName: {
				Cluster:  input.ClusterName,
				AuthInfo: "nova-admin",
			},
		},
		CurrentContext: input.ClusterName,
		AuthInfos: map[string]*clientcmdapi.AuthInfo{
			"nova-admin": {
				ClientCertificateData: secret.Data["apiserver-client.crt"],
				ClientKeyData:         secret.Data["apiserver-client.key"],
			},
		},
	}

	novaKubeconfigPath := fmt.Sprintf(
		"%v/nova-kubeconfig", input.cpDir,
	)
	if err := clientcmd.WriteToFile(*kubeconfig, novaKubeconfigPath); err != nil {
		return nil, err
	}

	configLoadingRules := clientcmd.NewDefaultClientConfigLoadingRules()
	configLoadingRules.ExplicitPath = novaKubeconfigPath
	return clientcmd.NewNonInteractiveDeferredLoadingClientConfig(
		configLoadingRules, &clientcmd.ConfigOverrides{},
	), nil
}
