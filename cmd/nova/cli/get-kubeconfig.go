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

	"github.com/elotl-nova/elotl-nova/pkg/nova"
	"github.com/spf13/cobra"
	"k8s.io/cli-runtime/pkg/genericclioptions"
)

func initGetKubeConfigCommand(rootCmd *cobra.Command, configFlags *genericclioptions.ConfigFlags) {
	getKubeConfigCmd := &cobra.Command{
		Use:   "kubeconfig [--namespace=<control-plane-components-namespace>] [--context=hosting-cluster-context]",
		Short: "Get Nova Control Plane kubeconfig",
		Long: "This command, run in the hosting cluster context, queries for Nova API Server (using label selector component=apiserver) k8s service to get the Nova Control Plane endpoint, and then uses nova-cert secret to generate CA bundle." +
			"It uses this to render admin kubeconfig for Nova Control Plane." +
			"Make sure that you point to the namespace where Nova Control Plane components (apiserver, kube-controller-manager, etcd & nova-scheduler) run.",
		RunE: func(cmd *cobra.Command, args []string) error {
			clientset, err := nova.CreateK8sClient(configFlags)
			if err != nil {
				return err
			}
			output, err := nova.GetKubeConfigOutput(cmd.Context(), clientset, Namespace)
			if err != nil {
				return fmt.Errorf("error: %v. Please make sure you're using hosting cluster context to get kubeconfig", err)
			}
			_, err = fmt.Fprint(os.Stdout, output)
			return err

		},
		FParseErrWhitelist: cobra.FParseErrWhitelist{
			UnknownFlags: false,
		},
	}

	getKubeConfigCmd.PersistentFlags().StringVarP(configFlags.Context, "context", "", "", "Hosting cluster context. This is a context where Nova Control Plane components were installed.")
	getKubeConfigCmd.PersistentFlags().StringVarP(&Namespace, "namespace", "n", "elotl", "Namespace where Nova Control Plane components (apiserver, etcd, nova-scheduler, kube-controller-manager) run.")

	rootCmd.AddCommand(getKubeConfigCmd)
}
