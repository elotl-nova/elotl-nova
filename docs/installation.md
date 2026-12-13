---
title: Installation with Helm
sidebar_position: 1
description: Install Elotl Nova
---

# Installation with Helm

## Overview

### Purpose

This guide provides step-by-step instructions for installing Nova, a control plane and agent system designed to manage multiple Kubernetes clusters. By following this guide, you will set up the Nova Control Plane on a hosting Kubernetes cluster and deploy Nova Agents to workload clusters.

### Scope

This guide covers:

- **Prerequisites**: Requirements before installing Nova.
- **Installing novactl**: How to download and set up the Nova CLI.
- **Deploying Nova**: Instructions for deploying the Nova Control Plane and Agents with the Helm chart.
- **Post-Installation Checks**: Verifying the installation.
- **Uninstalling Nova**: Steps to remove Nova if needed.

### Key Concepts

- **Nova Control Plane**: The central management unit running on a hosting Kubernetes cluster.
- **Nova Agent**: The component deployed to each workload cluster for management.
- **novactl**: The command-line interface (CLI) for installing, uninstalling and checking the status of a Nova deployment.
- **Workload Cluster**: A Kubernetes cluster managed by the Nova Control Plane.
- **Hosting Cluster**: A Kubernetes cluster where the Nova Control Plane runs.


## Prerequisites

### Control Plane and Workload Clusters

1. **Two or more Kubernetes clusters** available.
   
   You need at least two clusters:
   - A **hosting cluster**, where the Nova Control Plane runs.
   - One or more **workload clusters**, which will be managed by the Nova Control Plane.
   
   Ensure you have kubeconfigs for both the hosting cluster and all workload clusters.

2. **kubectl** installed and configured.
   
   Make sure kubectl is installed, configured, and able to communicate with all clusters.
   
3. Non-Autopilot GKE clusters only.
   
   Nova cannot be deployed on Google Kubernetes Engine (GKE) Autopilot clusters. Ensure the hosting and workload clusters are standard (non-Autopilot) GKE clusters if deploying on GCP.

---

### Control Plane Cluster Requirements

4. **Storage provisioning enabled on the hosting cluster**.

   The cluster running the Nova Control Plane must have a functioning storage provisioner and a default StorageClass.

   The Nova Control Plane uses `etcd` as its backing store, deployed as a `StatefulSet` that requires a `PersistentVolume`.

5. **External LoadBalancer support on the hosting cluster**.

   The hosting cluster must be capable of assigning an external IP to `Service` objects of type `LoadBalancer`.

   The Nova Control Plane's API server is exposed via a `LoadBalancer` service, and this external IP must be reachable by the Nova Agent in each workload cluster as well as by any clients or operators interacting with the Nova Control Plane.

---

### Workload Cluster Requirements

6. **Outbound connectivity to the Nova Control Plane.**

   Each workload cluster must permit outbound traffic to reach the Nova Control Plane’s LoadBalancer endpoint on port 443.  
   This is necessary for the Nova Agent to register with and communicate securely with the Nova Control Plane.

### Kubernetes compatibility

For detailed information about Nova and Kubernetes version compatibility, see the **[Integrations & Compatibility](../Integrations/compatibility)** section.

### Installation steps
1. Download and install `novactl`
2. Prepare hosting cluster
3. Deploy Nova Control Plane via Helm chart
4. Get Nova Control Plane kubeconfig
5. Verify your installation
6. Connect workload clusters


### Download `novactl`

`novactl` is our CLI that allows you to easily create new Nova Control Planes, register new Nova Workload Clusters, check the health of your Nova cluster, and more!

If you don't have the release tarball then in order to download the latest `novactl` version for your OS, run:

```bash
curl -s https://api.github.com/repos/elotl-nova/elotl-nova/releases/latest | \
jq -r '.assets[].browser_download_url' | \
grep -E "/novactl-$(uname -s | tr '[:upper:]' '[:lower:]')-$(uname -m | sed 's/x86_64/amd64/;s/aarch64/arm64/')-v[0-9]+\.[0-9]+\.[0-9]+$" | \
xargs -I {} curl -L {} -o novactl
```


### Install `novactl`

#### Make the binary executable

Once you have the binary, run:

```bash
chmod +x novactl*
```

#### Place the binary in your PATH

The following is an example to install the plugin in `/usr/local/bin` for Unix-like operating systems:

```bash
sudo mv novactl* /usr/local/bin/novactl
```

If you accidentally downloaded more than one novactl binary, please move only the binary that corresponds to the OS and ARCH of your machine to the /usr/local/bin location.

#### Install it as kubectl plugin

`novactl` is ready to work as [kubectl plugin](https://kubernetes.io/docs/tasks/extend-kubectl/kubectl-plugins/). **Our docs assume you're using `novactl` as kubectl plugin**. To make this work, simply run the following (note that you may need to include the full path to your novactl binary):

```bash
sudo novactl kubectl-install
```

And test if it works:

```bash
kubectl nova --version
```

```text
kubectl-nova version v0.9.0 (git: 58407116) built: 20240312092623
```

### Upgrading `novactl`

If you want to upgrade `novactl` to latest version, it's enough to run all previous steps starting from `Download novactl` up to this point again. This will automatically download latest version and replace your local binary with it.


### Preparing hosting cluster

**Cluster hosting Nova Control Plane MUST have storage provisioner and default `StorageClass` configured.** Nova Control Plane uses [etcd] as a backing store, which runs as `StatefulSet` and requires `PersistentVolume` to work.
**Cluster hosting Nova Control Plane MUST be able to expose a `LoadBalancer` Service.** Nova API Server is exposed as a LoadBalancer type Kubernetes Service and it needs to get an IP address or domain that will be reachable from the Nova Agent in the workload cluster, as well as human users interacting with Nova Control Plane.

### Deploying the Nova Control Plane

By default, we will install everything in the `elotl` namespace, but you can change it as needed. Export the name of the hosting cluster kube context and the namespace:

```sh { name=export-namespace category=ignore }
export NOVA_NAMESPACE=elotl
export K8S_HOSTING_CLUSTER_CONTEXT=k8s-cluster-hosting-cp
```

The Nova Control Plane is installed with the Helm chart located in `charts/scheduler/`. The chart creates the namespace, exposes the API server with a `LoadBalancer` Service, generates TLS certificates, and deploys `etcd`, `apiserver`, `kube-controller-manager`, and `nova-scheduler`.

Install the chart from the root of the release tarball:

```sh { name=install-control-plane category=install cwd=../ }
helm install nova-scheduler charts/scheduler \
  --kube-context=${K8S_HOSTING_CLUSTER_CONTEXT} \
  --namespace ${NOVA_NAMESPACE} \
  --create-namespace
```

To override the default scheduler image, set `--set scheduler.image.repository=<repo>` and `--set scheduler.image.tag=<tag>`. The agent image used by JIT can be set with `--set scheduler.agent.image.repository=<repo>` and `--set scheduler.agent.image.tag=<tag>`.

:::tip Store your values overrides in version control We strongly recommend keeping your Helm values overrides in version control, as it will make upgrades easier.
:::

Wait for the API server service to receive an external endpoint:

```sh { name=wait-for-api-server-ip category=install }
kubectl --context=${K8S_HOSTING_CLUSTER_CONTEXT} wait -n ${NOVA_NAMESPACE} service/apiserver --for=jsonpath='{.status.loadBalancer.ingress[0].ip}' --timeout=360s
```

If this command fails, it's very likely that API Server got hostname (instead of external IP) allocated. You can check it using following command:

```sh { name=wait-for-api-server-hostname category=install-eks }
kubectl --context=${K8S_HOSTING_CLUSTER_CONTEXT} wait -n ${NOVA_NAMESPACE} service/apiserver --for=jsonpath='{.status.loadBalancer.ingress[0].hostname}' --timeout=360s
```

:::tip Configure domain name record for API Server service
We strongly recommend configuring a domain name record or at least external static IP address for this Service.
:::

:::danger Understand the impact before deleting this Service
Make sure that you know what you are doing before deleting this Service. Without API Server being exposed to the workload clusters and users, Nova Control Plane is not usable.
You should delete it only if you don't intend to use Nova anymore.
:::


It might take a while, but eventually `apiserver`, `kube-controller-manager`, `nova-scheduler` and `etcd` should get ready and available:

```sh { name=wait-for-nova-control-plane category=install }
kubectl --context=${K8S_HOSTING_CLUSTER_CONTEXT} wait pod --for=jsonpath='{.status.phase}'=Running -n ${NOVA_NAMESPACE} -l app=etcd --timeout=360s
kubectl --context=${K8S_HOSTING_CLUSTER_CONTEXT} wait pod --for=jsonpath='{.status.phase}'=Running -n ${NOVA_NAMESPACE} -l component=apiserver --timeout=360s
kubectl --context=${K8S_HOSTING_CLUSTER_CONTEXT} wait pod --for=jsonpath='{.status.phase}'=Running -n ${NOVA_NAMESPACE} -l component=controller-manager --timeout=360s
kubectl --context=${K8S_HOSTING_CLUSTER_CONTEXT} wait pod --for=jsonpath='{.status.phase}'=Running -n ${NOVA_NAMESPACE} -l component=nova-scheduler --timeout=360s
```

If all these conditions are met, we can proceed with Control Plane configuration.

:::tip Troubleshooting error: timed out waiting for the condition on pods/etcd-0
ETCD pods will not start if the storage provisioner is not configured for a hosting cluster (as mentioned in the ***Preparing hosting cluster*** section above).
You can also take a look at [troubleshooting section for this issue](./troubleshooting.md)
:::

Note that if you would like to enable Nova JIT, set the corresponding values when installing the chart:
`--set scheduler.jit.enterStandbyEnable=true`, `--set scheduler.jit.enterStandbySecs=<seconds>`,
`--set scheduler.jit.deleteStandbyCluster=true`, `--set scheduler.jit.createClusterIfNeeded=true`,
`--set scheduler.jit.maxCreatedClusters=<max>`.
You also need to set the credentials for JIT operations on your target cloud via
`--set scheduler.cloud.awsAccessKeyId=...` and `--set scheduler.cloud.awsSecretAccessKey=...`,
`--set scheduler.cloud.gceAccessKey=...` and `--set scheduler.cloud.gcpProjectId=...`,
or `--set scheduler.cloud.azureClientId=...`, `--set scheduler.cloud.azureClientSecret=...` and `--set scheduler.cloud.azureTenantId=...`.
If you are using delete/recreate standby mode, set `--set scheduler.agent.image.repository=<repo>` and `--set scheduler.agent.image.tag=<tag>`.
Nova JIT places idle workload clusters into standby.
An idle workload cluster is one on which no Nova-scheduled object that consumes resources is running, or all such running objects belong to a namespace in the list
specified in the `NOVA_NAMESPACES_EXCLUDE_ACTIVE` environment variable during Nova agent installation. You can set this environment variable with
`--set namespacesExcludeActive=<namespaces>` when installing the Nova agent Helm chart.

### Get Nova KubeConfig

To get Nova kubeconfig, we need to be sure that Nova API Server Endpoint is responding. Nova Control Plane will create a "NovaAPIServerEndpointReady" event once it's ready.

```sh { name=wait-for-nova-scheduler-ready category=install }
kubectl --context=${K8S_HOSTING_CLUSTER_CONTEXT} \
	-n ${NOVA_NAMESPACE} \
	wait \
	--for=create \
	event/NovaAPIServerEndpointReady \
	--timeout=3m
kubectl --context=${K8S_HOSTING_CLUSTER_CONTEXT} \
	-n ${NOVA_NAMESPACE} \
	wait \
	'--for=jsonpath={.reason}'=NovaAPIServerEndpointReady \
	event/NovaAPIServerEndpointReady \
	--timeout=3m
```

We will use NovaCLI as kubectl plugin to generate kubeconfig.

```sh { name=get-nova-kubeconfig category=install cwd=../ }
kubectl nova --context=${K8S_HOSTING_CLUSTER_CONTEXT} get kubeconfig -n ${NOVA_NAMESPACE} > "${PWD}/nova_kubeconfig.yaml"
export KUBECONFIG="${PWD}/nova_kubeconfig.yaml:$KUBECONFIG"
kubectl config get-contexts
# The `nova` context points to the Nova's internal control plane
export NOVA_CONTROLPLANE_CONTEXT=nova
kubectl --context=${NOVA_CONTROLPLANE_CONTEXT} get all -A
```

you can examine the contents of the file. It should look similar to:

```yaml
apiVersion: v1
clusters:
  - cluster:
      certificate-authority-data: "LS0tLS1...LS0K"
      server: "https://172...200"
    name: nova
contexts:
  - context:
      cluster: nova
      user: nova-admin
    name: nova
current-context: nova
kind: Config
preferences: {}
users:
  - name: nova-admin
    user:
      client-certificate-data: "LS0tLS1CRUd...LS0tLQo="
      client-key-data: "LS0tLS1CRUdJ...tLS0tLQo="
```

:::tip Store this manifest in a version control system (e.g. git repository)
We strongly recommend storing applied manifest in version control, as it will make upgrades easier.
:::


Nova Control Plane component will run a set of checks at the startup, and once they all pass, it will create `NovaControlPlaneReady` event.
You can use `kubectl` to wait for this event:

```sh { name=wait-for-control-plane-ready category=install }
kubectl --context=${K8S_HOSTING_CLUSTER_CONTEXT} wait -n ${NOVA_NAMESPACE} '--for=jsonpath={.reason}'=NovaControlPlaneReady event/NovaControlPlaneReady --timeout=180s
```

At this point, we have Nova Control Plane up and running. To verify it, we can check the status of the Nova Control Plane:
```sh { name=check-control-plane-status category=install }
kubectl nova --context=${NOVA_CONTROLPLANE_CONTEXT} --hosting-cluster-context=${K8S_HOSTING_CLUSTER_CONTEXT} --hosting-cluster-nova-namespace=${NOVA_NAMESPACE} status
```

```sh { category=output }
Checking status of Nova Control Plane Components

* API Server status... Running √
* Kube-controller-manager status... Running √
* ETCD status... Running √
* Nova scheduler status... Running √
Nova Control Plane is healthy √

Checking presence of Nova Custom Resource Definitions

* Cluster CRD presence... installed √
	0 workload clusters connected ‼
		please connect at least one Cluster, otherwise Nova does not have a target cluster to run your workloads. Connecting clusters can be done by running novactl install agent <cluster-name> in correct Kube context.
* SchedulePolicy CRD presence... installed √
	* 0 SchedulePolicies defined ‼
		please create at least one SchedulePolicy, otherwise Nova does not know where to run your workloads. SchedulePolicy spec: https://docs.elotl.co/nova/intro
* ScheduleGroup CRD presence... installed √
All Nova Custom Resource Definitions installed √
```


To schedule any workloads via Nova we need to connect workload clusters. Let's do it.

### Connect workload clusters

### Install nova agent into workload cluster

Each workload cluster needs a Nova agent. The Nova agent will be deployed by default to the elotl namespace.
Before deploying Nova agent, you need to ensure that the Nova's init-kubeconfig is present in the elotl namespace.
Nova's init-kubeconfig provides a kube config to the Nova Control Plane.
This kube config is used by Nova agent in the workload cluster to connect and register itself as a workload cluster in the Nova Control Plane.

```sh { category=ignore }
export NOVA_NAMESPACE=elotl
export NOVA_CONTROLPLANE_CONTEXT=nova
export K8S_CLUSTER_CONTEXT_1=k8s-cluster-1
export K8S_CLUSTER_CONTEXT_2=k8s-cluster-2
```
Let's create the namespace first.  Skip this step if $\{NOVA_NAMESPACE\} has already been created in the workload cluster,
as is the case if the workload cluster is hosting the Nova Control Plane.
```sh { name=install-ns-wlc-1 category=install }
kubectl --context=${K8S_CLUSTER_CONTEXT_1} create namespace ${NOVA_NAMESPACE}
```

and copy init-kubeconfig from Nova Control Plane to workload cluster. This will be used by the Helm chart to create the kubeconfig secret:

```sh { name=install-init-secret-wlc-1 category=install }
kubectl --context=${NOVA_CONTROLPLANE_CONTEXT} get secret -n ${NOVA_NAMESPACE} nova-cluster-init-kubeconfig -o yaml | kubectl --context=${K8S_CLUSTER_CONTEXT_1} apply -f -
```

To connect a workload cluster to Nova, we will use the Nova agent Helm chart.
The Helm chart is located in `charts/agent/` and handles creating the required Secret for the agent to connect to the Nova Control Plane.

Install the Nova agent using helm:
```sh { name=install-wlc-1 category=install cwd=../ }
helm install wlc-1 charts/agent \
  --kube-context=${K8S_CLUSTER_CONTEXT_1} \
  --namespace ${NOVA_NAMESPACE} \
  --create-namespace \
  --set controlPlaneKubeconfig.create=false \
  --set clusterName=kind-workload-1
```

:::tip Store this manifest in a version control system (e.g. git repository)
We strongly recommend storing applied manifest in version control, as it will make upgrades easier.
:::


Now lets check if that worked! Simply run:

```bash
kubectl get --context=${NOVA_CONTROLPLANE_CONTEXT} clusters
```
> **Remember to update path to your Nova Control Plane kubeconfig**

```text
NAME    K8S-VERSION   K8S-CLUSTER   REGION   ZONE   READY   IDLE   STANDBY
wlc-1   1.28          wlc-1                         True    True   False
```

#### What if I don't see my workload cluster listed?

If agent install finished without issues and your cluster is not showing up in Nova Control Plane, something went wrong during agent registration process. Run the following command to get agent logs:

```bash
kubectl logs --context ${K8S_CLUSTER_CONTEXT_1} -n ${NOVA_NAMESPACE} deployment/nova-agent
```

And start debugging from there!

### Install other workload clusters

If you have a second cluster, run the same commands with a different cluster and cluster name, e.g.,

```sh { name=install-ns-wlc-2 category=install  }
kubectl --context=${K8S_CLUSTER_CONTEXT_2} create namespace ${NOVA_NAMESPACE}
```

```sh { name=install-init-secret-wlc-2 category=install }
kubectl --context=${NOVA_CONTROLPLANE_CONTEXT} get secret -n ${NOVA_NAMESPACE} nova-cluster-init-kubeconfig -o yaml | kubectl --context=${K8S_CLUSTER_CONTEXT_2} apply -f -
```


```sh { name=install-wlc-2 category=install cwd=../ }
helm install wlc-2 charts/agent \
  --kube-context=${K8S_CLUSTER_CONTEXT_2} \
  --namespace ${NOVA_NAMESPACE} \
  --create-namespace \
  --set controlPlaneKubeconfig.create=false \
  --set clusterName=kind-workload-2
```

:::tip Store this manifest in a version control system (e.g. git repository)
We strongly recommend storing applied manifest in version control, as it will make upgrades easier.
:::


### Verify your installation
You can use `novactl` status subcommand to examine the state of the Nova Control Plane:

```sh { name=verify-install category=install }
kubectl nova \
	--context=${NOVA_CONTROLPLANE_CONTEXT} \
	--hosting-cluster-context=${K8S_HOSTING_CLUSTER_CONTEXT} \
	--hosting-cluster-nova-namespace=${NOVA_NAMESPACE} \
	status
```

```sh { category=output }
Checking status of Nova Control Plane Components

* API Server status... Running √
* Kube-controller-manager status... Running √
* ETCD status... Running √
* Nova scheduler status... Running √
Nova Control Plane is healthy √

Checking presence of Nova Custom Resource Definitions

* Cluster CRD presence... installed √
	* Cluster wlc-1 connected and ready √
	* Cluster wlc-2 connected and ready √
* SchedulePolicy CRD presence... installed √
	* 0 SchedulePolicies defined ‼
		please create at least one SchedulePolicy, otherwise Nova does not know where to run your workloads. SchedulePolicy spec: https://docs.elotl.co/nova/intro
* ScheduleGroup CRD presence... installed √
All Nova Custom Resource Definitions installed √
```


## Uninstalling Nova
### Uninstalling Nova Agent

Uninstalling the Nova agent from the workload cluster is as simple as deleting the agent resources we created in the installation steps.
Note: If the workload cluster being removed is also hosting the Nova Control Plane,
please skip deleting the dockerconfigjson secret and the $\{NOVA_NAMESPACE\} from the workload cluster.

```sh { name=uninstall-wlc-1 category=uninstall-agents cwd=../ }
helm uninstall wlc-1 \
    --kube-context=${K8S_CLUSTER_CONTEXT_1} \
    -n ${NOVA_NAMESPACE}
```

```sh { name=uninstall-wlc-2 category=uninstall-agents cwd=../ }
helm uninstall wlc-2 \
    --kube-context=${K8S_CLUSTER_CONTEXT_2} \
    -n ${NOVA_NAMESPACE}
```

If you want to remove the associated clusters from the Nova Control Plane, run the following, with workload-cluster-1 and workload-cluster-2 set to the names of your workload clusters:

```
kubectl delete --context=${NOVA_CONTROLPLANE_CONTEXT} clusters workload-cluster-1
kubectl delete --context=${NOVA_CONTROLPLANE_CONTEXT} clusters workload-cluster-2
```

### Uninstalling Nova Control Plane

Uninstalling the Nova Control Plane is as simple as uninstalling the Helm release:

```sh { name=uninstall-nova-control-plane category=uninstall-nova-control-plane cwd=../ }
helm uninstall nova-scheduler \
  --kube-context=${K8S_HOSTING_CLUSTER_CONTEXT} \
  -n ${NOVA_NAMESPACE}
kubectl --context=${K8S_HOSTING_CLUSTER_CONTEXT} delete namespace ${NOVA_NAMESPACE}
```
