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

package main

import (
	"fmt"
	"os"
	"text/tabwriter"

	"github.com/elotl-nova/elotl-nova/pkg/nova"
	"github.com/spf13/cobra"
	appsv1 "k8s.io/api/apps/v1"
	v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/cli-runtime/pkg/genericclioptions"
)

const AllNamespacesString string = ""

var (
	AllNamespaces bool
)

type fieldExtractor func(deployment appsv1.Deployment) string

func initGetDeploymentCommand(rootCmd *cobra.Command, configFlags *genericclioptions.ConfigFlags) {
	getDeploymentsCmd := &cobra.Command{
		Use:     "deployment",
		Aliases: []string{"deployments", "deploys", "deploy"},
		Short:   "Get deployments",
		Long:    "get deployment is essentially the same as kubectl get deployments, but it uses gives additional context, so you can see in which workload cluster your deployments run.",
		Example: `
$ kubectl nova get deployment    
NAME             READY   UP-TO-DATE   AVAILABLE   CLUSTER
nginx2           10/10   10           10          wlc-1,wlc-2::Divide
frontend         3/3     3            3           wlc-1
redis-follower   2/2     2            2           wlc-1
redis-leader     1/1     1            1           wlc-1
`,
		RunE: func(cmd *cobra.Command, args []string) error {
			clientset, err := nova.CreateK8sClient(configFlags)
			if err != nil {
				return err
			}

			namespace := Namespace
			if AllNamespaces {
				namespace = AllNamespacesString
			}

			deployments, err := clientset.AppsV1().Deployments(namespace).List(cmd.Context(), v1.ListOptions{})
			if err != nil {
				return err
			}

			printDeploymentsTable(deployments)
			return nil
		},
		FParseErrWhitelist: cobra.FParseErrWhitelist{
			UnknownFlags: false,
		},
	}

	getDeploymentsCmd.PersistentFlags().StringVarP(configFlags.Context, "context", "", "nova", "Nova context")
	getDeploymentsCmd.PersistentFlags().StringVarP(&Namespace, "namespace", "n", "default", "If present, the namespace scope for this CLI request")
	getDeploymentsCmd.PersistentFlags().BoolVarP(&AllNamespaces, "all-namespaces", "A", false, "If present, all namespaces scope for this CLI request. Namespace is ignored even if specified with --namespace.")

	rootCmd.AddCommand(getDeploymentsCmd)
}

func printDeploymentsTable(deployments *appsv1.DeploymentList) {
	fieldExtractors := []struct {
		name      string
		extractor fieldExtractor
	}{
		{"NAME", func(d appsv1.Deployment) string { return d.Name }},
		{"READY", func(d appsv1.Deployment) string {
			return fmt.Sprintf("%d/%d", d.Status.ReadyReplicas, d.Status.Replicas)
		}},
		{"UP-TO-DATE", func(d appsv1.Deployment) string { return fmt.Sprintf("%d", d.Status.UpdatedReplicas) }},
		{"AVAILABLE", func(d appsv1.Deployment) string { return fmt.Sprintf("%d", d.Status.AvailableReplicas) }},
		{"CLUSTER", getClusterName},
	}

	w := tabwriter.NewWriter(os.Stdout, 1, 1, 3, ' ', 0)

	for _, field := range fieldExtractors {
		_, _ = fmt.Fprintf(w, "%s\t", field.name)
	}
	_, _ = fmt.Fprintln(w)

	for _, deployment := range deployments.Items {
		for _, field := range fieldExtractors {
			_, _ = fmt.Fprintf(w, "%s\t", field.extractor(deployment))
		}
		_, _ = fmt.Fprintln(w)
	}

	_ = w.Flush()
}

func getClusterName(deployment appsv1.Deployment) string {
	if targetCluster, exists := deployment.Labels[nova.TargetClusterLabelKey]; exists {
		return targetCluster
	} else if spreadOnto, exists := deployment.Annotations[nova.SpreadAcrossAnnotation]; exists {
		return spreadOnto
	} else {
		return "N/A"
	}
}
