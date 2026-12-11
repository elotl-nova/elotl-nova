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

func schedulerValuesFromEnv(
	gcpProjectID, gcpAccessKeyPath string,
) map[string]any {
	if gcpProjectID == "" {
		gcpProjectID = os.Getenv("GCE_PROJECT_ID")
	}
	values := map[string]any{
		"jit": map[string]any{
			"enterStandbyEnable":    os.Getenv("NOVA_IDLE_ENTER_STANDBY_ENABLE"),
			"enterStandbySecs":      os.Getenv("NOVA_IDLE_ENTER_STANDBY_SECS"),
			"deleteStandbyCluster":  os.Getenv("NOVA_DELETE_CLUSTER_IN_STANDBY"),
			"createClusterIfNeeded": os.Getenv("NOVA_CREATE_CLUSTER_IF_NEEDED"),
			"maxCreatedClusters":    os.Getenv("NOVA_MAX_CREATED_CLUSTERS"),
			// Address the scheduler uses to reach the nova-jit-helper on
			// the Kind host; the chart only sets KIND_HOST_ADDRESS when
			// this is non-empty.
			"kindHostAddress": os.Getenv("NOVA_JIT_KIND_HOST_ADDRESS"),
			// Points the chart at an existing Secret holding the bearer
			// token for the nova-jit-helper; when empty the variable is
			// not injected and helper calls fail with 401.
			"helperAuthTokenExistingSecret": os.Getenv("NOVA_JIT_HELPER_AUTH_TOKEN_SECRET"),
		},
		"cloud": map[string]any{
			"awsAccessKeyId":     os.Getenv("AWS_ACCESS_KEY_ID"),
			"awsSecretAccessKey": os.Getenv("AWS_SECRET_ACCESS_KEY"),
			"gceAccessKey":       os.Getenv("GCE_ACCESS_KEY"),
			"gcpProjectId":       gcpProjectID,
			"gcpAccessKey":       gcpAccessKeyPath,
			"azureClientId":      os.Getenv("AZURE_CLIENT_ID"),
			"azureClientSecret":  os.Getenv("AZURE_CLIENT_SECRET"),
			"azureTenantId":      os.Getenv("AZURE_TENANT_ID"),
		},
		"apiserverEndpointPatch": os.Getenv("APISERVER_ENDPOINT_PATCH"),
		"alertWebhook": map[string]any{
			// Points the chart at an existing Secret holding the bearer
			// token for the /alert-webhook endpoint; when empty the
			// variable is not injected and the endpoint rejects all
			// requests.
			"authTokenExistingSecret": os.Getenv("NOVA_ALERT_WEBHOOK_AUTH_TOKEN_SECRET"),
		},
		// e2e/profiling only: when empty the chart leaves pprof disabled.
		"pprofAddr": os.Getenv("NOVA_SCHEDULER_PPROF_ADDR"),
	}
	// These booleans default to the chart's own values.yaml defaults
	// (all false) when unset, so only override them when the env var is
	// explicitly provided - an unconditional overwrite with the "" zero
	// value would otherwise mask any future change to a chart default.
	setBoolFromEnv := func(key, envVar string) {
		if v := os.Getenv(envVar); v != "" {
			values[key] = v == "true"
		}
	}
	setBoolFromEnv("lunaManagementEnabled", "NOVA_LUNA_MANAGEMENT_ENABLED")
	setBoolFromEnv("multiClusterCapacity", "NOVA_MULTI_CLUSTER_CAPACITY")
	setBoolFromEnv("skipCapacityRelocate", "NOVA_SKIP_CAPACITY_RELOCATE")
	setBoolFromEnv("checkSingleClusterCapacity", "NOVA_CHECK_SINGLE_CLUSTER_CAPACITY")
	if v := os.Getenv("NOVA_CAPACITY_RESERVATION_TTL"); v != "" {
		values["capacityReservationTTL"] = v
	}
	if v := os.Getenv("NOVA_DRA_IGNORED_DEVICE_CLASSES"); v != "" {
		values["draIgnoredDeviceClasses"] = strings.Split(v, ",")
	}
	if was := workloadAwareSchedulingValuesFromEnv(); len(was) > 0 {
		values["workloadAwareScheduling"] = was
	}
	return values
}

// workloadAwareSchedulingValuesFromEnv returns the chart's scheduler.workloadAwareScheduling values set by
// environment variables. Each unset variable leaves the chart's default.
func workloadAwareSchedulingValuesFromEnv() map[string]any {
	was := map[string]any{}
	if v := os.Getenv("NOVA_WORKLOAD_AWARE_SCHEDULING"); v != "" {
		was["enabled"] = v == "true"
	}
	for key, envVar := range map[string]string{
		"minKubernetesVersion": "NOVA_WORKLOAD_AWARE_SCHEDULING_MIN_K8S_VERSION",
		"featureGates":         "NOVA_WORKLOAD_AWARE_SCHEDULING_FEATURE_GATES",
		"runtimeConfig":        "NOVA_WORKLOAD_AWARE_SCHEDULING_RUNTIME_CONFIG",
	} {
		if v := os.Getenv(envVar); v != "" {
			was[key] = v
		}
	}
	return was
}

func initInstallControlPlane(rootCmd *cobra.Command, configFlags *genericclioptions.ConfigFlags) {
	installCPCmd := &cobra.Command{
		Use:     "control-plane --context=[hosting cluster context]  [CLUSTER NAME]",
		Aliases: []string{"cp"},
		Short:   "Install a new Nova Control Plane in the hosting cluster",
		Long:    installControlPlaneLong,
		Example: installControlPlaneExample,
		RunE: func(cmd *cobra.Command, args []string) error {
			clusterName, err := validateSingleArg(args, "control plane")
			if err != nil {
				return err
			}

			// env variables used only for running e2e tests
			agentDockerImageTag := os.Getenv("AGENT_IMAGE_TAG")
			agentDockerImageRepository := os.Getenv("AGENT_IMAGE_REPO")
			extraAPIServerEndpoints := os.Getenv("EXTRA_API_SERVER_ENDPOINTS")

			hostingClusterClient, err := nova.CreateK8sClient(configFlags)
			if err != nil {
				klog.Infof("Err -> %v", err)
				return err
			}

			ctx := cmd.Context()
			opts := ctl.ControlPlaneInstallOptions{
				KubeContext:                    *configFlags.Context,
				Namespace:                      *configFlags.Namespace,
				Name:                           clusterName,
				RollBack:                       RollbackFailedInstall,
				AgentDockerImageTag:            agentDockerImageTag,
				AgentDockerImageRepository:     agentDockerImageRepository,
				AgentImagePullPolicy:           AgentImagePullPolicy.AsPullPolicy(),
				SchedulerDockerImageTag:        SchedulerDockerImageTag,
				SchedulerDockerImageRepository: SchedulerDockerImageRepository,
				SchedulerImagePullPolicy:       SchedulerImagePullPolicy.AsPullPolicy(),
				CertsConfig: ctl.CertsConfig{
					ExtraAPIServerEndpoints: extraAPIServerEndpoints,
				},
				SchedulerValues: schedulerValuesFromEnv(GCPProjectID, GCPAccessKeyPath),
			}

			fmt.Println("Installing Nova Control Plane... 🪄")
			err = ctl.InstallControlPlane(ctx, hostingClusterClient, opts)
			if err != nil {
				fmt.Println("")
				color.Red("Nova Control Plane installation failed with error: %v\n", err)
				fmt.Printf("Before retrying install, make sure you run uninstall with:\n")
				fmt.Printf("	kubectl nova --context [hosting-cluster-context] uninstall control-plane %v\n", clusterName)
				fmt.Println("Please visit https://docs.elotl.co/nova/troubleshooting/ for tips on troubleshooting.")
				fmt.Println("")
				color.Blue("We would love to help you troubleshoot what might have gone wrong with your install.")
				color.Blue("Please join us on our Slack channel: http://tinyurl.com/slack-elotl")
				color.Blue("Or email us at info@elotl.co")
				color.Blue("Your participation is invaluable to us and helps us improve our product for you. Thank you!")
				fmt.Println("")
				return err
			}

			fmt.Println("")
			color.Green("Nova Control Plane components installed! 🚀 \n")
			fmt.Println("")
			fmt.Println("To get a kubeconfig for the Nova API server, run:")
			fmt.Println("    kubectl nova get kubeconfig")
			fmt.Println("")
			color.Blue("Thank you for deploying and using Nova! Your participation is invaluable to us.")
			color.Blue("If you have any feedback, questions, or simply want to engage further:")
			color.Blue("Please join us on our Slack channel: http://tinyurl.com/slack-elotl")
			color.Blue("Or email us at info@elotl.co")
			color.Blue("Your input helps us improve our product for you. Thank you!")
			fmt.Println("")
			return nil
		},
		FParseErrWhitelist: cobra.FParseErrWhitelist{
			UnknownFlags: false,
		},
	}

	var f = installCPCmd.Flags()

	f.StringVar(
		&SchedulerDockerImageRepository,
		"image-repository",
		NovaSchedulerImageRepository,
		"",
	)

	f.StringVar(
		&SchedulerDockerImageTag,
		"image-tag",
		BuildVersion,
		"",
	)

	f.Var(
		&SchedulerImagePullPolicy,
		"image-pull-policy",
		"--image-pull-policy=Always",
	)

	f.StringVar(
		&GCPProjectID,
		"gcp-project-id",
		"",
		"GCP Project ID. Set for Nova Control Plane running in GKE.",
	)

	f.StringVar(
		&GCPAccessKeyPath,
		"gcp-access-key",
		"",
		"GCP access key JSON file path. Set for Nova Control Plane running in GKE.",
	)

	rootCmd.AddCommand(installCPCmd)
	installCPCmd.Flags().SetInterspersed(false)

}

func initUninstallControlPlane(rootCmd *cobra.Command, configFlags *genericclioptions.ConfigFlags) {
	uninstallCPCmd := &cobra.Command{
		Use:     "control-plane --context=[hosting cluster context] [CLUSTER NAME]",
		Aliases: []string{"cp"},
		Short:   "Uninstall Nova Control Plane",
		Long: `
Remove all Nova Control Plane components from cluster.
`,
		RunE: func(cmd *cobra.Command, args []string) error {
			clusterName, err := validateSingleArg(args, "control plane")
			if err != nil {
				return err
			}

			hostingClusterClient, err := nova.CreateK8sClient(configFlags)
			if err != nil {
				klog.Infof("Err -> %v", err)
				return err
			}

			ctx := cmd.Context()
			err = ctl.UninstallControlPlane(ctx, hostingClusterClient, ctl.ControlPlaneUninstallOptions{
				KubeContext: *configFlags.Context,
				Namespace:   *configFlags.Namespace,
				Name:        clusterName,
			})
			if err != nil {
				fmt.Println("Nova Control Plane uninstallation failed.")
				fmt.Println("")
				color.Blue("We would love to help you troubleshoot what might have gone wrong with your uninstall.")
				color.Blue("Please join us on our Slack channel: http://tinyurl.com/slack-elotl")
				color.Blue("Or email us at info@elotl.co")
				color.Blue("Your participation is invaluable to us and helps us improve our product for you. Thank you!")
				fmt.Println("")
				return err
			}
			fmt.Println("Nova Control Plane uninstall initiated successfully.")
			fmt.Println("Please note: The uninstall is complete once all resources in hosting cluster are deleted.")
			fmt.Println("")
			color.Blue("Thank you for deploying and using Nova! Your participation is invaluable to us.")
			color.Blue("If you have any feedback, questions, or simply want to engage further:")
			color.Blue("Please join us on our Slack channel: http://tinyurl.com/slack-elotl")
			color.Blue("Or email us at info@elotl.co")
			color.Blue("Your input helps us improve our product for you. Thank you!")
			fmt.Println("")
			return nil
		},
		FParseErrWhitelist: cobra.FParseErrWhitelist{
			UnknownFlags: false,
		},
	}

	rootCmd.AddCommand(uninstallCPCmd)
}
