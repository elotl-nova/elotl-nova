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
	"time"

	"github.com/spf13/cobra"

	elotlclientset "github.com/elotl-nova/elotl-nova/pkg/generated/clientset/versioned"
	"k8s.io/cli-runtime/pkg/genericclioptions"
)

var (
	AgentDockerImageTag            string
	AgentDockerImageRepository     string
	AgentImagePullPolicy           = DefaultImagePullPolicy
	SchedulerDockerImageTag        string
	SchedulerDockerImageRepository string
	SchedulerImagePullPolicy       = DefaultImagePullPolicy
	GCPProjectID                   string
	GCPAccessKeyPath               string
	Namespace                      string
	RollbackFailedInstall          bool
	NamespacesExcludeActive        string
	OrchestrationEnabled           = true
	ReschedulingEnabled            = true
	AddNvidiaRuntimeClass          = false
	RescheduleInitialDelay         time.Duration
)

const (
	installControlPlaneLong = `
Install new Nova Control Plane.

Installs Nova Control Plane components in current cluster, outputs configuration to Nova home directory at ~/.nova
`
	installControlPlaneExample = `
  Start Nova Control Plane with default configuration:

      kubectl nova install control-plane nova-cp
`
	installAgentLong = `
Install new Nova Agent.

Installs Nova Agent components in current cluster making it part of Nova Workload Fleet in current Nova Control Plane.
`
	installAgentExample = `
  Start Nova Agent in current cluster with default configuration:

      kubectl nova install agent nova-agent-1

  Start Nova Agent in some other context using specific version:

      kubectl nova --context some-other-context install agent --image-tag v0.5.0 nova-agent-2
`
)

func initInstallCmd(rootCmd *cobra.Command, configFlags *genericclioptions.ConfigFlags) {
	installCmd := &cobra.Command{
		Use:   "install [COMPONENT]",
		Short: "Install new Nova Control Plane or connect a new workload cluster to Nova Control Plane",
		RunE: func(cmd *cobra.Command, args []string) error {
			return cmd.Help()
		},
		FParseErrWhitelist: cobra.FParseErrWhitelist{
			UnknownFlags: false,
		},
	}

	var pf = installCmd.PersistentFlags()

	pf.StringVar(
		configFlags.Namespace,
		"namespace",
		"elotl",
		"",
	)

	pf.StringVar(
		configFlags.Context,
		"context",
		"",
		"",
	)

	pf.BoolVar(
		&RollbackFailedInstall,
		"rollback",
		false,
		"Rollback changes made during installation in case it fails.",
	)

	initInstallControlPlane(installCmd, configFlags)
	initInstallAgent(installCmd, configFlags)
	rootCmd.AddCommand(installCmd)
	installCmd.Flags().SetInterspersed(false)
}

func initUninstallCmd(rootCmd *cobra.Command, configFlags *genericclioptions.ConfigFlags) {
	uninstallCmd := &cobra.Command{
		Use:   "uninstall [component]",
		Short: "Uninstall Nova Control Plane or disconnect a workload cluster from Nova Control Plane",
		RunE: func(cmd *cobra.Command, args []string) error {
			return cmd.Help()
		},
		FParseErrWhitelist: cobra.FParseErrWhitelist{
			UnknownFlags: false,
		},
	}

	var pf = uninstallCmd.PersistentFlags()

	pf.StringVar(
		configFlags.Namespace,
		"namespace",
		"elotl",
		"",
	)

	pf.StringVar(
		configFlags.Context,
		"context",
		"",
		"",
	)

	initUninstallControlPlane(uninstallCmd, configFlags)
	initUninstallAgent(uninstallCmd, configFlags)
	rootCmd.AddCommand(uninstallCmd)
	uninstallCmd.Flags().SetInterspersed(false)
}

func newNovaCRDClient(configFlags *genericclioptions.ConfigFlags) (elotlclientset.Interface, error) {
	config, err := configFlags.ToRESTConfig()
	if err != nil {
		return nil, err
	}
	return elotlclientset.NewForConfig(config)
}
