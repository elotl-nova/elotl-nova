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
	"os"

	"github.com/spf13/cobra"
	v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/cli-runtime/pkg/genericclioptions"
	"k8s.io/cli-runtime/pkg/printers"
)

func initGetCommand(rootCmd *cobra.Command) *cobra.Command {
	getCmd := &cobra.Command{
		Use:     "get",
		Aliases: []string{},
		Short:   "get resources (clusters, schedulegroups or deployments) with additional context",
		Long:    "This is a wrapper around kubectl get which displays more Nova-specific information about given resources.",
		RunE: func(cmd *cobra.Command, args []string) error {
			return cmd.Help()
		},
		FParseErrWhitelist: cobra.FParseErrWhitelist{
			UnknownFlags: false,
		},
	}

	rootCmd.AddCommand(getCmd)
	return getCmd
}

func initGetClusterCommand(rootCmd *cobra.Command, configFlags *genericclioptions.ConfigFlags) {
	getClustersCmd := &cobra.Command{
		Use:     "cluster",
		Aliases: []string{"clusters"},
		Short:   "get clusters prints a list of connected workload clusters with additional context per each cluster, such as currently available resources (CPU/Memory/GPU) in each cluster, as well as node taints.",
		Example: `
$ kubectl nova get clusters

  | CLUSTER NAME                  | K8S VERSION | CLOUD PROVIDER | REGION        | STATUS        |
  |----------------------------------------------------------------------------------------------|
  | workload-1                    | 1.25        | aws            | us-east-1     | ClusterReady  |
  |----------------------------------------------------------------------------------------------|
  |                                              NODES                                           |
  |----------------------------------------------------------------------------------------------|
  | NAME                                                 | AVAILABLE   | AVAILABLE   | AVAILABLE |
  |                                                      | CPU         | MEMORY      | GPU       |
  |                                                                                              |
  | workload-1-control-plane                             | 7050m       | 40639136Ki  | 0         |
  |                                                                                              |
  |                      NODES' TAINTS                                                           |
  |                                                                                              |
  |----------------------------------------------------------------------------------------------|



  | CLUSTER NAME                  | K8S VERSION | CLOUD PROVIDER | REGION        | STATUS        |
  |----------------------------------------------------------------------------------------------|
  | workload-2                    | 1.25        | kind           | nil           | ClusterReady  |
  |----------------------------------------------------------------------------------------------|
  |                                              NODES                                           |
  |----------------------------------------------------------------------------------------------|
  | NAME                                                 | AVAILABLE   | AVAILABLE   | AVAILABLE |
  |                                                      | CPU         | MEMORY      | GPU       |
  |                                                                                              |
  | workload-2-control-plane                             | 7050m       | 40639136Ki  | 0         |
  |                                                                                              |
  |                      NODES' TAINTS                                                           |
  |                                                                                              |
  |----------------------------------------------------------------------------------------------|



`,
		RunE: func(cmd *cobra.Command, args []string) error {
			clientset, err := newNovaCRDClient(configFlags)
			if err != nil {
				return err
			}

			clusters, err := clientset.ClusterV1alpha1().Clusters().List(cmd.Context(), v1.ListOptions{})
			if err != nil {
				return err
			}

			template, err := kubectlTemplates.ReadFile("kubectl_templates/cluster_output.gotemplate")
			if err != nil {
				return err
			}

			tp, err := printers.NewGoTemplatePrinter(template)
			if err != nil {
				return err
			}
			err = tp.PrintObj(clusters, os.Stdout)
			if err != nil {
				return err
			}
			return nil
		},
		FParseErrWhitelist: cobra.FParseErrWhitelist{
			UnknownFlags: false,
		},
	}

	getClustersCmd.PersistentFlags().StringVarP(configFlags.Context, "context", "", "nova", "Nova context")
	rootCmd.AddCommand(getClustersCmd)
}
