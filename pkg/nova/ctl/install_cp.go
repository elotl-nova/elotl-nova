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
	"crypto/tls"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	novaresources "github.com/elotl-nova/elotl-nova/pkg/nova/resources"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/kubernetes"
	"k8s.io/klog/v2"
)

func InitControlPlaneDirectory(ctx context.Context, input *ProcessInput) error {
	currentUser, err := user.Current()
	if err != nil {
		return err
	}
	novaHomeDir := filepath.Join(currentUser.HomeDir, ".nova")

	if _, err := os.Stat(novaHomeDir); err != nil {
		if !os.IsNotExist(err) {
			return err
		}
		if err := os.MkdirAll(novaHomeDir, os.ModePerm); err != nil {
			return err
		}
	}

	fmt.Printf("Cluster name - %v\n", input.ClusterName)
	cpDir := filepath.Join(novaHomeDir, input.ClusterName)
	if err := os.MkdirAll(cpDir, os.ModePerm); err != nil {
		return err
	}

	input.cpDir = cpDir
	return nil
}

func ApplyKubeAPIServerObjects(
	ctx context.Context,
	input *ProcessInput,
) error {
	klog.V(2).Infof("Installing Nova Scheduler with Helm")

	var ns = input.Namespace
	var endpoints = strings.Split(
		input.CertsConfig.APIServerPublicEndpoint,
		",",
	)
	endpoints = slices.AppendSeq(
		endpoints,
		strings.SplitSeq(
			input.CertsConfig.ExtraAPIServerEndpoints,
			",",
		),
	)

	// On macOS with kind, Docker Desktop maps host ports through a VM.
	// The API server certificate must include 0.0.0.0 as a SAN so that
	// connectivity works from both the host and inside the kind
	// container.
	if runtime.GOOS == "darwin" &&
		strings.HasPrefix(input.kubeContext, "kind-") {
		endpoints = append(endpoints, "0.0.0.0")
	}

	var nodePort int32
	if endpointPatch := os.Getenv("APISERVER_ENDPOINT_PATCH"); endpointPatch != "" {
		host, portStr, err := net.SplitHostPort(endpointPatch)
		if err != nil {
			return err
		}
		if port, portErr := strconv.Atoi(portStr); portErr == nil {
			nodePort = int32(port)
		} else {
			return portErr
		}
		endpoints = append(endpoints, host)
	}

	dockerCreate, dockerUsername, dockerPassword :=
		GetDockerCredentials()
	if err := HelmInstallScheduler(ctx,
		ns,
		endpoints,
		nodePort,
		dockerCreate,
		dockerUsername,
		dockerPassword,
		input.SchedulerDockerImageRepository,
		input.SchedulerDockerImageTag,
		input.SchedulerImagePullPolicy,
		input.AgentDockerImageRepository,
		input.AgentDockerImageTag,
		input.AgentImagePullPolicy,
		input.schedulerValues,
		input.RollBack,
		input.kubeContext,
	); err != nil {
		klog.Errorf(
			"Unable to install etcd with Helm: %s", err)
		return err
	}

	klog.V(2).Infof("Waiting for apiserver deployment to be ready")
	if err := wait.PollUntilContextTimeout(
		ctx, time.Second, time.Minute*5, true,
		func(ctx context.Context) (bool, error) {
			klog.V(2).Infof(
				"Waiting for deployment %v to reach 1 replicas",
				novaresources.APIServerName,
			)
			deploy, err := input.ClusterClient.AppsV1().
				Deployments(ns).
				Get(ctx, novaresources.APIServerName,
					metav1.GetOptions{})
			if err != nil {
				return false, err
			}
			return deploy.Status.AvailableReplicas == 1, nil
		},
	); err != nil {
		return fmt.Errorf(
			"timeout waiting for ApiServer deployment: %s", err)
	}
	fmt.Printf("Kube API Server installed.\n")
	return nil
}

func ApplyAPIServerServiceEndpoint(
	ctx context.Context,
	input *ProcessInput,
) error {
	klog.V(2).Infof(
		"Waiting for LoadBalancer service to get external endpoint")
	apiServerEndpoint, err := waitForAPIServerService(
		ctx, input.ClusterClient, input.Namespace)
	if err != nil {
		return err
	}
	apiServerPublicEndpoint := apiServerEndpoint

	// On macOS, override the endpoint for KIND clusters or when
	// an explicit override is set via NOVA_API_PUBLIC_HOST_OVERRIDE.
	if runtime.GOOS == "darwin" {
		if override := os.Getenv("NOVA_API_PUBLIC_HOST_OVERRIDE"); override != "" {
			apiServerPublicEndpoint = override
		} else if strings.HasPrefix(input.kubeContext, "kind-") {
			klog.V(3).Infof(
				"--- On macos with KIND cluster, " +
					"setting APISERVER_PUBLIC_ENDPOINT " +
					"to 0.0.0.0 for docker network mapping")
			apiServerPublicEndpoint = "0.0.0.0"
		}
	}

	klog.V(3).Infof(
		"APISERVER_PUBLIC_ENDPOINT -> %v", apiServerPublicEndpoint)
	input.CertsConfig.APIServerPublicEndpoint =
		apiServerPublicEndpoint

	return nil
}

func WaitForNovaControlPlaneApi(
	ctx context.Context,
	input *ProcessInput,
) error {
	tr := &http.Transport{
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
	}
	client := &http.Client{
		Transport: tr,
		Timeout:   time.Second * 5,
	}

	return wait.PollUntilContextTimeout(
		ctx, time.Second*5, 8*time.Minute, true,
		func(ctx context.Context) (bool, error) {
			klog.V(2).Infof(
				"Waiting for Nova Control Plane's API Server's " +
					"public endpoint to be available... " +
					"On AWS, this will take a while...")

			req, err := http.NewRequestWithContext(ctx, "HEAD",
				fmt.Sprintf("https://%v",
					input.CertsConfig.APIServerPublicEndpoint), nil)
			if err != nil {
				return false, err
			}

			resp, err := client.Do(req)
			if err != nil {
				return false, nil
			}
			defer func() {
				if err := resp.Body.Close(); err != nil {
					klog.Warningf(
						"Error closing response body: %v", err)
				}
			}()

			return resp.StatusCode == 403, nil
		},
	)
}

func waitForAPIServerService(
	ctx context.Context,
	clientset *kubernetes.Clientset,
	namespace string,
) (string, error) {
	apiServerEndpoint := ""
	err := wait.PollUntilContextTimeout(
		ctx, time.Second*5, time.Second*90, true,
		func(_ context.Context) (bool, error) {
			klog.V(2).Infof(
				"Waiting for the external host of " +
					"Nova ApiServer to be ready...")
			done := false
			apiServerEndpointRes, err :=
				getApiServerEndpoint(ctx, clientset, namespace)
			if err != nil {
				return done, nil
			}
			if apiServerEndpointRes != "" {
				done = true
				apiServerEndpoint = apiServerEndpointRes
				return done, nil
			}
			return done, nil
		})

	if err != nil {
		return apiServerEndpoint, fmt.Errorf(
			"LoadBalancer service 'apiserver' failed to get "+
				"external IP/hostname: %s", err)
	}

	return apiServerEndpoint, err
}

func getApiServerEndpoint(
	ctx context.Context,
	clientset *kubernetes.Clientset,
	namespace string,
) (string, error) {
	service, err := clientset.CoreV1().Services(namespace).Get(
		ctx, novaresources.APIServerName, metav1.GetOptions{})
	if err != nil {
		klog.V(2).Infof("Error getting API Server. %v", err)
		return "", err
	}

	var hostname, ip string
	for _, ingress := range service.Status.LoadBalancer.Ingress {
		if ingress.Hostname != "" {
			hostname = ingress.Hostname
		}
		if ingress.IP != "" {
			ip = ingress.IP
		}
	}
	if hostname != "" {
		return hostname, nil
	}
	return ip, nil
}
