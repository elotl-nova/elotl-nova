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
	"fmt"
	"strconv"
	"strings"

	elotlk8s "github.com/elotl-nova/elotl-nova/pkg/kubernetes"
	"golang.org/x/exp/maps"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8s "k8s.io/client-go/kubernetes"
	"k8s.io/klog/v2"
)

type ClusterDetails struct {
	Provider                string
	Region                  string
	Zone                    string
	KubernetesVersion       string
	KubernetesCluster       string
	ResourceGroup           string
	NovaCreated             bool
	AgentNamespace          string
	NamespacesExcludeActive string
}

func GetClusterDetails(
	ctx context.Context,
	client k8s.Interface,
	agentNamespace string,
	namespacesExcludeActive string,
) (*ClusterDetails, error) {
	nodes, err := client.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil {
		return &ClusterDetails{}, err
	}

	if len(nodes.Items) == 0 {
		return &ClusterDetails{}, fmt.Errorf("failed no nodes returned")
	}

	nodesList := nodes.Items
	provider, _ := extractProvider(nodesList[0].Spec.ProviderID)

	// Some nodes may not have all label keys of interest, so form a combined label map that
	// contains the label keys from all nodes.  The label value in the combined label map is
	// the last value copied by the loop, which is fine.
	combinedNodeLabels := nodesList[0].GetLabels()
	for ind := 1; ind < len(nodesList); ind++ {
		//nolint:govet
		maps.Copy(combinedNodeLabels, nodesList[ind].GetLabels())
	}
	kubernetesCluster, resourceGroup := ExtractKubernetesCluster(provider, combinedNodeLabels)

	kubernetesVersion, err := elotlk8s.GetKubernetesServerVersion(client)
	if err != nil {
		klog.Errorf("Failed getting cluster kubernetes version")
	}

	region := combinedNodeLabels["topology.kubernetes.io/region"]
	if len(region) == 0 {
		region = "UNSET"
	}
	zone := combinedNodeLabels["topology.kubernetes.io/zone"]
	if len(zone) == 0 {
		zone = "UNSET"
	}

	// Note: Zone is used in Nova-JIT standby scaling of GKE clusters; by only recording
	// first node zone, Nova-JIT standby scaling currently only works on GKE zonal clusters.
	return &ClusterDetails{
		Provider:                provider,
		Region:                  region,
		Zone:                    zone,
		KubernetesVersion:       kubernetesVersion,
		KubernetesCluster:       kubernetesCluster,
		ResourceGroup:           resourceGroup,
		NovaCreated:             false,
		AgentNamespace:          agentNamespace,
		NamespacesExcludeActive: namespacesExcludeActive,
	}, nil
}

func extractProvider(providerId string) (string, error) {
	providerIdParts := strings.Split(providerId, ":")
	if len(providerIdParts) <= 1 {
		return "UNSET", fmt.Errorf("cannot extract provider from %s", providerId)
	}
	return providerIdParts[0], nil
}

const (
	clusterNameLabel             = "kubernetes.io/metadata.name"
	k8sVersionLabel              = "nova.elotl.co/cluster.version"
	cloudProviderLabel           = "nova.elotl.co/cluster.provider"
	regionLabel                  = "nova.elotl.co/cluster.region"
	zoneLabel                    = "nova.elotl.co/cluster.zone"
	novaCreatedLabel             = "nova.elotl.co/cluster.novacreated"
	novaAgentNamespaceAnnotation = "nova.elotl.co/cluster.agentnamespace"
	novaNamespacesExcludeActive  = "nova.elotl.co/cluster.namespacesexcludeactive"
)

func createLabelSetFromClusterDetails(clusterName string, details *ClusterDetails) map[string]string {
	labels := map[string]string{
		clusterNameLabel:   clusterName,
		k8sVersionLabel:    details.KubernetesVersion,
		cloudProviderLabel: details.Provider,
		novaCreatedLabel:   strconv.FormatBool(details.NovaCreated),
	}
	if details.Region != "" {
		labels[regionLabel] = details.Region
	}
	if details.Zone != "" {
		labels[zoneLabel] = details.Zone
	}
	return labels
}
