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

package ctl

import (
	"context"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/kubernetes"
)

type ControlPlaneInstallOptions struct {
	KubeContext                    string
	Namespace                      string
	Name                           string
	RollBack                       bool
	AgentDockerImageTag            string
	AgentDockerImageRepository     string
	AgentImagePullPolicy           corev1.PullPolicy
	SchedulerDockerImageTag        string
	SchedulerDockerImageRepository string
	SchedulerImagePullPolicy       corev1.PullPolicy
	CertsConfig                    CertsConfig
	SchedulerValues                map[string]any
}

type ControlPlaneUninstallOptions struct {
	KubeContext string
	Namespace   string
	Name        string
}

func InstallControlPlane(
	ctx context.Context,
	hostingClient *kubernetes.Clientset,
	opts ControlPlaneInstallOptions,
) error {
	input := ProcessInput{
		Namespace:                      opts.Namespace,
		ClusterName:                    opts.Name,
		ClusterClient:                  hostingClient,
		kubeContext:                    opts.KubeContext,
		AgentDockerImageTag:            opts.AgentDockerImageTag,
		AgentDockerImageRepository:     opts.AgentDockerImageRepository,
		AgentImagePullPolicy:           opts.AgentImagePullPolicy,
		SchedulerDockerImageTag:        opts.SchedulerDockerImageTag,
		SchedulerDockerImageRepository: opts.SchedulerDockerImageRepository,
		SchedulerImagePullPolicy:       opts.SchedulerImagePullPolicy,
		CertsConfig:                    opts.CertsConfig,
		schedulerValues:                opts.SchedulerValues,
		RollBack:                       opts.RollBack,
	}

	err := installControlPlane(ctx, &input)
	if err != nil && opts.RollBack {
		err = uninstallControlPlane(ctx, &input)
	}
	return err
}

func UninstallControlPlane(
	ctx context.Context,
	hostingClient *kubernetes.Clientset,
	opts ControlPlaneUninstallOptions,
) error {
	input := ProcessInput{
		Namespace:     opts.Namespace,
		ClusterClient: hostingClient,
		kubeContext:   opts.KubeContext,
	}
	return uninstallControlPlane(ctx, &input)
}
