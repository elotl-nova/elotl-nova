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

package e2etest

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	v1 "k8s.io/api/core/v1"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/kubernetes"
)

// return a condition function that indicates whether the given pod is
// currently running
func IsDeploymentReplicasAvailable(ctx context.Context, t *testing.T, c kubernetes.Interface, deployName, namespace string, replicas int32) wait.ConditionWithContextFunc {
	return func(_ context.Context) (bool, error) {
		deploy, err := c.AppsV1().Deployments(namespace).Get(ctx, deployName, metav1.GetOptions{})
		if err != nil {
			return false, err
		}

		if deploy.Status.AvailableReplicas == replicas {
			if t != nil {
				t.Logf("%s/%s available", namespace, deployName)
			}
			return true, nil
		}
		return false, nil
	}
}

func IsDeploymentDeleted(ctx context.Context, t *testing.T, c kubernetes.Interface, namespace, deployName string) wait.ConditionWithContextFunc {
	return func(_ context.Context) (bool, error) {
		_, err := c.AppsV1().Deployments(namespace).Get(ctx, deployName, metav1.GetOptions{})
		switch {
		case err == nil:
			return false, err
		case apierrors.IsNotFound(err):
			return true, nil
		default:
			return false, err
		}
	}
}

// Poll up to timeout seconds for pod to enter running state.
// Returns an error if the pod never enters the running state.
func WaitForDeploymentRunning(ctx context.Context, t *testing.T, c kubernetes.Interface, namespace, deployName string, replicas int32, timeout time.Duration) error {
	if t != nil {
		t.Logf("waiting for %s/%s reaching %v available replicas for %s", namespace, deployName, replicas, timeout)
	}
	return PollUntilTimeout(ctx, time.Second, timeout, true, IsDeploymentReplicasAvailable(ctx, t, c, deployName, namespace, replicas))
}

func WaitForObjectDeletion(ctx context.Context, t *testing.T, c kubernetes.Interface, namespace, deployName string, timeout time.Duration) error {
	t.Logf("waiting for %s/%s being deleted for %s", namespace, deployName, timeout)
	return PollUntilTimeout(ctx, time.Second, timeout, true, IsDeploymentDeleted(ctx, t, c, namespace, deployName))
}

func WaitForJobComplete(ctx context.Context, t *testing.T, c kubernetes.Interface, namespace, jobName string, timeout time.Duration) error {
	t.Logf("waiting for %s/%s succeed for %s", namespace, jobName, timeout)
	return PollUntilTimeout(ctx, time.Second, timeout, true, isJobSucceeded(ctx, t, c, namespace, jobName))
}

func WaitForPodInPhase(ctx context.Context, t *testing.T, c kubernetes.Interface, namespace, name string, phase v1.PodPhase, timeout time.Duration) error {
	t.Logf("waiting for pod %s/%s in phase %s for %s", namespace, name, phase, timeout)
	return PollUntilTimeout(ctx, time.Second, timeout, true, IsPodInPhase(ctx, t, c, namespace, name, phase))
}

func WaitForPodInPhasePoll(ctx context.Context, t *testing.T, c kubernetes.Interface, namespace, name string, phase v1.PodPhase, timeout time.Duration) error {
	t.Logf("waiting for pod %s/%s in phase %s for %s", namespace, name, phase, timeout)
	return PollUntilTimeout(ctx, 2*time.Second, timeout, false, IsPodInPhase(ctx, t, c, namespace, name, phase))
}

func IsPodInPhase(ctx context.Context, t *testing.T, c kubernetes.Interface, namespace string, name string, phase v1.PodPhase) wait.ConditionWithContextFunc {
	return func(_ context.Context) (bool, error) {
		pod, err := c.CoreV1().Pods(namespace).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		if pod.Status.Phase == phase {
			t.Logf("pod %s/%s is in phase %s", namespace, name, phase)
			return true, nil
		}
		return false, nil
	}
}

func isJobSucceeded(ctx context.Context, t *testing.T, c kubernetes.Interface, namespace, name string) wait.ConditionWithContextFunc {
	return func(_ context.Context) (bool, error) {
		job, err := c.BatchV1().Jobs(namespace).Get(ctx, name, metav1.GetOptions{})
		switch {
		case err != nil:
			return false, err
		case job.Status.Succeeded == 1:
			t.Logf("job %s/%s succeeded.", namespace, name)
			return true, nil
		case job.Status.Failed > 0:
			t.Logf("job %s/%s failed.", namespace, name)
			return false, nil
		default:
			return false, err
		}
	}
}

func SetSystestInstanceAsContainerName(ps v1.PodSpec, systestInstance string) []v1.Container {
	// we do this to add unique element to the pod spec
	// in a way that hash of pod spec of test X in systest instance Y and in systest instance Z
	// are different, so pod from test X in systest instance Y
	// cannot run on node started for pod from test X in systest instance Z
	containers := make([]v1.Container, len(ps.Containers))
	// Use our dockerhub secret to avoid getting rate limited by docker.io
	if ps.ImagePullSecrets == nil {
		ps.ImagePullSecrets = make([]v1.LocalObjectReference, 0)
	}
	ps.ImagePullSecrets = append(
		ps.ImagePullSecrets,
		v1.LocalObjectReference{Name: "dockerhub"},
	)

	for i, c := range ps.Containers {
		containerName := fmt.Sprintf("%s-%d", systestInstance, i)
		c.Name = containerName
		containers[i] = c
	}
	return containers
}

func PollUntilTimeout(ctx context.Context, interval time.Duration, timeout time.Duration, immediate bool, foo func(ctx context.Context) (bool, error)) error {
	if !immediate {
		fmt.Printf("sleeping for %s\n", interval.String())
		time.Sleep(interval)
	}
	timeoutChan := time.After(timeout)
	tick := time.NewTicker(interval)
	// Keep trying until we're timed out or got a result or got an error
	for {
		select {
		// Got a timeout! fail with a timeout error
		case <-timeoutChan:
			fmt.Println("timed out")
			return errors.New("timed out")
		// Got a tick, we should check on doSomething()
		case <-tick.C:
			done, err := foo(ctx)
			if done {
				if err == nil {
					fmt.Printf("DONE\n")
				} else {
					fmt.Printf("ERROR\n")
				}
				tick.Stop()
				return err
			}
		}
	}

}
