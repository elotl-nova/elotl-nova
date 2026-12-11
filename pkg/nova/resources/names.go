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
	// APIServerName is the name of the Nova API server deployment/service.
	APIServerName = "apiserver"
	// NovaSchedulerName is the name of the Nova scheduler deployment.
	NovaSchedulerName = "nova-scheduler"
	// NovaWebhookServiceName is the name of the Nova webhook service.
	NovaWebhookServiceName = "nova-webhook"
	// NovaGCPAccessKeySecretName is the name of the secret holding the GCP access key.
	NovaGCPAccessKeySecretName = "nova-scheduler-access-key"
	// ComponentKey is the label key used to identify Nova control plane components.
	ComponentKey = "component"
	// WebhookCAName is the name of the secret holding the webhook CA certificate.
	WebhookCAName = "nova-webhook-ca"
	// WebhookCertName is the name of the secret holding the webhook TLS certificate.
	WebhookCertName = "nova-webhook-tls"
	// NovaCertName is the name of the secret holding the Nova API server certificates.
	NovaCertName = "nova-cert"
)

const (
	// WebhookPort is the port the validation/mutation webhook listens on.
	WebhookPort = int32(8443)
	// RecoveryPort is the port the recovery endpoint listens on.
	RecoveryPort = int32(7143)
	// ProbesPort is the port the health/readiness probes listen on.
	ProbesPort = 8081
	// WorkloadClusterProbesPort is the port the workload-cluster controller manager's
	// health/readiness probes listen on. It differs from ProbesPort because the agent
	// runs both the control-plane and workload-cluster managers in a single process.
	WorkloadClusterProbesPort = 8082
)

const (
	// NovaAgentInitName is the name of the ClusterRole/Role used during agent registration.
	NovaAgentInitName = "nova:agent-init-role"
)
