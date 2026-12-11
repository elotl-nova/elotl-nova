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
	"context"
	"fmt"
	"os"
	"time"

	"k8s.io/cli-runtime/pkg/genericclioptions"
	"k8s.io/client-go/tools/clientcmd"
	"sigs.k8s.io/controller-runtime/pkg/client"

	clusterv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/cluster/v1alpha1"
	policyv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/policy/v1alpha1"
	elotlk8s "github.com/elotl-nova/elotl-nova/pkg/kubernetes"
	"github.com/elotl-nova/elotl-nova/pkg/nova"
	"github.com/spf13/cobra"
)

var (
	HostingClusterContext       = ""
	HostingClusterNovaNamespace = ""
)

func initStatusCmd(rootCmd *cobra.Command, configFlags *genericclioptions.ConfigFlags) {
	statusCmd := &cobra.Command{
		Use:   fmt.Sprintf("status %s=hosting-cluster-context %s=control-plane-components-namespace", nova.FlagNameHostingClusterContext, nova.FlagNameHostingClusterNamespace),
		Short: "Check status of Nova Control Plane installation",
		Long:  "kubectl nova status runs a set of checks against two clusters: a cluster that hosts Nova Control Plane, and the Nova Control Plane itself.",
		Args:  cobra.NoArgs,
		Example: `
If everything works properly, but you haven't defined any SchedulePolicies yet, you will see following output:

$ kubectl nova --context=nova --hosting-cluster-context=kind-cp --hosting-cluster-nova-namespace=elotl status  

Checking status of Nova Control Plane Components

* API Server status... Running √
* Kube-controller-manager status... Running √
* ETCD status... Running √
* Nova scheduler status... Running √
Nova Control Plane is healthy √

Checking presence of Nova Custom Resource Definitions

* Cluster CRD presence... installed √
        * Cluster wlc-1 connected and ready √
        * Cluster wlc-2 connected and ready √
* SchedulePolicy CRD presence... installed √
        * 0 SchedulePolicies defined ‼
                please create at least one SchedulePolicy, otherwise Nova does not know where to run your workloads. SchedulePolicy spec: https://docs.elotl.co/nova/intro
* ScheduleGroup CRD presence... installed √
All Nova Custom Resource Definitions installed √



If Nova Control Plane cannot be found in given --hosting-cluster-context / --hosting-cluster-nova-namespace you will see following output:

$ kubectl nova --context=nova --hosting-cluster-context=nova--hosting-cluster-nova-namespace=elotl status

Checking status of Nova Control Plane Components

* API Server status... not ready ×
* Kube-controller-manager status... not ready ×
* ETCD status... not ready ×
* Nova scheduler status... not ready ×
* API Server not running : (deployment not found in the elotl namespace. Please check if your --hosting-cluster-namespace and --hosting-cluster-context flags are set correctly)
* kube-controller-manager not running : (deployment not found in the elotl namespace. Please check if your --hosting-cluster-namespace and --hosting-cluster-context flags are set correctly)
* etcd not running : (statefulset not found in the elotl namespace. Please check if your --hosting-cluster-namespace and --hosting-cluster-context flags are set correctly)
* nova-scheduler not running : (deployment not found in the elotl namespace. Please check if your --hosting-cluster-namespace and --hosting-cluster-context flags are set correctly)`,
		RunE: func(cmd *cobra.Command, args []string) error {
			config, err := configFlags.ToRESTConfig()
			if err != nil {
				return err
			}
			elotlk8s.ApplyQPSBurst(
				config, elotlk8s.DefaultKubeAPIQPS, elotlk8s.DefaultKubeAPIBurst,
			)

			novaClient, err := client.New(config, client.Options{})
			if err != nil {
				return err
			}

			if err := policyv1alpha1.Install(novaClient.Scheme()); err != nil {
				return err
			}

			if err := clusterv1alpha1.Install(novaClient.Scheme()); err != nil {
				return err
			}

			configLoadingRules := clientcmd.NewDefaultClientConfigLoadingRules()
			hostingKubeConfig := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(
				configLoadingRules,
				&clientcmd.ConfigOverrides{
					CurrentContext: HostingClusterContext,
				})
			hostingConfig, err := hostingKubeConfig.ClientConfig()
			if err != nil {
				return err
			}

			hostingClusterClient, err := client.New(hostingConfig, client.Options{})
			if err != nil {
				return err
			}

			wout := os.Stdout
			checkTimeout := 30 * time.Second
			ctx, cancel := context.WithTimeout(cmd.Context(), 6*checkTimeout)
			defer cancel()

			if err := nova.RunStatusCmd(ctx, novaClient, hostingClusterClient, wout, checkTimeout, HostingClusterNovaNamespace); err != nil {
				return err
			}
			return nil
		},
		FParseErrWhitelist: cobra.FParseErrWhitelist{
			UnknownFlags: false,
		},
	}
	statusCmd.PersistentFlags().StringVarP(configFlags.Context, "context", "", "nova", "Nova context")
	cobra.CheckErr(statusCmd.MarkPersistentFlagRequired("context"))
	statusCmd.PersistentFlags().StringVarP(&HostingClusterContext, nova.FlagNameHostingClusterContext, "", "", "Nova hosting cluster context")
	cobra.CheckErr(statusCmd.MarkPersistentFlagRequired(nova.FlagNameHostingClusterContext))
	statusCmd.PersistentFlags().StringVarP(&HostingClusterNovaNamespace, nova.FlagNameHostingClusterNamespace, "", "", "Nova installation namespace in hosting cluster context")
	cobra.CheckErr(statusCmd.MarkPersistentFlagRequired(nova.FlagNameHostingClusterNamespace))

	rootCmd.AddCommand(statusCmd)
}
