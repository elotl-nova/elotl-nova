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

//go:build envtest

package nova

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	clusterv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/cluster/v1alpha1"
	policyv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/policy/v1alpha1"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/klog/v2"
	controllerruntime "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
)

const (
	crdDirectory            = "../../manifests/nova/install/base/crds"
	cacheSyncTimeout        = 10 * time.Second
	eventuallyTimeout       = 3 * time.Second
	eventuallyTick          = 100 * time.Millisecond
	envtestDefaultNamespace = "default"
)

// loggerOnce ensures the global controller-runtime logger is set exactly once,
// even if StartEnvTest is called from multiple test goroutines.
var loggerOnce sync.Once

func initLogger() {
	loggerOnce.Do(func() {
		controllerruntime.SetLogger(klog.Background())
	})
}

// StartEnvTest creates and starts an envtest environment with the given CRD directories.
func StartEnvTest(t testing.TB, crdPaths ...string) (*envtest.Environment, *rest.Config) {
	t.Helper()

	initLogger()

	testEnv := &envtest.Environment{
		CRDDirectoryPaths: crdPaths,
	}

	cfg, err := testEnv.Start()
	if err != nil {
		t.Fatalf("envtest.Start() failed: %v", err)
	}

	t.Cleanup(func() {
		t.Log("Stopping envtest environment...")
		if err := testEnv.Stop(); err != nil {
			t.Errorf("envtest.Stop() failed: %v", err)
		}
	})

	return testEnv, cfg
}

// NewEnvtestScheme builds a *runtime.Scheme with all Nova CRD types registered.
// Use this when constructing a controller-runtime client directly (i.e. without
// a manager). If you are using ctrl.NewManager, pass this scheme to the manager
// options instead and let the manager handle registration.
func NewEnvtestScheme() *runtime.Scheme {
	s := runtime.NewScheme()

	if err := scheme.AddToScheme(s); err != nil {
		panic(err)
	}

	if err := clusterv1alpha1.Install(s); err != nil {
		panic(err)
	}
	if err := policyv1alpha1.Install(s); err != nil {
		panic(err)
	}

	return s
}

// newEnvtestClient starts an envtest environment and returns a fresh
// background context plus a direct controller-runtime client (no manager,
// no informer cache). Use this for plain CRUD-style CRD tests.
func newEnvtestClient(t *testing.T) (context.Context, client.Client) {
	t.Helper()
	_, cfg := StartEnvTest(t, crdDirectory)
	cl, err := client.New(cfg, client.Options{Scheme: NewEnvtestScheme()})
	require.NoError(t, err)
	return context.Background(), cl
}

// startManager creates a controller-runtime manager bound to cfg, starts it
// in a background goroutine.
func startManager(t *testing.T, cfg *rest.Config) (context.Context, client.Client) {
	t.Helper()

	mgr, err := controllerruntime.NewManager(cfg, controllerruntime.Options{
		Scheme: NewEnvtestScheme(),
	})
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	go func() {
		if err := mgr.Start(ctx); err != nil {
			t.Errorf("manager exited with error: %v", err)
		}
	}()

	syncCtx, syncCancel := context.WithTimeout(ctx, cacheSyncTimeout)
	defer syncCancel()
	require.True(t, mgr.GetCache().WaitForCacheSync(syncCtx), "cache failed to sync within %s", cacheSyncTimeout)

	return ctx, mgr.GetClient()
}

// ensureDefaultNamespace creates the "default" namespace.
func ensureDefaultNamespace(ctx context.Context, t *testing.T, cl client.Client) {
	t.Helper()
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: envtestDefaultNamespace}}
	if err := cl.Create(ctx, ns); err != nil {
		require.True(t, apierrors.IsAlreadyExists(err), "unexpected error creating namespace: %v", err)
	}
}

// newEnvtestCluster returns a minimal Cluster object.
func newEnvtestCluster(name string) *clusterv1alpha1.Cluster {
	return &clusterv1alpha1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec:       clusterv1alpha1.ClusterSpec{Name: name},
	}
}

// newEnvtestSchedulePolicy returns a minimal SchedulePolicy.
func newEnvtestSchedulePolicy(name string) *policyv1alpha1.SchedulePolicy {
	return &policyv1alpha1.SchedulePolicy{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec: policyv1alpha1.SchedulePolicySpec{
			ResourceSelectors: policyv1alpha1.ResourceSelectors{
				LabelSelectors: []metav1.LabelSelector{
					{MatchLabels: map[string]string{ScheduleLabelKey: "true"}},
				},
			},
			NamespaceSelector: metav1.LabelSelector{},
		},
	}
}

// Shared envtest environment for benchmarks.
var (
	benchCfg       *rest.Config
	startBenchOnce sync.Once
)

// startBenchEnv returns a *rest.Config backed by the shared benchmark envtest
// environment, starting it on the first call.
func startBenchEnv() *rest.Config {
	startBenchOnce.Do(func() {
		initLogger()

		e := &envtest.Environment{
			CRDDirectoryPaths: []string{crdDirectory},
		}
		cfg, err := e.Start()
		if err != nil {
			panic(fmt.Sprintf("bench envtest setup failed: %v", err))
		}
		benchCfg = cfg
	})
	return benchCfg
}
