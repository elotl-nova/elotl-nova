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

package nova

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	clusterv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/cluster/v1alpha1"
	policyv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/policy/v1alpha1"
	"github.com/fatih/color"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/util/wait"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

type StatusMessage string

var (
	okStatus   = color.New(color.FgGreen, color.Bold).SprintFunc()("\u221A")  // √
	warnStatus = color.New(color.FgYellow, color.Bold).SprintFunc()("\u203C") // ‼
	failStatus = color.New(color.FgRed, color.Bold).SprintFunc()("\u00D7")    // ×
)

const (
	FlagNameHostingClusterNamespace               = "hosting-cluster-nova-namespace"
	FlagNameHostingClusterContext                 = "hosting-cluster-context"
	ReadyStatusMessage              StatusMessage = "Running"
	ContainerCreationStatusMessage  StatusMessage = "ContainerCreating"
	ErrorStatusMessage              StatusMessage = "not ready"
)

func RunStatusCmd(ctx context.Context, novaClient, hostingClient client.Client, wout io.Writer, timeout time.Duration, cpNamespace string) error {
	if err := controlPlaneStatus(ctx, hostingClient, wout, timeout, cpNamespace); err != nil {
		return err
	} else {
		_, _ = fmt.Fprintf(wout, "Nova Control Plane is healthy %s\n\n", okStatus)
	}
	if err := checkNovaCRDs(ctx, novaClient, wout, timeout); err != nil {
		return err
	} else {
		_, _ = fmt.Fprintf(wout, "All Nova Custom Resource Definitions installed %s\n\n", okStatus)
	}
	return nil
}

func controlPlaneStatus(ctx context.Context, c client.Client, wout io.Writer, timeout time.Duration, cpNamespace string) error {
	writer := &checkWriter{writer: wout, errs: []error{}}

	///// Control Plane CHECKS /////
	writer.write("Checking status of Nova Control Plane Components\n\n")

	///// API Server /////
	writer.write("* API Server status... ")

	if message, err := checkDeploymentAvailability(ctx, c, "component=apiserver", cpNamespace, timeout); err != nil {
		writer.write(fmt.Sprintf("%s %s\n", message, failStatus))
		writer.errs = append(writer.errs, fmt.Errorf("API Server not running %w", err))
	} else {
		writer.write(fmt.Sprintf("%s %s\n", message, okStatus))
	}

	// kube-controller-manager status
	writer.write("* Kube-controller-manager status... ")
	if message, err := checkDeploymentAvailability(ctx, c, "component=controller-manager", cpNamespace, timeout); err != nil {
		writer.write(fmt.Sprintf("%s %s\n", message, failStatus))
		writer.errs = append(writer.errs, fmt.Errorf("kube-controller-manager not running %w", err))
	} else {
		writer.write(fmt.Sprintf("%s %s\n", message, okStatus))
	}

	// ETCD status
	writer.write("* ETCD status... ")

	if message, err := checkStatefulSetAvailability(ctx, c, "app=etcd", cpNamespace, timeout); err != nil {
		writer.write(fmt.Sprintf("%s %s\n", message, failStatus))
		writer.errs = append(writer.errs, fmt.Errorf("etcd not running %w", err))
	} else {
		writer.write(fmt.Sprintf("%s %s\n", message, okStatus))
	}

	// check Nova-Scheduler running
	writer.write("* Nova scheduler status... ")
	if message, err := checkDeploymentAvailability(ctx, c, "component=nova-scheduler", cpNamespace, timeout); err != nil {
		writer.write(fmt.Sprintf("%s %s\n", message, failStatus))
		writer.errs = append(writer.errs, fmt.Errorf("nova-scheduler is not running. %w", err))
	} else {
		writer.write(fmt.Sprintf("%s %s\n", message, okStatus))
	}
	return writer.error()
}

type checkWriter struct {
	writer io.Writer
	errs   []error
}

func (c *checkWriter) write(s string) {
	_, _ = fmt.Fprint(c.writer, s)
}

func (c *checkWriter) error() error {
	if len(c.errs) == 0 {
		return nil
	}
	errMsg := make([]string, len(c.errs))
	for i, err := range c.errs {
		errMsg[i] = err.Error()
	}
	return errors.New("* " + strings.Join(errMsg, "* "))
}

func checkNovaCRDs(ctx context.Context, c client.Client, wout io.Writer, timeout time.Duration) error {
	///// CRD CHECKS /////
	writer := &checkWriter{writer: wout, errs: []error{}}
	checkClusters(ctx, c, writer, timeout)
	checkSchedulePolicies(ctx, c, writer, timeout)
	checkScheduleGroups(ctx, c, writer, timeout)
	return writer.error()
}

func isDeploymentFoundInNamespace(ctx context.Context, c client.Client, selector labels.Selector, namespace string) (breakChecks bool, err error) {
	deployList := &appsv1.DeploymentList{}
	listErr := c.List(ctx, deployList, &client.ListOptions{
		Namespace:     namespace,
		LabelSelector: selector,
	})
	if listErr != nil {
		return false, listErr
	}
	if len(deployList.Items) == 0 {
		return true, fmt.Errorf("(deployment not found in the %s namespace. Please check if your --hosting-cluster-namespace and --hosting-cluster-context flags are set correctly). ", namespace)
	}

	return false, nil
}

func isDeploymentContainerCreating(ctx context.Context, c client.Client, selector labels.Selector, namespace string) (breakChecks bool, err error) {
	podList := &corev1.PodList{}
	if err := c.List(ctx, podList, &client.ListOptions{
		Namespace:     namespace,
		LabelSelector: selector,
	}); err != nil {
		return false, err
	}

	for _, pod := range podList.Items {
		for _, containerStatus := range pod.Status.ContainerStatuses {
			if containerStatus.State.Waiting != nil && containerStatus.State.Waiting.Reason == "ContainerCreating" {
				return true, fmt.Errorf("deployment pods are in ContainerCreating state. Please wait for them to finish")
			}
		}
	}

	return false, nil
}

func isDeploymentUpAndRunning(ctx context.Context, c client.Client, selector labels.Selector, namespace string) (breakChecks bool, err error) {
	deployList := &appsv1.DeploymentList{}
	listErr := c.List(ctx, deployList, &client.ListOptions{
		Namespace:     namespace,
		LabelSelector: selector,
	})
	if listErr != nil {
		return false, listErr
	}
	for _, deploy := range deployList.Items {
		if DeploymentReplicasAvailableUpdatedAndReady(&deploy.Status) {
			return true, nil
		}
	}
	return false, nil
}

func checkDeploymentAvailability(ctx context.Context, c client.Client, labelSelector, namespace string, timeout time.Duration) (StatusMessage, error) {
	selector, err := labels.Parse(labelSelector)
	if err != nil {
		return ErrorStatusMessage, err
	}
	err = wait.PollUntilContextTimeout(ctx, time.Second, timeout, true, func(ctx context.Context) (bool, error) {
		if breakChecks, err := isDeploymentFoundInNamespace(ctx, c, selector, namespace); err != nil || breakChecks {
			return breakChecks, err
		}

		if breakChecks, err := isDeploymentContainerCreating(ctx, c, selector, namespace); err != nil || breakChecks {
			return breakChecks, err
		}

		if breakChecks, err := isDeploymentUpAndRunning(ctx, c, selector, namespace); err != nil || breakChecks {
			return breakChecks, err
		}

		return false, nil
	})
	if err != nil {
		return ErrorStatusMessage, err
	}
	return ReadyStatusMessage, err
}

func checkStatefulSetAvailability(ctx context.Context, c client.Client, labelsSelector, namespace string, timeout time.Duration) (StatusMessage, error) {
	selector, err := labels.Parse(labelsSelector)
	if err != nil {
		return ErrorStatusMessage, err
	}
	err = wait.PollUntilContextTimeout(ctx, time.Second, timeout, true, func(ctx context.Context) (bool, error) {
		ssList := &appsv1.StatefulSetList{}
		listErr := c.List(ctx, ssList, &client.ListOptions{
			Namespace:     namespace,
			LabelSelector: selector,
		})
		if listErr != nil {
			return false, listErr
		}
		if len(ssList.Items) == 0 {
			return true, fmt.Errorf(": (statefulset not found in the %s namespace. Please check if your --%s and --%s flags are set correctly)", namespace, FlagNameHostingClusterContext, FlagNameHostingClusterNamespace)
		}
		for _, statefulset := range ssList.Items {
			if StatefulSetReplicasEqualAndNonZero(&statefulset.Status) {
				return true, nil
			}
		}
		return false, nil

	})
	if err != nil {
		return ErrorStatusMessage, err
	}
	return ReadyStatusMessage, err
}

func checkClusters(ctx context.Context, c client.Client, writer *checkWriter, timeout time.Duration) {
	writer.write("Checking presence of Nova Custom Resource Definitions\n\n")
	writer.write("* Cluster CRD presence... ")
	clusterList := &clusterv1alpha1.ClusterList{}
	if err := wait.PollUntilContextTimeout(ctx, time.Second, timeout, true, func(ctx context.Context) (bool, error) {
		listErr := c.List(ctx, clusterList)
		if listErr != nil {
			return false, listErr
		}
		return true, nil
	}); err != nil {
		writer.write(fmt.Sprintf(" not installed %s\n", failStatus))
		writer.errs = append(writer.errs, fmt.Errorf("cluster CRD not installed %w", err))
	} else {
		writer.write(fmt.Sprintf("installed %s\n", okStatus))
	}
	if len(clusterList.Items) == 0 {
		writer.write(fmt.Sprintf("\t0 workload clusters connected %s\n", warnStatus))
		writer.write(fmt.Sprintf("\t\tplease connect at least one Cluster, otherwise Nova does not have a target cluster to run your workloads. " +
			"Connecting clusters can be done by running novactl install agent <cluster-name> in correct Kube context.\n"))
	}
	for _, cluster := range clusterList.Items {
		if IsClusterMarkedAsNotReady(&cluster) {
			writer.write(fmt.Sprintf("\t* Cluster %s connected but not ready %s\n", cluster.GetName(), warnStatus))
		} else {
			writer.write(fmt.Sprintf("\t* Cluster %s connected and ready %s\n", cluster.GetName(), okStatus))
		}
	}
}

func checkSchedulePolicies(ctx context.Context, c client.Client, writer *checkWriter, timeout time.Duration) {
	writer.write("* SchedulePolicy CRD presence...")
	policyList := &policyv1alpha1.SchedulePolicyList{}
	if err := wait.PollUntilContextTimeout(ctx, time.Second, timeout, true, func(ctx context.Context) (bool, error) {
		listErr := c.List(ctx, policyList)
		if listErr != nil {
			return false, listErr
		}
		return true, nil
	}); err != nil {
		writer.write(fmt.Sprintf(" not installed %s\n", failStatus))
		writer.errs = append(writer.errs, fmt.Errorf("ScheduledPolicy CRD not installed %w", err))
	} else {
		writer.write(fmt.Sprintf(" installed %s\n", okStatus))
	}
	if len(policyList.Items) == 0 {
		writer.write(fmt.Sprintf("\t* 0 SchedulePolicies defined %s\n", warnStatus))
		writer.write(fmt.Sprintf("\t\tplease create at least one SchedulePolicy, "+
			"otherwise Nova does not know where to run your workloads. "+
			"SchedulePolicy spec: %s\n", "https://docs.elotl.co/nova/intro"))
	} else {
		writer.write(fmt.Sprintf("\t* %d SchedulePolicies defined %s\n", len(policyList.Items), okStatus))
	}
}

func checkScheduleGroups(ctx context.Context, c client.Client, writer *checkWriter, timeout time.Duration) {
	writer.write("* ScheduleGroup CRD presence...")
	groupList := &policyv1alpha1.ScheduleGroupList{}
	if err := wait.PollUntilContextTimeout(ctx, time.Second, timeout, true, func(ctx context.Context) (bool, error) {
		listErr := c.List(ctx, groupList)
		if listErr != nil {
			return false, listErr
		}
		return true, nil
	}); err != nil {
		writer.write(fmt.Sprintf(" not installed %s\n", failStatus))
		writer.errs = append(writer.errs, fmt.Errorf("ScheduledGroup CRD not installed %w", err))
	} else {
		writer.write(fmt.Sprintf(" installed %s\n", okStatus))
	}
}
