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
	"net"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	utilnet "k8s.io/apimachinery/pkg/util/net"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/rest"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
	"k8s.io/klog/v2"

	"k8s.io/cli-runtime/pkg/genericclioptions"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"
)

func CreateK8sClient(configFlags *genericclioptions.ConfigFlags) (*kubernetes.Clientset, error) {
	config, err := configFlags.ToRESTConfig()
	if err != nil {
		return nil, fmt.Errorf("failed to read kubeconfig: %w", err)
	}

	clientset, err := kubernetes.NewForConfig(config)
	if err != nil {
		return nil, fmt.Errorf("failed to create clientset: %w", err)
	}
	return clientset, nil
}

func CreateK8sClientFromPath(kubeconfigPath string) (*kubernetes.Clientset, error) {
	config, err := clientcmd.BuildConfigFromFlags("", kubeconfigPath)
	if err != nil {
		return nil, err
	}
	clientset, err := kubernetes.NewForConfig(config)
	if err != nil {
		return nil, err
	}
	return clientset, nil
}

// isTransientRegistrationError reports whether err is an error worth retrying
// while waiting for cluster registration to complete. NotFound is the expected
// state: the token Secret is created asynchronously by the control plane's
// ClusterRegistrationController after the agent creates its Cluster object.
// Throttling and server-side errors are equally transient and must not abort
// the wait. Transport-level failures (the API server or its load balancer
// briefly dropping connections) are also transient: client-go does not retry
// them, so a single "connection refused" would otherwise stop the poll.
func isTransientRegistrationError(err error) bool {
	if apierrors.IsNotFound(err) ||
		apierrors.IsTooManyRequests(err) ||
		apierrors.IsTimeout(err) ||
		apierrors.IsServerTimeout(err) ||
		apierrors.IsServiceUnavailable(err) ||
		apierrors.IsInternalError(err) ||
		apierrors.IsUnexpectedServerError(err) {
		return true
	}
	var netErr net.Error
	return errors.As(err, &netErr) ||
		utilnet.IsConnectionRefused(err) ||
		utilnet.IsConnectionReset(err) ||
		utilnet.IsProbableEOF(err)
}

func getCAandServiceAccountToken(ctx context.Context, c kubernetes.Interface, clusterName, namespace string) (ca, token []byte, err error) {
	secretName := AgentKubeConfigSecretName(clusterName)
	klog.Infof("waiting for 360 seconds for cluster registration in Nova Control Plane...")
	var lastErr error
	err = wait.PollUntilContextTimeout(ctx, 2*time.Second, 360*time.Second, true, func(pollCtx context.Context) (bool, error) {
		freshSecret, err := c.CoreV1().Secrets(namespace).Get(pollCtx, secretName, metav1.GetOptions{})
		if err != nil {
			if isTransientRegistrationError(err) {
				lastErr = err
				return false, nil
			}
			return true, err
		}
		if freshSecret.Data != nil {
			crt, found := freshSecret.Data["ca.crt"]
			secretToken, tokenFound := freshSecret.Data["token"]
			if found && tokenFound {
				ca = crt
				token = secretToken
				return true, nil
			}

			return false, nil
		}
		return false, nil
	})

	if err != nil {
		if lastErr != nil {
			return ca, token, fmt.Errorf("cluster '%s' registration failed: %w (last transient error: %v)", clusterName, err, lastErr)
		}
		return ca, token, fmt.Errorf("cluster '%s' registration failed: %s", clusterName, err)
	}

	return ca, token, err
}

func buildRestConfig(ca, token []byte, clusterName, tempConfigPath, namespace string) (*rest.Config, error) {
	loadingRules := clientcmd.NewDefaultClientConfigLoadingRules()
	loadingRules.ExplicitPath = tempConfigPath
	kubeConfig := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(loadingRules, &clientcmd.ConfigOverrides{})
	rawConfig, err := kubeConfig.RawConfig()
	if err != nil {
		return nil, fmt.Errorf("getting raw config failed %w", err)
	}
	curContext, ok := rawConfig.Contexts[rawConfig.CurrentContext]
	if !ok || curContext == nil {
		return nil, fmt.Errorf("getting rawConfig.Contexts[rawConfig.CurrentContext] failed")
	}
	cluster := curContext.Cluster

	curCluster, ok := rawConfig.Clusters[rawConfig.CurrentContext]
	if !ok || curCluster == nil {
		return nil, fmt.Errorf("getting rawConfig.Clusters[rawConfig.CurrentContext] failed")
	}

	saName := AgentServiceAccountInCPName(clusterName)
	outputConfig := &clientcmdapi.Config{
		CurrentContext: rawConfig.CurrentContext,
		Clusters: map[string]*clientcmdapi.Cluster{
			cluster: {
				Server:                   curCluster.Server,
				CertificateAuthorityData: []byte(ca),
			},
		},
		AuthInfos: map[string]*clientcmdapi.AuthInfo{
			saName: {
				Token: string(token),
			},
		},
		Contexts: map[string]*clientcmdapi.Context{
			rawConfig.CurrentContext: {
				Cluster:   cluster,
				AuthInfo:  saName,
				Namespace: namespace,
			},
		},
	}
	configBytes, err := clientcmd.Write(*outputConfig)
	if err != nil {
		return nil, fmt.Errorf("cannot marshal config to string: %w", err)
	}

	return clientcmd.RESTConfigFromKubeConfig(configBytes)

}

func EnsureClusterRegistered(ctx context.Context, c kubernetes.Interface, clusterName, tempConfigPath, namespace string) (*rest.Config, error) {
	// wait for service account secret to be populated with CA and token
	// then build a kubeconfig and kubeClient for nova-controller and use it.
	// RBAC is created by ClusterRegistrationController in scheduler, as well as service account token.
	ca, token, err := getCAandServiceAccountToken(ctx, c, clusterName, namespace)
	if err != nil {
		return nil, fmt.Errorf("getting CA and token from service account secret in CP failed %w", err)
	}
	return buildRestConfig(ca, token, clusterName, tempConfigPath, namespace)
}
