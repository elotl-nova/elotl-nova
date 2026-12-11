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

package resources

const (
	// ClusterInitServiceAccountName is the name of the cluster init service account
	ClusterInitServiceAccountName = "nova-cluster-init"
	// ClusterInitServiceAccountSecretName is the name of the cluster init service account secret
	ClusterInitServiceAccountSecretName = ClusterInitServiceAccountName + "-novatoken"
	// ClusterInitKubeconfigSecretName is the name of the secret holding the kubeconfig
	// used to bootstrap workload clusters against the Nova control plane.
	ClusterInitKubeconfigSecretName = "nova-cluster-init-kubeconfig"
	// ValidatingWebhookConfigName is the name of the validating webhook configuration
	ValidatingWebhookConfigName = "nova-validation-config"
	// ClusterInitClusterRoleBindingName is the name of the cluster init role binding
	ClusterInitClusterRoleBindingName = NovaAgentInitName + "::" + ClusterInitServiceAccountName
	// ClusterInitRoleBindingName is the name of the cluster init role binding
	ClusterInitRoleBindingName = NovaAgentInitName + "::" + ClusterInitServiceAccountName
)
