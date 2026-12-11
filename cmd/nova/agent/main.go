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
	"errors"
	"flag"
	"fmt"
	"net/http"
	_ "net/http/pprof"
	"os"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"time"

	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	"github.com/prometheus/client_golang/prometheus/promhttp"

	nimv1alpha1 "github.com/NVIDIA/k8s-nim-operator/api/apps/v1alpha1"
	clusterv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/cluster/v1alpha1"
	policyv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/policy/v1alpha1"
	elotlclientset "github.com/elotl-nova/elotl-nova/pkg/generated/clientset/versioned"
	clusterlisterv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/generated/listers/cluster/v1alpha1"
	"github.com/elotl-nova/elotl-nova/pkg/kubernetes"
	"github.com/elotl-nova/elotl-nova/pkg/nova"
	novaresources "github.com/elotl-nova/elotl-nova/pkg/nova/resources"
	rayv1 "github.com/ray-project/kuberay/ray-operator/apis/ray/v1"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	apiserver "k8s.io/apiserver/pkg/server"
	informers "k8s.io/client-go/informers"
	k8s "k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/cache"
	"k8s.io/klog/v2"

	controllerruntime "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
)

var (
	BuildTime    string
	BuildCommit  string
	BuildVersion string
)

// flags
var (
	clusterName               string
	cpKubeConfig              string
	workloadClusterKubeConfig string
	namespace                 string
	namespacesExcludeActive   string
	periodDuration            time.Duration
	orchestrationEnabled      bool
	reschedulingEnabled       bool
	addNvidiaRuntimeClass     bool
	rescheduleInitialDelay    time.Duration
	kubeAPIQPS                float32
	kubeAPIBurst              int
)

func main() {
	if err := setupFlags(); err != nil {
		if err == flag.ErrHelp {
			return
		}
		klog.Fatal(err)
	}
	if err := run(); err != nil {
		klog.Fatal(err)
	}
}

func allSynced(m map[reflect.Type]bool) bool {
	for _, ok := range m {
		if !ok {
			return false
		}
	}
	return true
}

func fatalOnErr(err error, msg string, args ...string) {
	if err != nil {
		klog.FatalfDepth(1, msg, args, err)
	}
}

// parseNamespaceExclusion parses a comma-separated namespace list into a set.
func parseNamespaceExclusion(namespacesExcludeActive string) map[string]struct{} {
	if namespacesExcludeActive == "" {
		return make(map[string]struct{})
	}
	klog.Infof("namespaces exclude active set to %s", namespacesExcludeActive)
	parts := strings.Split(namespacesExcludeActive, ",")
	ns := make(map[string]struct{}, len(parts))
	for _, name := range parts {
		ns[strings.TrimSpace(name)] = struct{}{}
	}
	return ns
}

// startBackgroundServers launches controller managers, metrics, and pprof servers.
func startBackgroundServers(ctx context.Context, cpControllerManager, workloadControllerManager controllerruntime.Manager) {
	go func() {
		klog.Infof("Starting control plane controller manager")
		if err := cpControllerManager.Start(ctx); err != nil {
			klog.Fatalf("cannot start cpControllerManager: %s", err)
		}
	}()

	go func() {
		klog.Infof("starting workload cluster controller manager")
		if err := workloadControllerManager.Start(ctx); err != nil {
			klog.Fatalf("cannot start workloadControllerManager: %s", err)
		}
	}()
	go func() {
		// Use a dedicated mux so pprof (registered on DefaultServeMux by its
		// init) is not exposed on the metrics port. pprof is only served when
		// NOVA_PPROF_ADDR is set below.
		metricsMux := http.NewServeMux()
		metricsMux.Handle("/metrics", promhttp.Handler())
		if err := http.ListenAndServe(":9090", metricsMux); err != nil {
			klog.Fatalf("Cannot start a server: %s", err)
		}
	}()

	if pprofAddr := os.Getenv("NOVA_PPROF_ADDR"); pprofAddr != "" {
		klog.Infof("starting pprof server on %s", pprofAddr)
		runtime.SetMutexProfileFraction(100)
		runtime.SetBlockProfileRate(10_000)
		go func() {
			if err := http.ListenAndServe(pprofAddr, nil); err != nil {
				klog.Errorf("pprof server error: %v", err)
			}
		}()
	}
}

func run() error { // nolint:cyclop
	ctx := apiserver.SetupSignalContext()

	workloadClusterClient, workloadClusterConfig, err := kubernetes.
		NewClientAndConfigWithRateLimits(
			workloadClusterKubeConfig, kubeAPIQPS, kubeAPIBurst,
		)
	controllerruntime.SetLogger(klog.Background())
	fatalOnErr(err, "cannot create workload cluster client:")

	_, cpConfig, err := kubernetes.NewClientAndConfigWithRateLimits(
		cpKubeConfig, kubeAPIQPS, kubeAPIBurst,
	)
	fatalOnErr(err, "cannot load control plane config:")

	controlPlaneClientset, err := k8s.NewForConfig(cpConfig)
	fatalOnErr(err, "cannot create control plane clientset:")

	klog.Infof("sending cluster info")
	workloadClusterClientSet := k8s.NewForConfigOrDie(workloadClusterConfig)

	controlPlaneClusterClient := elotlclientset.NewForConfigOrDie(cpConfig)

	metrics := nova.NewAgentMetrics()

	cluster, err := controlPlaneClusterClient.ClusterV1alpha1().Clusters().Get(ctx, clusterName, metav1.GetOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		fatalOnErr(err, fmt.Sprintf("cannot get Cluster %s:", clusterName))
	}
	if namespacesExcludeActive == "" {
		namespacesExcludeActive = os.Getenv("NOVA_NAMESPACES_EXCLUDE_ACTIVE")
	}
	if os.Getenv("NOVA_ORCHESTRATION_ENABLED") == "false" {
		orchestrationEnabled = false
	}
	if os.Getenv("NOVA_RESCHEDULING_ENABLED") == "false" {
		reschedulingEnabled = false
	}
	if os.Getenv("ADD_NVIDIA_RUNTIME_CLASS") == "true" {
		addNvidiaRuntimeClass = true
	}
	if apierrors.IsNotFound(err) {
		clusterDetails, err := nova.GetClusterDetails(ctx, workloadClusterClientSet, namespace, namespacesExcludeActive)
		fatalOnErr(err, fmt.Sprintf("failed reading details from cluster nodes for %s:", clusterName))
		_, err = nova.CreateCluster(ctx, controlPlaneClusterClient, clusterName, clusterDetails)
		fatalOnErr(err, fmt.Sprintf("failed to create cluster %s;", clusterName))
	} else {
		klog.Infof("cluster already exists %s", clusterName)
		existingNamespacesExcludeActiveStr := nova.GetClusterNamespacesExcludeActiveStr(cluster)
		if namespacesExcludeActive != "" && namespacesExcludeActive != existingNamespacesExcludeActiveStr {
			klog.Warningf("Ignoring NOVA_NAMESPACES_EXCLUDE_ACTIVE (%s); using value from existing cluster annotation (%s)",
				namespacesExcludeActive, existingNamespacesExcludeActiveStr)
		}
		namespacesExcludeActive = existingNamespacesExcludeActiveStr
	}

	cpConfig, err = nova.EnsureClusterRegistered(ctx, controlPlaneClientset, clusterName, cpKubeConfig, namespace)
	fatalOnErr(err, "cluster registration failed:")

	// Rebuild the typed control-plane clientset with the agent's own registered
	// credentials now that registration is complete. The clientset created above
	// used the bootstrap kubeconfig (which is required to register), but leaving
	// it in place would let subsequent Cluster-CRD operations run as the
	// bootstrap admin instead of the agent's service account.
	controlPlaneClusterClient = elotlclientset.NewForConfigOrDie(cpConfig)

	// need a controller manager from control plane for watching schedule objects
	cpControllerManager, err := controllerruntime.NewManager(cpConfig, controllerruntime.Options{
		LivenessEndpointName:   "/healthz",
		ReadinessEndpointName:  "/readyz",
		HealthProbeBindAddress: fmt.Sprintf(":%d", novaresources.ProbesPort),
		Metrics:                metricsserver.Options{BindAddress: "0"},
	})
	fatalOnErr(err, "cannot create control plane controller manager:")
	if err := cpControllerManager.AddHealthzCheck("healthz", healthz.Ping); err != nil {
		fatalOnErr(err, "unable to set up health check:")
	}
	if err := cpControllerManager.AddReadyzCheck("readyz", healthz.Ping); err != nil {
		fatalOnErr(err, "unable to set up ready check:")
	}

	controlPlaneClient := cpControllerManager.GetClient()

	// need a separate controller manager from workload cluster for watching workload objects
	workloadControllerManager, err := controllerruntime.NewManager(workloadClusterConfig, controllerruntime.Options{
		LivenessEndpointName:   "/healthz",
		ReadinessEndpointName:  "/readyz",
		HealthProbeBindAddress: fmt.Sprintf(":%d", novaresources.WorkloadClusterProbesPort),
		Metrics:                metricsserver.Options{BindAddress: "0"},
	})
	fatalOnErr(err, "cannot create workload controller manager:")
	if err := workloadControllerManager.AddHealthzCheck("healthz", healthz.Ping); err != nil {
		fatalOnErr(err, "unable to set up health check:")
	}
	if err := workloadControllerManager.AddReadyzCheck("readyz", healthz.Ping); err != nil {
		fatalOnErr(err, "unable to set up ready check:")
	}

	err = clusterv1alpha1.Install(controlPlaneClient.Scheme())
	fatalOnErr(err, "cannot install cluster v1alpha1 scheme:")
	err = policyv1alpha1.Install(controlPlaneClient.Scheme())
	fatalOnErr(err, "cannot install policy v1alpha1 scheme:")
	err = rayv1.AddToScheme(controlPlaneClient.Scheme())
	if err != nil {
		klog.Warningf("rayv1 add to scheme failed %s", err)
	}
	err = nimv1alpha1.AddToScheme(controlPlaneClient.Scheme())
	if err != nil {
		klog.Warningf("nimv1alpha1 add to scheme failed %s", err)
	}

	crInformer, err := cpControllerManager.GetCache().GetInformer(ctx, &clusterv1alpha1.Cluster{})
	fatalOnErr(err, "getting cluster informer from cache failed")
	sharedInformer, ok := crInformer.(cache.SharedIndexInformer)
	if !ok {
		klog.Fatal("cluster informer does not implement SharedIndexInformer")
	}
	clusterLister := clusterlisterv1alpha1.NewClusterLister(sharedInformer.GetIndexer())

	eventRecorder, err := nova.NewQuietEventRecorder(ctx, cpConfig, cpControllerManager.GetScheme(), cpControllerManager.GetLogger(), "nova-agent")
	fatalOnErr(err, "creating event recorder failed")
	statusControllerFactory := nova.NewStatusControllerFactory(
		workloadControllerManager,
		workloadClusterClient,
		controlPlaneClient,
		controlPlaneClusterClient,
		clusterName,
		eventRecorder,
		metrics,
		clusterLister,
		reschedulingEnabled,
		rescheduleInitialDelay,
	)
	err = nova.WatchWorkloadClusterCRDDeletions(ctx, workloadControllerManager, statusControllerFactory)
	fatalOnErr(err, "cannot watch workload cluster CRD deletions:")

	mapper := workloadControllerManager.GetRESTMapper()
	eventGVR := schema.GroupVersionResource{Group: "events.k8s.io", Version: "v1", Resource: "events"}
	// eventGVR needed to detect LunaNoNodeAddRqstEventName event; resources this cluster does not serve are skipped below
	watchedGVRs := slices.Concat(nova.WatchedGVRs, nova.OptionalWatchedGVRs, []schema.GroupVersionResource{eventGVR})
	for _, gvr := range watchedGVRs {
		gvk, err := mapper.KindFor(gvr)
		if err != nil {
			if meta.IsNoMatchError(err) {
				klog.Warningf("skipping watch for %s: not available on this cluster: %v", gvr, err)
				continue
			}
			fatalOnErr(err, "cannot resolve GVK for watched resource:")
		}
		err = statusControllerFactory.AddControllerForGvk(gvk)
		fatalOnErr(err, "cannot add status controller for GVK:")
	}
	err = nova.NewScheduleController(
		workloadClusterClient,
		controlPlaneClient,
		controlPlaneClusterClient,
		clusterName,
		statusControllerFactory,
		eventRecorder,
		metrics,
		clusterLister,
		orchestrationEnabled,
		addNvidiaRuntimeClass,
	).WithControllerManager(cpControllerManager)
	fatalOnErr(err, "cannot register schedule controller:")

	workloadClusterInformerFactory := informers.NewSharedInformerFactory(workloadClusterClientSet, 0)
	defer workloadClusterInformerFactory.Shutdown()
	nodeInformer := workloadClusterInformerFactory.Core().V1().Nodes()
	nodeLister := nodeInformer.Lister()
	podLister := workloadClusterInformerFactory.Core().V1().Pods().Lister()
	deploymentLister := workloadClusterInformerFactory.Apps().V1().Deployments().Lister()
	// Invalidate the per-cluster throttle on any node change so that taint,
	// label, or capacity updates are reflected in the next reconcile tick
	// rather than waiting up to fullReconcileInterval.
	if _, err := nodeInformer.Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc:    func(_ any) { nova.InvalidateFullReconcile(clusterName) },
		UpdateFunc: func(_, _ any) { nova.InvalidateFullReconcile(clusterName) },
		DeleteFunc: func(_ any) { nova.InvalidateFullReconcile(clusterName) },
	}); err != nil {
		klog.Errorf("Failed to add node event handler: %v", err)
	}
	workloadClusterInformerFactory.Start(ctx.Done())
	if synced := workloadClusterInformerFactory.WaitForCacheSync(ctx.Done()); !allSynced(synced) {
		klog.Warning("workload cluster informer caches did not fully sync; node/pod lister may return incomplete data")
	}

	namespaceExclusionSet := parseNamespaceExclusion(namespacesExcludeActive)

	err = (&nova.ClusterController{
		ControlPlaneClusterClient: controlPlaneClusterClient,
		WorkloadClusterClient:     workloadClusterClientSet,
		CPClient:                  controlPlaneClient,
		ClusterName:               clusterName,
		NamespacesExcludeActive:   namespaceExclusionSet,
		Period:                    periodDuration,
		NodeLister:                nodeLister,
		PodLister:                 podLister,
		DeploymentLister:          deploymentLister,
	}).WithControllerManager(cpControllerManager)
	fatalOnErr(err, "cannot register cluster controller:")

	// Must run before startBackgroundServers: once the manager starts, it can
	// call ClusterController.Reconcile immediately, which needs
	// ReadinessLimiter already initialized.
	nova.Initialize(ctx)
	defer nova.Shutdown()

	startBackgroundServers(ctx, cpControllerManager, workloadControllerManager)

	<-ctx.Done()

	klog.Infof("Stopped agent")
	return nil
}

func setupFlags() error {
	// (Paweł): turns out that marrying any go CLI lib with klog and others
	// is just too much boilerplate and distraction for little to none value.
	// Reversed to plain go std lib flag.
	var versionFlag bool
	fs := flag.NewFlagSet("", flag.ContinueOnError)
	klog.InitFlags(fs)
	fs.BoolVar(&versionFlag, "version", false, "print version and exit")
	fs.StringVar(&cpKubeConfig, "control-plane-kubeconfig", "", "Path to a control-plane kubeconfig")
	fs.StringVar(&workloadClusterKubeConfig, "cluster-kubeconfig", "", "Path to a workload cluster kubeconfig")
	fs.StringVar(&clusterName, "cluster-name", "", "Name of the workload cluster")
	fs.StringVar(&namespace, "namespace", "elotl", "Namespace in which agent is run")
	fs.StringVar(&namespacesExcludeActive, "namespaces-exclude-active", "", "Comma-separated list of namespaces to exclude from active status (env: NOVA_NAMESPACES_EXCLUDE_ACTIVE)")
	fs.DurationVar(&periodDuration, "loop-period", 10*time.Second, "Cluster controller loop period duration")
	fs.BoolVar(&orchestrationEnabled, "orchestration-enabled", true, "Enable Nova agent to apply scheduled workloads to this cluster (env: NOVA_ORCHESTRATION_ENABLED)")
	fs.BoolVar(&reschedulingEnabled, "rescheduling-enabled", true, "Enable Nova agent to trigger rescheduling when workloads have insufficient resources (env: NOVA_RESCHEDULING_ENABLED)")
	fs.BoolVar(&addNvidiaRuntimeClass, "add-nvidia-runtime-class", false, "Set Nova agent to add runtimeClassName:nvidia into workloads requiring nvidia GPU (env: ADD_NVIDIA_RUNTIME_CLASS)")
	fs.DurationVar(
		&rescheduleInitialDelay,
		"reschedule-initial-delay",
		nova.RescheduleInitialDelay,
		"Minimum age of a schedule group before the agent triggers its rescheduling",
	)
	kubernetes.Float32Var(
		fs,
		&kubeAPIQPS,
		"kube-api-qps",
		kubernetes.DefaultKubeAPIQPS,
		"Maximum sustained queries per second to the Kubernetes API server",
	)
	fs.IntVar(
		&kubeAPIBurst,
		"kube-api-burst",
		kubernetes.DefaultKubeAPIBurst,
		"Maximum burst of queries to the Kubernetes API server",
	)
	err := fs.Parse(os.Args[1:])
	if err == flag.ErrHelp {
		fs.Usage()
		return err
	}
	if err != nil {
		printUsage()
		return err
	}
	if versionFlag {
		fmt.Printf("%s (git: %s) built: %s\n", BuildVersion, BuildCommit, BuildTime)
		os.Exit(0)
	}
	if cpKubeConfig == "" {
		// scheduler will always run outside MCP cluster
		return errors.New("please pass --control-plane-kubeconfig=<path>")
	}
	if clusterName == "" {
		return errors.New("please set --cluster-name")
	}

	if cpKubeConfig == workloadClusterKubeConfig {
		return errors.New("path set in --control-plane-kubeconfig and --cluster-kubeconfig cannot be the same")
	}

	return nil
}

func printUsage() {
	version := fmt.Sprintf("%s (git: %s) built: %s", BuildVersion, BuildCommit, BuildTime)
	fmt.Printf("NAME:\n   "+
		"nova-agent - nova multi-cluster agent\n\n"+
		"VERSION:\n   %s\n\n", version)
	flag.PrintDefaults()
}
