# System tests

## NOVA

### Running locally

Nova E2E tests are a set of Go tests located in [e2etest/nova](../pkg/e2etest/nova) package.
They expect at least two kubernetes clusters: `cp` cluster, where Nova Control Plane is already deployed and
running and Nova Agent is running in workload cluster.

Having `novactl` in your `$PATH` as a `kubectl-nova` is required. To build `novactl` on your current HEAD, run:
```bash
rm ./novactl-*
make novactl
sudo rm /usr/local/bin/kubectl-nova
sudo ./novactl-* kubectl-install
```


To run E2E tests locally using KIND (Kubernetes IN Docker), run:

    $ ./systest/nova/run_nova_e2e_novactl.sh

from `/nova/`. This will create three KIND clusters, rebuild nova-scheduler and agent binaries and images, load images to the clusters,
then run E2E tests and tear down clusters after successful run.  [Note that if you are running from an arm-based laptop (e.g., Mac M1), you will need to export DOCKER_BUILD_EXTRA_ARGS=--platform=linux/arm64, or you will get an unusable amd64 build.]  **If cluster creation, nova deployment or test fails, KIND clusters won't be removed** and this is by design. Usually you want to take a look and see what went wrong; after that you can always use `./systest/nova/teardown_kind_cluster.sh` to remove clusters before test suite next run.
To keep KIND clusters regardless of test success or failure (e.g. to read nova logs), you can set `KEEP_CLUSTERS=yes` environment variable.

    $ env KEEP_CLUSTERS="yes" ./systest/nova/run_nova_e2e_novactl.sh

Besides Go and Docker, the scripts need `kind`, `kubectl`, `jq` and `envsubst` on your `$PATH`, plus the
`kubectl-nova` plugin built as shown above. See the [Kind e2e workflow](../.github/workflows/e2e_kind.yaml)
for the exact steps CI runs. Ensure you install system-compatible binaries. No Elotl registry or cloud
account is needed: images are built locally and loaded into the Kind clusters.

All parameters to `run_nova_e2e_novactl.sh` are passed to the `go test ...` command. To run a single
test from the test suite you can do:

    $ ./systest/nova/run_nova_e2e_novactl.sh -run TestPopulatingDeployment

If you see the error `too many open files` in your container logs, bump the
sysctl limits:
https://kind.sigs.k8s.io/docs/user/known-issues/#pod-errors-due-to-too-many-open-files

### Running E2E tests on a Kind cluster pool (what CI runs)

CI (`/test kind`) runs the suite against a pool of identical single-node Kind clusters. Each test leases
clusters from the pool and assigns them the control-plane or workload role, so tests can run in parallel:

    $ ./systest/nova/kind/run.sh                                   # set up pool, run all tests, tear down
    $ ./systest/nova/kind/run.sh -run TestPopulatingDeployment     # arguments go to go test
    $ KEEP_CLUSTERS=yes ./systest/nova/kind/run.sh                 # keep the pool after the run
    $ ./systest/nova/kind/teardown.sh                              # delete the pool

Build the images first with `make image-nova-agent image-nova-scheduler-no-jit` and export the
`IMAGE_TAG` from `make get-nova-image-tag`, as the [Kind e2e workflow](../.github/workflows/e2e_kind.yaml)
does. The pool has 15 clusters by default; on a laptop, set a smaller `NOVA_POOL_SIZE` (for example 4).
See the header of [kind/setup.sh](nova/kind/setup.sh) for the other settings.

### Executing E2E tests against existing clusters

If you have Nova scheduler and agent deployed elsewhere, you can still run E2E tests against those clusters.

    $ CP_KUBECONFIG=<nova-control-plane-host-kubeconfig> WORKLOAD_KUBECONFIG_1=<workload-cluster-kubeconfig> WORKLOAD_KUBECONFIG_2=<workload-cluster-kubeconfig> NOVA_KUBECONFIG=<nova-apiserver-kubeconfig> go test  -v ./pkg/e2etest/nova -e2etest

where:
1. `<nova-control-plane-host-kubeconfig>` is a path to the kube config file, which allows connecting to the cluster where Nova scheduler, API Server, ETCD and kube-controller-manager is deployed. This is used in tests to verify whether nova-scheduler is up and running.
2. `<workload-cluster-kubeconfig>`is a path to the kube config file, which allows connecting to the cluster where Nova Agent runs. This is used in tests to check whether k8s objects are synced correctly to the workload cluster.
3. `<nova-apiserver-kubeconfig>` is a path to the kube config file, which allows connecting to the Nova Control Plane API Server. This is used to create k8s objects in Nova and check whether their status is synced from workload cluster(s).

### Re-use Kind clusters for E2E tests

Spinning up new Kind clusters to test Nova locally can be time consuming. The
script `./systest/nova/run_nova_e2e_novactl.sh` provisions new [Kind][] clusters, runs
all the tests, and tears down the clusters once the tests are run.

[Kind]: https://kind.sigs.k8s.io/

Provisioning the Nova cluster takes a while, to speed things up you can set up
your cluster separately:

	# This sets up the Kind clusters and installs Nova on them
	$ ./systest/nova/setup_e2e_test_novactl.sh

	# This runs the E2E tests against the local Kind clusters
	# Its arguments are passed through to go test
	$ ./systest/nova/run_tests_novactl.sh -run TestSchedulePolicy

	# This tears down the local Kind clusters
	$ ./systest/nova/teardown_kind_cluster.sh

### Adding a new E2E test

Tests should be placed in `pkg/e2etest/nova` package.
At the beginning of each tests, those two functions should be called:
```go
func TestPopulatingDeployment(t *testing.T) {

    clientsHelper := getKubeClients(t)
    ensureClustersReadyForE2ETest(t, clientsHelper)
	...
}
```

- `getKubeClients` sets up kube clients for workload cluster(s), nova control plane and nova control plane host cluster (cluster where nova runs). It also checks for `-e2e-test` flag was set, otherwise tests are skipped.
- `ensureClustersReadyForE2ETest` checks whether Nova control plane is running and accessible for agent and if agent is running.

**each test should clean up kubernetes objects (created for this test) in all clusters.**
