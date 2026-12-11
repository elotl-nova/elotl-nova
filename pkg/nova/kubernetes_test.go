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
	"io"
	"net"
	"net/url"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	clienttesting "k8s.io/client-go/testing"
)

func testAgentTokenSecret() *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      AgentKubeConfigSecretName("cluster-a"),
			Namespace: "elotl",
		},
		Data: map[string][]byte{
			"ca.crt": []byte("ca-data"),
			"token":  []byte("token-data"),
		},
	}
}

// Regression test for review task P0-1: the registration poll must keep waiting
// while the agent token Secret does not exist yet (it is created asynchronously
// by the control plane's ClusterRegistrationController after the agent creates
// its Cluster object) instead of aborting the 360s wait on the first NotFound.
func TestGetCAandServiceAccountTokenKeepsPollingOnNotFound(t *testing.T) {
	calls := 0
	client := k8sfake.NewClientset()
	client.PrependReactor("get", "secrets", func(_ clienttesting.Action) (bool, runtime.Object, error) {
		calls++
		if calls == 1 {
			// Registration still in flight: the Secret is not created yet.
			return true, nil, apierrors.NewNotFound(
				schema.GroupResource{Resource: "secrets"}, AgentKubeConfigSecretName("cluster-a"))
		}
		return true, testAgentTokenSecret(), nil
	})

	ca, token, err := getCAandServiceAccountToken(context.Background(), client, "cluster-a", "elotl")

	require.NoError(t, err)
	assert.Equal(t, []byte("ca-data"), ca)
	assert.Equal(t, []byte("token-data"), token)
	assert.GreaterOrEqual(t, calls, 2, "poll should have retried after NotFound")
}

// Non-retryable errors (e.g. bad credentials) must still fail fast rather than
// spinning until the 360s deadline.
func TestGetCAandServiceAccountTokenFailsFastOnNonRetryableError(t *testing.T) {
	client := k8sfake.NewClientset()
	client.PrependReactor("get", "secrets", func(_ clienttesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(
			schema.GroupResource{Resource: "secrets"}, "", errors.New("denied"))
	})

	done := make(chan struct{})
	var err error
	go func() {
		defer close(done)
		_, _, err = getCAandServiceAccountToken(context.Background(), client, "cluster-a", "elotl")
	}()

	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("getCAandServiceAccountToken did not fail fast on a non-retryable error")
	}
	require.Error(t, err)
}

func TestIsTransientRegistrationError(t *testing.T) {
	retryable := []error{
		apierrors.NewNotFound(schema.GroupResource{Resource: "secrets"}, "x"),
		apierrors.NewTooManyRequests("slow down", 1),
		apierrors.NewTimeoutError("timeout", 1),
		apierrors.NewServerTimeout(schema.GroupResource{Resource: "secrets"}, "get", 1),
		apierrors.NewServiceUnavailable("unavailable"),
		apierrors.NewInternalError(errors.New("boom")),
	}
	for _, err := range retryable {
		assert.Truef(t, isTransientRegistrationError(err), "expected %v to be retryable", err)
	}

	notRetryable := []error{
		apierrors.NewForbidden(schema.GroupResource{Resource: "secrets"}, "", errors.New("denied")),
		apierrors.NewBadRequest("bad request"),
		errors.New("some other error"),
	}
	for _, err := range notRetryable {
		assert.Falsef(t, isTransientRegistrationError(err), "expected %v not to be retryable", err)
	}
}

// Transport-level failures (the control-plane API server or its load balancer
// briefly dropping connections) must be treated as retryable; client-go does
// not retry them, so aborting here would reintroduce the early exit this branch
// removes.
func TestIsTransientRegistrationErrorOnNetworkErrors(t *testing.T) {
	retryable := []error{
		&net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED},
		&net.OpError{Op: "read", Net: "tcp", Err: syscall.ECONNRESET},
		&url.Error{Op: "Get", URL: "https://cp.example", Err: io.ErrUnexpectedEOF},
	}
	for _, err := range retryable {
		assert.Truef(t, isTransientRegistrationError(err), "expected %v to be retryable", err)
	}
}

// The poll must survive a transport error and still return the Secret once the
// control plane recovers.
func TestGetCAandServiceAccountTokenKeepsPollingOnNetworkError(t *testing.T) {
	calls := 0
	client := k8sfake.NewClientset()
	client.PrependReactor("get", "secrets", func(_ clienttesting.Action) (bool, runtime.Object, error) {
		calls++
		if calls == 1 {
			return true, nil, &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}
		}
		return true, testAgentTokenSecret(), nil
	})

	ca, token, err := getCAandServiceAccountToken(context.Background(), client, "cluster-a", "elotl")

	require.NoError(t, err)
	assert.Equal(t, []byte("ca-data"), ca)
	assert.Equal(t, []byte("token-data"), token)
	assert.GreaterOrEqual(t, calls, 2, "poll should have retried after a connection error")
}

// When the wait times out after only retryable errors, the caller must still be
// able to see the underlying cause instead of just the deadline.
func TestGetCAandServiceAccountTokenReportsLastTransientError(t *testing.T) {
	client := k8sfake.NewClientset()
	client.PrependReactor("get", "secrets", func(_ clienttesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewTooManyRequests("slow down", 1)
	})

	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	_, _, err := getCAandServiceAccountToken(ctx, client, "cluster-a", "elotl")

	require.Error(t, err)
	assert.Contains(t, err.Error(), "slow down", "last transient error should be reported")
}
