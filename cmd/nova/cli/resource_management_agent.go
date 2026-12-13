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
	"strings"

	"github.com/fatih/color"
	"github.com/spf13/cobra"
	"k8s.io/cli-runtime/pkg/genericclioptions"
	"k8s.io/klog/v2"

	"github.com/elotl-nova/elotl-nova/pkg/nova"
	"github.com/elotl-nova/elotl-nova/pkg/nova/ctl"
)

func normalizeClusterName(name string) string {
	return strings.ReplaceAll(name, "_", "-")
}

func initInstallAgent(
	rootCmd *cobra.Command,
	configFlags *genericclioptions.ConfigFlags,
) { //nolint:cyclop
	installAgentCmd := &cobra.Command{
		Use:     "agent [CLUSTER NAME]",
		Short:   "Install new Nova Agent Cluster",
		Long:    installAgentLong,
		Example: installAgentExample,
		RunE: func(cmd *cobra.Command, args []string) error {
			clusterName, err := validateSingleArg(args, "agent")
			if err != nil {
				return err
			}
			clusterName = normalizeClusterName(clusterName)

			if _, err = nova.CreateK8sClient(configFlags); err != nil {
				klog.Infof("Err -> %v", err)
				return err
			}

			ctx := cmd.Context()
			namespacesExcludeActive := NamespacesExcludeActive
			if namespacesExcludeActive == "" {
				namespacesExcludeActive = os.Getenv("NOVA_NAMESPACES_EXCLUDE_ACTIVE")
			}
			orchestrationEnabled := OrchestrationEnabled
			if v := os.Getenv("NOVA_ORCHESTRATION_ENABLED"); v == "false" {
				orchestrationEnabled = false
			}
			reschedulingEnabled := ReschedulingEnabled
			if v := os.Getenv("NOVA_RESCHEDULING_ENABLED"); v == "false" {
				reschedulingEnabled = false
			}
			addNvidiaRuntimeClass := AddNvidiaRuntimeClass
			if v := os.Getenv("ADD_NVIDIA_RUNTIME_CLASS"); v == "true" {
				addNvidiaRuntimeClass = true
			}

			fmt.Println("Installing Nova Agent... 🪄")
			err = ctl.HelmInstallAgent(
				ctx,
				*configFlags.Namespace,
				clusterName,
				AgentDockerImageRepository,
				AgentDockerImageTag,
				string(AgentImagePullPolicy.AsPullPolicy()),
				namespacesExcludeActive,
				orchestrationEnabled,
				reschedulingEnabled,
				addNvidiaRuntimeClass,
				RescheduleInitialDelay,
				RollbackFailedInstall,
				*configFlags.Context,
				"",
			)
			if err != nil {
				fmt.Println("")
				color.Red("Nova Agent installation failed with error: %v\n", err)
				fmt.Println("Please make sure you created cluster-init secret before installing Nova Agent")
				fmt.Println("	kubectl create namespace elotl")
				fmt.Println("	kubectl --context nova get secret nova-cluster-init-kubeconfig -o yaml | kubectl apply -f -")
				fmt.Printf("Before retrying install, make sure you run uninstall with:\n")
				fmt.Printf("	kubectl nova --context [workload-cluster-context] uninstall agent %v\n", clusterName)
				fmt.Println("")
				color.Blue("We would love to help you troubleshoot what might have gone wrong with your install.")
				color.Blue("Please join us on our Slack channel: http://tinyurl.com/slack-elotl")
				color.Blue("Or email us at info@elotl.co")
				color.Blue("Your participation is invaluable to us and helps us improve our product for you. Thank you!")
				fmt.Println("")
				return err
			}

			boldWhite := color.New(color.FgWhite).Add(color.Bold)
			fmt.Println("")
			color.Green("Nova Agent components installed! 🚀 \n")
			fmt.Println("")
			_, _ = boldWhite.Println("To ensure that the workload cluster has successfully registered to the Nova control plane, please run:")
			_, _ = boldWhite.Println("  kubectl get clusters --context=[Nova Control Plane context]")
			fmt.Println("")
			fmt.Printf("And verify that %s cluster is listed\n", clusterName)
			fmt.Println("")
			fmt.Print("If you don't see your newly added workload cluster listed, please visit")
			_, _ = boldWhite.Println(" https://docs.elotl.co/nova/troubleshooting/")
			fmt.Print(" for tips on troubleshooting what might have gone wrong.\n")
			fmt.Println("")
			color.Blue("Thank you for deploying and using Nova! Your participation is invaluable to us.")
			color.Blue("If you have any feedback, questions, or simply want to engage further:")
			color.Blue("Please join our Slack channel: http://tinyurl.com/slack-elotl")
			color.Blue("Or email us at info@elotl.co")
			color.Blue("Your input helps us improve our product for you. Thank you!")
			fmt.Println("")
			return nil
		},
		FParseErrWhitelist: cobra.FParseErrWhitelist{
			UnknownFlags: false,
		},
	}
	var f = installAgentCmd.Flags()

	f.StringVar(
		&AgentDockerImageRepository,
		"image-repository",
		NovaAgentImageRepository,
		"--image-repository ghcr.io/elotl-nova/nova-agent",
	)

	f.StringVar(
		&AgentDockerImageTag,
		"image-tag",
		BuildVersion,
		"--image-tag v0.0.0",
	)

	f.Var(
		&AgentImagePullPolicy,
		"image-pull-policy",
		"--image-pull-policy=Always",
	)

	f.StringVar(
		&NamespacesExcludeActive,
		"namespaces-exclude-active",
		"",
		"--namespaces-exclude-active=ns1,ns2,ns3",
	)

	f.BoolVar(
		&OrchestrationEnabled,
		"orchestration-enabled",
		true,
		"Enable Nova agent to apply scheduled workloads to this cluster (env: NOVA_ORCHESTRATION_ENABLED)",
	)

	f.BoolVar(
		&ReschedulingEnabled,
		"rescheduling-enabled",
		true,
		"Enable Nova agent to trigger rescheduling when workloads have insufficient resources (env: NOVA_RESCHEDULING_ENABLED)",
	)

	f.BoolVar(
		&AddNvidiaRuntimeClass,
		"add-nvidia-runtime-class",
		false,
		"Set Nova agent to add runtimeClassName:nvidia into workloads requiring nvidia GPU (env: ADD_NVIDIA_RUNTIME_CLASS)",
	)

	f.DurationVar(
		&RescheduleInitialDelay,
		"reschedule-initial-delay",
		0,
		"Minimum age of a schedule group before the agent triggers its "+
			"rescheduling (e.g. 90s); zero uses the agent default",
	)

	rootCmd.AddCommand(installAgentCmd)
	installAgentCmd.Flags().SetInterspersed(false)
}

func initUninstallAgent(rootCmd *cobra.Command, configFlags *genericclioptions.ConfigFlags) {
	uninstallAgentCmd := &cobra.Command{
		Use:   "agent [CLUSTER NAME]",
		Short: "Uninstall Nova Agent",
		Long: `
Remove all Nova Agent components from cluster.
`,
		RunE: func(cmd *cobra.Command, args []string) error {
			_, err := validateSingleArg(args, "agent")
			if err != nil {
				return err
			}

			clusterName := normalizeClusterName(args[0])

			if _, err = nova.CreateK8sClient(configFlags); err != nil {
				klog.Infof("Err -> %v", err)
				return err
			}

			ctx := cmd.Context()
			err = ctl.HelmUninstallAgent(
				ctx,
				*configFlags.Namespace,
				*configFlags.Context,
				"",
			)
			if err != nil {
				fmt.Println("Nova Agent uninstallation failed!")
				return err
			}

			origCtx := *configFlags.Context
			*configFlags.Context = "nova"
			crdClient, cpErr := newNovaCRDClient(configFlags)
			*configFlags.Context = origCtx
			if cpErr != nil {
				klog.Warningf("Could not create control plane CRD client to delete Cluster CR: %v", cpErr)
			} else {
				if err := ctl.DeleteAgentCRDFromCP(ctx, crdClient, clusterName); err != nil {
					klog.Warningf("Error deleting Cluster CR from control plane: %v", err)
				}
			}

			fmt.Println("Nova Agent uninstall initiated successfully.")
			fmt.Println("Please note: The uninstall is complete once all resources in workload cluster are deleted.")
			return nil
		},
		FParseErrWhitelist: cobra.FParseErrWhitelist{
			UnknownFlags: false,
		},
	}

	rootCmd.AddCommand(uninstallAgentCmd)
}
