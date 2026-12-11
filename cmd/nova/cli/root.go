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
	"embed"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	controllerruntime "sigs.k8s.io/controller-runtime"

	"k8s.io/klog/v2"

	"github.com/spf13/cobra"
	"github.com/spf13/cobra/doc"
	"k8s.io/cli-runtime/pkg/genericclioptions"
)

//go:embed kubectl_templates/*.gotemplate
var kubectlTemplates embed.FS

var (
	KubernetesConfigFlags *genericclioptions.ConfigFlags
)

func RootCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:           "kubectl-nova",
		Short:         "kubectl nova is a tool for installing Nova Control Plane, connecting workload clusters to Nova Control Plane, troubleshooting existing installation etc.",
		Long:          `.`,
		SilenceErrors: true,
		SilenceUsage:  true,
		CompletionOptions: cobra.CompletionOptions{
			DisableDefaultCmd: true,
		},
		Version: fmt.Sprintf("%s (git: %s) built: %s", BuildVersion, BuildCommit, BuildTime),
		FParseErrWhitelist: cobra.FParseErrWhitelist{
			UnknownFlags: false,
		},
	}

	controllerruntime.SetLogger(klog.Background())

	// Initialize klog flags and add them to the command
	klog.InitFlags(flag.CommandLine)
	cmd.PersistentFlags().AddGoFlagSet(flag.CommandLine)

	KubernetesConfigFlags = genericclioptions.NewConfigFlags(false)
	initKubectlInstallCommand(cmd)
	getCmd := initGetCommand(cmd)
	initGetClusterCommand(getCmd, KubernetesConfigFlags)
	initGetDeploymentCommand(getCmd, KubernetesConfigFlags)
	initGetSchedulegroupCommand(getCmd, KubernetesConfigFlags)
	initGetKubeConfigCommand(getCmd, KubernetesConfigFlags)
	initInstallCmd(cmd, KubernetesConfigFlags)
	initStatusCmd(cmd, KubernetesConfigFlags)
	initUninstallCmd(cmd, KubernetesConfigFlags)

	generateDocs(cmd)

	return cmd
}

func InitAndExecute() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := RootCmd().ExecuteContext(ctx)
	cancel()
	if err != nil {
		fmt.Println(err)
	}

	// Flush klog logs before exiting
	klog.Flush()

	// Exit non-zero on failure so scripts using `set -e` stop at the failing command.
	if err != nil {
		os.Exit(1)
	}
}

func generateDocs(cmd *cobra.Command) {
	// generate docs
	if os.Getenv("NOVACTL_DOCS_AUTOGENERATE") != "" {
		err := doc.GenMarkdownTreeCustom(cmd, "docs/KubectlNovaReference", func(filename string) string {
			const fmTemplate = `---
title: %s
description: %s command documentation
---
`
			name := strings.TrimSuffix(filepath.Base(filename), ".md")
			name = strings.ReplaceAll(name, "_", " ")
			name = strings.ReplaceAll(name, "kubectl-nova", "kubectl nova")
			return fmt.Sprintf(fmTemplate, name, name)
		}, func(name string) string {
			return "./" + name
		})
		if err != nil {
			klog.Fatal(err)
		}
	}
}
