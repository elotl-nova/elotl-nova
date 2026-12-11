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
	"encoding/base64"
	"fmt"
	"text/template"

	v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/kubernetes"
)

const kubeconfigTemplate = `
# generated from elotl/nova-cert secret, resource-version: {{ .ResourceVersion }} uid: {{ .UID }}
apiVersion: v1
clusters:
  - cluster:
      certificate-authority-data: "{{ .CACrt }}"
      server: "{{ .Server }}"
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
      client-certificate-data: "{{ .APIServerClientCert }}"
      client-key-data: "{{ .APIServerClientKey }}"
`

const (
	caCrtKey              = "ca.crt"
	apiserverClientCrtKey = "apiserver-client.crt"
	apiserverClientKey    = "apiserver-client.key"
)

func GetKubeConfigOutput(ctx context.Context, clientset kubernetes.Interface, namespace string) (string, error) {
	caSecret, err := clientset.CoreV1().Secrets(namespace).Get(ctx, "nova-cert", v1.GetOptions{})
	if err != nil {
		return "", err
	}
	if caSecret.Data == nil {
		return "", fmt.Errorf("secret %s/%s is misformatted (expected ca.crt, apiserver-client.crt & apiserver-client.key in .Data)", namespace, "nova-cert")
	}
	caCert := caSecret.Data[caCrtKey]
	clientCert := caSecret.Data[apiserverClientCrtKey]
	clientKey := caSecret.Data[apiserverClientKey]

	selector, err := labels.Parse("component=apiserver")
	if err != nil {
		return "", err
	}

	apiSvcList, err := clientset.CoreV1().Services(namespace).List(ctx, v1.ListOptions{LabelSelector: selector.String()})
	if err != nil {
		return "", err
	}
	if len(apiSvcList.Items) == 0 {
		return "", fmt.Errorf("cannot find apiserver in %s namespace with component=apiserver label selector", namespace)
	}
	apiServerSvc := &apiSvcList.Items[0]

	address, err := DiscoverNovaAPIServerAddress(apiServerSvc)
	if err != nil {
		return "", fmt.Errorf(
			"service: %s/%s does not have loadbalancer ingress allocated",
			apiServerSvc.GetNamespace(),
			apiServerSvc.GetName(),
		)
	}

	var output bytes.Buffer
	resources, err := template.New("").Parse(kubeconfigTemplate)
	if err != nil {
		return "", err
	}
	err = resources.Execute(&output, struct {
		CACrt, APIServerClientCert, APIServerClientKey string
		Server                                         string
		ResourceVersion, UID                           string
	}{
		CACrt:               base64.StdEncoding.EncodeToString(caCert),
		APIServerClientCert: base64.StdEncoding.EncodeToString(clientCert),
		APIServerClientKey:  base64.StdEncoding.EncodeToString(clientKey),
		Server:              address,
		ResourceVersion:     caSecret.GetResourceVersion(),
		UID:                 string(caSecret.GetUID()),
	})
	if err != nil {
		return "", err
	}

	return output.String(), nil
}
