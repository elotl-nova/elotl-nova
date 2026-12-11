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
	"flag"
	"fmt"
	"net/http"
	_ "net/http/pprof"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"

	corelisters "k8s.io/client-go/listers/core/v1"

	nimv1alpha1 "github.com/NVIDIA/k8s-nim-operator/api/apps/v1alpha1"
	novawebhook "github.com/elotl-nova/elotl-nova/pkg/nova/webhook"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	rayv1 "github.com/ray-project/kuberay/ray-operator/apis/ray/v1"
	apiextensionsclientset "k8s.io/apiextensions-apiserver/pkg/client/clientset/clientset"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	apiserver "k8s.io/apiserver/pkg/server"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/cache"
	"k8s.io/client-go/tools/leaderelection"
	"k8s.io/client-go/tools/leaderelection/resourcelock"
	"k8s.io/klog/v2"
	controllerruntime "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	"sigs.k8s.io/controller-runtime/pkg/webhook"

	clusterv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/cluster/v1alpha1"
	policyv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/policy/v1alpha1"
	recoveryv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/apis/recovery/v1alpha1"
	clusterlisterv1alpha1 "github.com/elotl-nova/elotl-nova/pkg/generated/listers/cluster/v1alpha1"

	elotlk8s "github.com/elotl-nova/elotl-nova/pkg/kubernetes"
	"github.com/elotl-nova/elotl-nova/pkg/nova"
	novaresources "github.com/elotl-nova/elotl-nova/pkg/nova/resources"
	"github.com/elotl-nova/elotl-nova/pkg/nova/scheduler"

	elotlclientset "github.com/elotl-nova/elotl-nova/pkg/generated/clientset/versioned"
)

var (
	kubeconfig                 string
	standbyClusters            bool
	idleEnterStandby           time.Duration
	delClusterInStandby        bool
	createClusters             bool
	maxCreatedClusters         int
	BuildVersion               string
	NovaAgentImageRepository   string
	rbacControllerEnabled      bool
	lunaManagementEnabled      bool
	multiClusterCapacity       bool
	workloadAwareScheduling    bool
	skipCapacityRelocate       bool
	checkSingleClusterCapacity bool
	capacityReservationTTL     time.Duration
	draIgnoredDeviceClasses    string
	podNamespace               string
	apiserverEndpointPatch     string
	agentImageRepo             string
	agentImageTag              string
	rescheduleInitialDelay     time.Duration
	createCRDs                 bool
	kubeAPIQPS                 float32
	kubeAPIBurst               int
)

// Note: Could consider making these values configurable
const (
	lunaManagementKey   = "elotl-luna"
	lunaManagementValue = "true"
)

func registerClusterStandbyFlags(fs *flag.FlagSet) {
	idleStandbyEnable, _ := strconv.ParseBool(os.Getenv("NOVA_IDLE_ENTER_STANDBY_ENABLE")) // false if "" or err
	fs.BoolVar(&standbyClusters, "standby-clusters", idleStandbyEnable, "Enable idle standby clusters feature (env: NOVA_IDLE_ENTER_STANDBY_ENABLE)")
	idleStandbySecs := 3600
	idleStandbySecsArg := os.Getenv("NOVA_IDLE_ENTER_STANDBY_SECS")
	if idleStandbySecsArg != "" {
		idleSecs, err := strconv.Atoi(idleStandbySecsArg)
		if err != nil {
			klog.Fatal("Bad value for env var NOVA_IDLE_ENTER_STANDBY_SECS", err)
		}
		idleStandbySecs = idleSecs
	}
	fs.DurationVar(&idleEnterStandby, "idle-enter-standby-secs", time.Duration(idleStandbySecs)*time.Second, "if standbyClusters, idle secs before cluster put in standby (env: NOVA_IDLE_ENTER_STANDBY_SECS)")
	delInStandby, _ := strconv.ParseBool(os.Getenv("NOVA_DELETE_CLUSTER_IN_STANDBY")) // false if "" or err
	fs.BoolVar(&delClusterInStandby, "delete-standby-cluster", delInStandby, "Delete cluster in standby state rather than scale down its nodes (env: NOVA_DELETE_CLUSTER_IN_STANDBY)")
	createClusterIfNeeded, _ := strconv.ParseBool(os.Getenv("NOVA_CREATE_CLUSTER_IF_NEEDED")) // false if "" or err
	fs.BoolVar(&createClusters, "create-clusters", createClusterIfNeeded, "Create nova workload cluster if needed; put in delete-standby when idle (env: NOVA_CREATE_CLUSTER_IF_NEEDED)")
	maxNumCreatedClusters := 10
	maxCreatedClustersArg := os.Getenv("NOVA_MAX_CREATED_CLUSTERS")
	if maxCreatedClustersArg != "" {
		maxCreated, err := strconv.Atoi(maxCreatedClustersArg)
		if err != nil {
			klog.Fatal("Bad value for env var NOVA_MAX_CREATED_CLUSTERS", err)
		}
		maxNumCreatedClusters = maxCreated
	}
	fs.IntVar(&maxCreatedClusters, "max-created-clusters", maxNumCreatedClusters, "if createClusters, maximum number that can be created (env: NOVA_MAX_CREATED_CLUSTERS)")
}

func parseAndValidateFlags() {
	if createClusters {
		if !standbyClusters || !delClusterInStandby {
			klog.Errorf("not enabling create clusters since it requires that standby clusters and delete cluster in standby be enabled")
			createClusters = false
		}
	}
	klog.Infof("standbyClusters=%v, idleEnterStandby=%v, delClusterInStandby=%v, createClusters=%v, maxCreatedClusters=%v", standbyClusters, idleEnterStandby, delClusterInStandby, createClusters, maxCreatedClusters)
}

func getLeaderElectionConfFromEnv() (string, string) {
	podID := os.Getenv("POD_ID")
	if podID == "" {
		podID, _ = os.Hostname()
	}
	lockNamespace := os.Getenv("LOCK_NAMESPACE")
	if lockNamespace == "" {
		lockNamespace = "default"
	}
	return podID, lockNamespace
}

func setDefaultsFromEnv() {
	if podNamespace == "" {
		podNamespace = os.Getenv("POD_NAMESPACE")
	}
	if apiserverEndpointPatch == "" {
		apiserverEndpointPatch = os.Getenv("APISERVER_ENDPOINT_PATCH")
	}
	if agentImageRepo == "" {
		agentImageRepo = os.Getenv("AGENT_IMAGE_REPO")
	}
	if agentImageRepo == "" {
		agentImageRepo = NovaAgentImageRepository
	}
	if agentImageTag == "" {
		agentImageTag = os.Getenv("AGENT_IMAGE_TAG")
	}
	if agentImageTag == "" {
		agentImageTag = BuildVersion
	}
}

func main() {
	ctx := apiserver.SetupSignalContext()

	nova.Initialize(ctx)
	defer nova.Shutdown()

	fs := flag.NewFlagSet("", flag.ContinueOnError)
	klog.InitFlags(fs)
	fs.StringVar(&kubeconfig, "kubeconfig", "",
		"Paths to a kubeconfig. Only required if out-of-cluster.")
	fs.BoolVar(&rbacControllerEnabled, "rbac-controller-enabled", false,
		"enables rbac controller which creates needed RBAC objects in Nova Control Plane")
	fs.BoolVar(&lunaManagementEnabled, "luna-management-enabled", false,
		"enables adding luna management label to all object pod configurations")
	fs.BoolVar(&workloadAwareScheduling, "workload-aware-scheduling", false,
		"the Nova API server serves the Workload-Aware Scheduling APIs (scheduling.k8s.io/v1beta1 Workload and "+
			"PodGroup): wait for them at startup, rather than watch them only if served at that moment")
	fs.BoolVar(&multiClusterCapacity, "multi-cluster-capacity", false,
		"enables nova capacity-based group placement to use capacity from more than one cluster")
	fs.BoolVar(&skipCapacityRelocate, "skip-capacity-relocate", false,
		"do not relocate capacity-based group from current cluster solely to get more resources")
	fs.BoolVar(&checkSingleClusterCapacity, "check-single-cluster-capacity", false,
		"for capacity-based group placement with single target cluster candidate, check that cluster for sufficient resources")
	fs.DurationVar(&capacityReservationTTL, "capacity-reservation-ttl", nova.DefaultCapacityReservationTTL,
		"how long capacity-based group placement reserves a placed group's resources on its target cluster(s) until "+
			"the cluster's reported availability is expected to reflect them; 0s disables reservations")
	fs.StringVar(&draIgnoredDeviceClasses, "dra-ignored-device-classes", "",
		"comma-separated DRA device classes whose requests capacity-based placement treats as satisfied "+
			"rather than unsatisfiable; Nova only checks capacity for "+nova.NvidiaDRAGPUDeviceClass+" and "+
			nova.NvidiaDRAMIGDeviceClass+" (\""+nova.IgnoreAllDRADeviceClasses+"\" ignores all other classes, "+
			"and claims missing from the control plane)")
	fs.StringVar(&podNamespace, "pod-namespace", "", "Namespace of the scheduler pod (env: POD_NAMESPACE)")
	fs.StringVar(&apiserverEndpointPatch, "apiserver-endpoint-patch", "", "Patch for the API server endpoint (env: APISERVER_ENDPOINT_PATCH)")
	fs.StringVar(&agentImageRepo, "agent-image-repo", NovaAgentImageRepository, "Nova agent image repository (env: AGENT_IMAGE_REPO)")
	fs.StringVar(&agentImageTag, "agent-image-tag", BuildVersion, "Nova agent image tag (env: AGENT_IMAGE_TAG)")
	fs.DurationVar(
		&rescheduleInitialDelay,
		"reschedule-initial-delay",
		0,
		"Minimum age of a schedule group before JIT-installed Nova agents trigger "+
			"its rescheduling (e.g. 90s); zero uses the agent default",
	)
	fs.BoolVar(&createCRDs, "create-crds", false, "Install CRDs on startup instead of relying on novactl")
	elotlk8s.Float32Var(
		fs,
		&kubeAPIQPS,
		"kube-api-qps",
		60,
		"Maximum sustained queries per second to the Kubernetes API server",
	)
	fs.IntVar(
		&kubeAPIBurst,
		"kube-api-burst",
		90,
		"Maximum burst of queries to the Kubernetes API server",
	)
	registerClusterStandbyFlags(fs)
	controllerruntime.SetLogger(klog.Background())

	klog.Infof("nova-scheduler version %s", BuildVersion)

	err := fs.Parse(os.Args[1:])
	if err != nil {
		klog.Fatal(err)
	}

	parseAndValidateFlags()
	setDefaultsFromEnv()
	nova.SetIgnoredDRADeviceClasses(strings.Split(draIgnoredDeviceClasses, ","))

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

	podID, lockNamespace := getLeaderElectionConfFromEnv()
	hostingConfig, err := rest.InClusterConfig()
	fatalOnErr(err, "getting inClusterConfig failed")
	k8sClient, err := kubernetes.NewForConfig(hostingConfig)
	fatalOnErr(err, "configuring inCluster client failed")

	resourceLockName := "nova-scheduler-resource-lock"

	var lock = &resourcelock.LeaseLock{
		LeaseMeta: metav1.ObjectMeta{
			Name:      resourceLockName,
			Namespace: lockNamespace,
		},
		Client: k8sClient.CoordinationV1(),
		LockConfig: resourcelock.ResourceLockConfig{
			Identity: podID,
		},
	}
	serveWebhookEndpoints(ctx)

	leaderelection.RunOrDie(ctx, leaderelection.LeaderElectionConfig{
		Lock:          lock,
		LeaseDuration: 15 * time.Second,
		RenewDeadline: 10 * time.Second,
		RetryPeriod:   2 * time.Second,
		Callbacks: leaderelection.LeaderCallbacks{
			OnStartedLeading: func(ctx context.Context) {
				runMain(ctx)
			},
			OnStoppedLeading: func() {
				klog.Infoln("Stopped leading")
			},
			OnNewLeader: func(identity string) {
				if identity == podID {
					klog.Info("I am a new leader")
				} else {
					klog.V(4).Infoln("New leader ", identity, "elected")
				}
			},
		},
		ReleaseOnCancel: true,
		Name:            resourceLockName,
	})

}

func warnIfJITHelperAuthMissing() {
	// KIND_HOST_ADDRESS enables the JIT Kind path, which calls the
	// nova-jit-helper service on the host; that service requires a bearer token.
	// Only warn when JIT cluster create or delete is enabled: the chart always
	// sets KIND_HOST_ADDRESS, so an unconditional warning would fire on installs
	// that never call the helper.
	if (createClusters || delClusterInStandby) &&
		os.Getenv("KIND_HOST_ADDRESS") != "" && os.Getenv("HOST_EXECUTE_AUTH_TOKEN") == "" {
		klog.Warningf("KIND_HOST_ADDRESS is set but HOST_EXECUTE_AUTH_TOKEN is not; " +
			"nova-jit-helper requests will fail with an authentication error")
	}
}

func runMain(ctx context.Context) {
	warnIfJITHelperAuthMissing()
	// this loads kubeconfig in the following order
	// --kubeconfig flag
	// KUBECONFIG env var
	// In-cluster config if running in cluster
	// $HOME/.kube/config
	config := GetConfigOrDie()
	elotlk8s.ApplyQPSBurst(config, kubeAPIQPS, kubeAPIBurst)

	cpClient, cpClientSet := controlPlaneClients(config)

	hostingConfig, err := rest.InClusterConfig()
	fatalOnErr(err, "getting inClusterConfig failed")
	hostingClient, err := client.New(hostingConfig, client.Options{})
	fatalOnErr(err, "getting inClusterClient failed")

	ns := podNamespace

	if err := waitForNovaAPIServer(ctx, cpClientSet); err != nil {
		klog.Fatalf("Nova API server did not become reachable: %v", err)
	}

	if rbacControllerEnabled {
		rbacController, err := nova.NewControlPlaneRBACController(ctx, cpClient, hostingClient, ns, "/var/serving-cert/ca.crt/ca.crt", apiserverEndpointPatch)
		fatalOnErr(err, "creating ControlPlaneRBACController failed")
		go wait.UntilWithContext(ctx, func(ctx context.Context) {
			if err := nova.RBACLimiter.Submit(func() {
				rbacController.Sync()
			}); err != nil {
				klog.Errorf("Failed to submit RBAC sync task: %v", err)
			}
		}, time.Second*45)
	}

	if createCRDs {
		if err := ensureCRDs(ctx, cpClient); err != nil {
			klog.Fatalf("Ensuring CRDs failed: %v", err)
		}
	}

	runPreFlightCheck(ctx, cpClient, cpClientSet, hostingClient)

	controllerManager, err := controllerruntime.NewManager(config, controllerruntime.Options{})
	fatalOnErr(err, "creating ControllerManager failed")

	k8sClient := controllerManager.GetClient()
	fatalOnErr(clusterv1alpha1.Install(k8sClient.Scheme()), "installing cluster scheme failed")
	fatalOnErr(policyv1alpha1.Install(k8sClient.Scheme()), "installing policy scheme failed")
	fatalOnErr(recoveryv1alpha1.Install(k8sClient.Scheme()), "installing recovery scheme failed")
	err = rayv1.AddToScheme(k8sClient.Scheme())
	if err != nil {
		klog.Warningf("rayv1 add to scheme failed %s", err)
	}
	err = nimv1alpha1.AddToScheme(k8sClient.Scheme())
	if err != nil {
		klog.Warningf("nimv1alalpha1 add to scheme failed %s", err)
	}

	klog.Infof("starting cluster readiness reconciler")
	// (Pawel): should we make it configurable?
	agentDeadline := time.Second * 120

	jitAgentImageRef := &nova.DockerImageRef{
		Repository: agentImageRepo,
		Tag:        agentImageTag,
	}
	klog.Infof("agent image repo: %s, agent image tag: %s", jitAgentImageRef.Repository, jitAgentImageRef.Tag)

	crInformer, err := controllerManager.GetCache().GetInformer(ctx, &clusterv1alpha1.Cluster{})
	fatalOnErr(err, "getting cluster informer from cache failed")
	sharedInformer, ok := crInformer.(cache.SharedIndexInformer)
	if !ok {
		klog.Fatal("cluster informer does not implement SharedIndexInformer")
	}
	clusterLister := clusterlisterv1alpha1.NewClusterLister(sharedInformer.GetIndexer())

	go wait.UntilWithContext(ctx, func(ctx context.Context) {
		if err := nova.ReadinessLimiter.SubmitWithContext(func(ctx context.Context) {
			err := nova.ReconcileClustersReadiness(
				ctx,
				k8sClient,
				agentDeadline,
				standbyClusters,
				idleEnterStandby,
				delClusterInStandby,
				jitAgentImageRef,
				rescheduleInitialDelay,
				clusterLister,
			)
			if err != nil {
				klog.Warningf("error reconciling clusters readiness: %s", err)
			}
		}); err != nil {
			klog.Errorf("Failed to submit cluster readiness task: %v", err)
		}
	}, 5*time.Second)

	dynamicClient := dynamic.NewForConfigOrDie(config)
	novaClient := elotlclientset.NewForConfigOrDie(config)
	eventRecorder, err := nova.NewQuietEventRecorder(ctx, config, controllerManager.GetScheme(), controllerManager.GetLogger(), "nova-scheduler")
	fatalOnErr(err, "creating event recorder failed")

	scheduleReconciler := &nova.ScheduleReconciler{
		Context:                ctx,
		Client:                 k8sClient,
		DynamicClient:          dynamicClient,
		EventRecorder:          eventRecorder,
		ClusterCreationEnabled: createClusters,
		MaxCreatedClusters:     int32(maxCreatedClusters),
		ClusterLister:          clusterLister,
	}

	configManager := scheduler.NewSchedulerConfigManager(hostingClient, ns)
	if err := configManager.WithControllerManager(controllerManager); err != nil {
		klog.Fatalf("Error adding scheduler config manager to controller manager: %v", err)
	}

	nsInformer, err := controllerManager.GetCache().GetInformer(ctx, &corev1.Namespace{})
	fatalOnErr(err, "getting namespace informer from cache failed")
	sharedNsInformer, ok := nsInformer.(cache.SharedIndexInformer)
	if !ok {
		fatalOnErr(fmt.Errorf("namespace informer is not SharedIndexInformer"), "getting namespace informer failed")
	}
	namespaceLister := corelisters.NewNamespaceLister(sharedNsInformer.GetIndexer())

	scheduler := &nova.Scheduler{
		Client:              k8sClient,
		DynamicClient:       dynamicClient,
		NovaClient:          novaClient,
		ApiextensionsClient: apiextensionsclientset.NewForConfigOrDie(config),
		DiscoverClient:      discovery.NewDiscoveryClientForConfigOrDie(config),
		ScheduleReconciler:  scheduleReconciler,
		EventRecorder:       eventRecorder,
		ConfigManager:       configManager,
		NamespaceLister:     namespaceLister,

		WorkloadAwareScheduling: workloadAwareScheduling,
	}

	// groupPolicyCtl controls schedule policies with spec.groupScheduling = true
	groupPolicyCtl := &nova.ScheduleGroupController{
		Context:                    ctx,
		Client:                     k8sClient,
		DynamicClient:              dynamicClient,
		ScheduleReconciler:         scheduleReconciler,
		ClusterCreationEnabled:     createClusters,
		EventRecorder:              eventRecorder,
		MaxCreatedClusters:         int32(maxCreatedClusters),
		Metrics:                    nova.NewSchedulerMetrics(),
		MultiClusterCapacity:       multiClusterCapacity,
		SkipCapacityRelocate:       skipCapacityRelocate,
		CheckSingleClusterCapacity: checkSingleClusterCapacity,
		ClusterLister:              clusterLister,
		CapacityReservations:       nova.NewCapacityReservations(capacityReservationTTL),
		APIReader:                  controllerManager.GetAPIReader(),
	}

	statusMerger := &nova.StatusMergerController{
		CPClient: k8sClient,
	}
	fatalOnErr(statusMerger.WithControllerManager(controllerManager), "cannot add status merger controller to controller manager")
	fatalOnErr(groupPolicyCtl.WithControllerManager(controllerManager), "cannot add group policy controller to controller manager")
	fatalOnErr(controllerManager.Add(scheduler), "cannot add scheduler to controller manager")

	policyController := &nova.PolicyController{
		Client:        k8sClient,
		DynamicClient: dynamicClient,
	}
	fatalOnErr(controllerManager.Add(policyController), "cannot add policy controller to controller manager")

	clusterRegistrationController := &nova.ClusterRegistrationController{
		Client:        k8sClient,
		EventRecorder: eventRecorder,
		ClusterLister: clusterLister,
	}
	fatalOnErr(clusterRegistrationController.WithControllerManager(controllerManager), "cannot add cluster registration controller to controller manager")

	receivedAlertController := &nova.ReceivedAlertController{
		Client:        k8sClient,
		DynamicClient: dynamicClient,
	}
	fatalOnErr(controllerManager.Add(receivedAlertController), "cannot add recovery run controller to controller manager")

	recoveryRunController := &nova.RecoveryRunController{
		Client:        k8sClient,
		DynamicClient: dynamicClient,
	}
	fatalOnErr(controllerManager.Add(recoveryRunController), "cannot add recovery step controller to controller manager")

	fatalOnErr(controllerManager.Start(ctx), "cannot start controller manager")
}

func fatalOnErr(err error, msg ...string) {
	if err != nil {
		klog.FatalfDepth(1, "%s: %s", msg, err)
	}
}

func controlPlaneClients(config *rest.Config) (
	client.Client, *kubernetes.Clientset,
) {
	client, err := client.New(config, client.Options{})
	fatalOnErr(err, "cannot configure preFlightClient")
	clientSet, err := kubernetes.NewForConfig(config)
	fatalOnErr(err, "cannot configure preFlightClienSet")
	return client, clientSet
}

// waitForNovaAPIServer polls the Nova API server until it responds to
// discovery or the context is cancelled. This avoids noisy RBAC and preflight
// failures when nova-scheduler starts before the API server is ready.
func waitForNovaAPIServer(ctx context.Context, clientset *kubernetes.Clientset) error {
	return wait.PollUntilContextTimeout(
		ctx,
		time.Second,
		time.Minute*2,
		true,
		func(ctx context.Context) (bool, error) {
			_, err := clientset.Discovery().ServerGroups()
			if err != nil {
				klog.V(3).Infof(
					"Waiting for Nova API server to be reachable: %v",
					err,
				)
				return false, nil
			}
			return true, nil
		},
	)
}

func runPreFlightCheck(
	ctx context.Context,
	preFlightClient client.Client,
	preFlightClientSet *kubernetes.Clientset,
	hostingClient client.Client,
) {
	ns := podNamespace
	childCtx, cancel := context.WithDeadline(ctx, time.Now().Add(time.Minute*2))
	if err := nova.CreateOrUpdateControlPlaneReadyEvent(ctx, hostingClient, ns, "NovaControlPlaneNotReady"); err != nil {
		klog.Fatal(err)
	}
	var checkFailed bool
	wait.UntilWithContext(childCtx, func(ctx context.Context) {
		checkFailed = nova.ControlPlanePreFlightCheck(
			ctx,
			preFlightClient,
			preFlightClientSet.RESTClient(),
			ns,
			nova.AgentClusterRoleNameInControlPlane,
			cancel,
		)
	}, time.Second*10)
	if checkFailed {
		klog.Fatal("preflight checks failed.")
	} else {
		if err := nova.CreateOrUpdateControlPlaneReadyEvent(ctx, hostingClient, ns, "NovaControlPlaneReady"); err != nil {
			klog.Fatal(err)
		}
	}
}

// serveWebhookEndpoints has to run for each nova-scheduler pods, leader or follower
func serveWebhookEndpoints(ctx context.Context) {
	config := GetConfigOrDie()

	hookManager, err := controllerruntime.NewManager(config, controllerruntime.Options{
		Logger: klog.Background(),
		WebhookServer: &webhook.DefaultServer{
			Options: webhook.Options{
				Host:    "0.0.0.0",
				Port:    int(novaresources.WebhookPort),
				CertDir: "/var/serving-cert",
			},
		},
		LeaderElection: false,
		Metrics: metricsserver.Options{
			BindAddress: "0",
		},
		HealthProbeBindAddress: fmt.Sprintf(":%d", novaresources.ProbesPort),
	})
	fatalOnErr(err, "configuring hookManager failed")
	hookServer := hookManager.GetWebhookServer()
	hookServer.Register(novawebhook.SchedulePolicyValidateEndpoint, &webhook.Admission{Handler: novawebhook.NewHandler(hookManager.GetScheme())})
	hookServer.Register(novawebhook.RecoveryPlanValidateEndpoint, &webhook.Admission{Handler: novawebhook.NewRecoveryPlanHandler(hookManager.GetScheme())})
	if lunaManagementEnabled {
		hookServer.Register(novawebhook.EnableLunaMutatingEndpoint,
			&webhook.Admission{Handler: novawebhook.NewEnableLunaHandler(lunaManagementKey, lunaManagementValue)})
	}
	err = hookManager.AddReadyzCheck(
		"readyz",
		hookServer.StartedChecker(),
	)
	fatalOnErr(err, "Register readiness probe")
	err = hookManager.AddHealthzCheck(
		"healthz",
		hookServer.StartedChecker(),
	)
	fatalOnErr(err, "Register health probe")
	alertWebhookToken := strings.TrimSpace(os.Getenv(novawebhook.AlertWebhookAuthTokenEnvVar))
	if alertWebhookToken == "" {
		klog.Warningf("%s is not set; /alert-webhook will reject all requests", novawebhook.AlertWebhookAuthTokenEnvVar)
	}
	recoveryServerMux := http.NewServeMux()
	recoveryServerMux.Handle("/alert-webhook", &novawebhook.AlertHandler{
		Context:   ctx,
		Client:    hookManager.GetClient(),
		AuthToken: alertWebhookToken,
	})
	recoveryServerMux.Handle("/metrics", promhttp.Handler())
	recoveryPort := 7143
	klog.Infof("starting recovery server on port %d", recoveryPort)
	go func() {
		err := http.ListenAndServe(fmt.Sprintf(":%d", recoveryPort), recoveryServerMux)
		if err != nil {
			klog.Error(err)
		}
	}()
	klog.Infof("starting admission validation server on port %d", int(novaresources.WebhookPort))
	go func() {
		err := hookManager.Start(ctx)
		if err != nil {
			klog.Error(err)
		}
	}()

}
