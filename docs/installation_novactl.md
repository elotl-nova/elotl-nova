---
title: Installation with CLI
sidebar_position: 2
description: Install Elotl Nova using novactl
---
# Install Nova with CLI

## Overview

### Purpose

This guide provides step-by-step instructions for installing Nova, a control plane and agent system designed to manage multiple Kubernetes clusters. By following this guide, you will set up the Nova Control Plane on a hosting Kubernetes cluster and deploy Nova Agents to workload clusters.

### Scope

This guide covers:

- **Prerequisites**: Requirements before installing Nova.
- **Installing novactl**: How to download and set up the Nova CLI.
- **Deploying Nova**: Instructions for deploying the Nova Control Plane and Agents.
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


## Download novactl

`novactl` is our CLI that allows you to easily create new Nova Control Planes, register new Nova Workload Clusters, check the health of your Nova cluster, and more!

The `novactl` binary is included in the root directory of the Nova release tarball. If you don't have the release tarball, you can download the latest version of `novactl` for your operating system by running:

```bash
curl -s https://api.github.com/repos/elotl-nova/elotl-nova/releases/latest | \
jq -r '.assets[].browser_download_url' | \
grep -E "/novactl-$(uname -s | tr '[:upper:]' '[:lower:]')-$(uname -m | sed 's/x86_64/amd64/;s/aarch64/arm64/')-v[0-9]+\.[0-9]+\.[0-9]+$" | \
xargs -I {} curl -L {} -o novactl
```


## Install novactl

### Make the binary executable

Once you have the binary, run:

```bash
chmod +x novactl*
```

### Place the binary in your PATH

The following is an example to install the plugin in `/usr/local/bin` for Unix-like operating systems:

```bash
sudo mv novactl* /usr/local/bin/novactl
```

If you accidentally downloaded more than one novactl binary, please move only the binary that corresponds to the OS and ARCH of your machine to the /usr/local/bin location.

### Install novactl as kubectl plugin

`novactl` is designed to work as a [kubectl plugin](https://kubernetes.io/docs/tasks/extend-kubectl/kubectl-plugins/), and our documentation assumes youare using it that way. To enable plugin functionality, simply run:”

```bash
sudo novactl kubectl-install
```

And check to see if the kubectl plugin has been installed successfully:

```bash
kubectl nova --help
```

```text
Usage:
  kubectl nova [command]

Available Commands:
  get             get resources (clusters, schedule groups or deployments) with additional context
  help            Help about any command
  install         Install new Nova Control Plane or connect a new workload cluster to Nova Control Plane
  kubectl-install kubectl-install installs this binary as kubectl plugin
  status          Check status of Nova Control Plane installation
  uninstall       Uninstall Nova Control Plane or disconnect a workload cluster from Nova Control Plane

Flags:
  -h, --help      help for kubectl-nova
  -v, --version   version for kubectl-nova

Use "kubectl-nova [command] --help" for more information about a command.

```

### Upgrading novactl

If you want to upgrade `novactl` to the latest version, please run all the previous steps starting from `Download novactl` up to this point again. This will automatically download the latest version and replace your local binary with it.

Check to see if the expected version of the novactl plugin is being invoked:


```bash
kubectl nova -v    
```
```text
kubectl-nova version v1.3.6 (git: 7d3cc79) built: 20250803185128
```

This should match the version from the most recent novactl binary that was downloaded:

```bash
/usr/local/bin/novactl -v 
```

```text
kubectl-nova version v1.3.6 (git: 7d3cc79) built: 20250803185128
```

## Deploy Nova

To deploy the Nova Control Plane to one cluster and use another as a workload cluster, make sure you have at least two contexts in your kubeconfig.

```bash
kubectl config get-contexts
```

```text
CURRENT   NAME                     CLUSTER                AUTHINFO               NAMESPACE
          k8s-cluster-1            wlc-1                  wlc-1
          k8s-cluster-2            wlc-2                  wlc-2
          k8s-cluster-hosting-cp   hosting-cluster        hosting-cluster
```

### Install the Nova Control Plane

For installing Nova Control Plane use `kubectl nova install control-plane` command

```bash
kubectl nova install control-plane --help
```

```text
Install new Nova Control Plane.

Installs Nova Control Plane components in current cluster, outputs configuration to Nova home directory at ~/.nova

Usage:
  kubectl-nova install control-plane --context=[hosting cluster context]  [CLUSTER NAME] [flags]

Aliases:
  control-plane, cp

Examples:

  Start Nova Control Plane with default configuration:

      kubectl nova install control-plane nova-cp


Flags:
      --gcp-access-key string     GCP access key JSON file path. Set for Nova Control Plane running in GKE.
      --gcp-project-id string     GCP Project ID. Set for Nova Control Plane running in GKE.
  -h, --help                      help for control-plane
      --image-repository string    (default "elotl/nova-scheduler")
      --image-tag string           (default "v1.3.6")
      --version string             (default "v1.3.6")

Global Flags:
      --context string     
      --namespace string    (default "elotl")
      --rollback           Rollback changes made during installation in case it fails.

```

> The Nova Control Plane will be deployed by default to the elotl namespace, which will be created if it does not already exists.

To deploy the Nova Control Plane run:

```bash
export NOVA_NAMESPACE=elotl
export K8S_HOSTING_CLUSTER_CONTEXT=k8s-cluster-hosting-cp
export NOVA_CONTROLPLANE_CONTEXT=nova

kubectl nova install control-plane --context=${K8S_HOSTING_CLUSTER_CONTEXT} --namespace=${NOVA_NAMESPACE} ${NOVA_CONTROLPLANE_CONTEXT}
```

Here, `nova` is the name of your Nova Control Plane as well as the context name to interact with the Nova Control Plane. If you choose a different name, remember to replace all uses of `--context=${NOVA_CONTROLPLANE_CONTEXT}` in other commands in the documentation to the custom name chosen.

```text
Installing Nova Control Plane... 🪄
Cluster name - nova
Creating namespace elotl in control plane
Creating certificates
Generating certificates
Certificates successfully generated.
Installing Kube API Server...
Kube API Server installed.
Creating kubeconfig...
kubeconfig created.
Applying Nova CRDs...
Nova CRDs applied.
Installing Nova Scheduler...
Nova Scheduler installed.

Nova Control Plane components installed! 🚀

Nova kubeconfig is stored at /Users/example-user/.nova/nova/nova-kubeconfig

To interact with Nova, run:
    export KUBECONFIG=~/.kube/config:/Users/example-user/.nova/nova/nova-kubeconfig

Thank you for deploying and using Nova! Your participation is invaluable to us.
If you have any feedback, questions, or simply want to engage further:
Please join our Slack channel: http://tinyurl.com/slack-elotl
Or email us at info@elotl.co
Your input helps us improve our product for you. Thank you!
```

### Troubleshooting Tips

You can find troubleshooting tips in the [Troubleshooting section](troubleshooting.md).

### Install the Nova agent

Each workload cluster needs a Nova agent. The Nova agent will be deployed by default to the elotl namespace.
Before deploying the Nova agent, you need to ensure that Nova's init-kubeconfig is present in the elotl namespace.
Nova's init-kubeconfig provides a kube config to the Nova Control Plane.
This kube config is used by the Nova agent in the workload cluster to connect and register itself as a workload cluster to the Nova Control Plane.

```sh { category=ignore }
export NOVA_NAMESPACE=elotl
export NOVA_CONTROLPLANE_CONTEXT=nova
export K8S_CLUSTER_CONTEXT_1=k8s-cluster-1
export K8S_CLUSTER_CONTEXT_2=k8s-cluster-2
export K8S_HOSTING_CLUSTER_CONTEXT=k8s-cluster-hosting-cp
export NOVA_WORKLOAD_CLUSTER_1=wlc-1
export NOVA_WORKLOAD_CLUSTER_2=wlc-2
```

Let's create the namespace first.  Skip this step if $\{NOVA_NAMESPACE\} has already been created in the workload cluster,
as is the case if the workload cluster is hosting the Nova Control Plane.
```bash
kubectl --context=${K8S_CLUSTER_CONTEXT_1} create namespace ${NOVA_NAMESPACE}
```

We then copy the init-kubeconfig secret from the Nova Control Plane to the workload cluster:
```bash
kubectl --context=${NOVA_CONTROLPLANE_CONTEXT} get secret -n ${NOVA_NAMESPACE} nova-cluster-init-kubeconfig -o yaml | kubectl --context=${K8S_CLUSTER_CONTEXT_1} apply -f -
```

To connect a workload cluster to Nova, we will use `kubectl nova install agent` command.

```bash
kubectl nova install agent --help
```

```text
Install new Nova Agent.

Installs Nova Agent components in current cluster making it part of Nova Workload Fleet in current Nova Control Plane.

Usage:
  kubectl-nova install agent [CLUSTER NAME] [flags]

Examples:

  Start Nova Agent in current cluster with default configuration:

      kubectl nova install agent nova-agent-1

  Start Nova Agent in some other context using specific version:

      kubectl nova --context some-other-context install agent --image-tag v0.5.0 nova-agent-2


Flags:
  -h, --help                      help for agent
      --image-repository string   --image-repository elotl/nova-agent (default "elotl/nova-agent")
      --image-tag string          --image-tag v0.0.0 (default "v1.3.7")

Global Flags:
      --context string
      --namespace string    (default "elotl")
      --rollback           Rollback changes made during installation in case it fails.

```

Deploy the Nova agent to the workload cluster:

```bash
kubectl nova install agent --context=${K8S_CLUSTER_CONTEXT_1} --namespace=${NOVA_NAMESPACE} ${NOVA_WORKLOAD_CLUSTER_1}
```

```text
Installing Nova Agent... 🪄

Nova Agent components installed! 🚀

To ensure that the workload cluster has successfully registered to the Nova control plane, please run:
  kubectl get clusters --context=[Nova Control Plane context]

And verify that wlc-1 cluster is listed

If you don’t see your newly added workload cluster listed, please visit https://docs.elotl.co/nova/troubleshooting/
 for tips on troubleshooting what might have gone wrong.

Thank you for deploying and using Nova! Your participation is invaluable to us.
If you have any feedback, questions, or simply want to engage further:
Please join our Slack channel: http://tinyurl.com/slack-elotl
Or email us at info@elotl.co
Your input helps us improve our product for you. Thank you!
```

Now let's check if that worked. Simply run:

```bash
kubectl get --context=${NOVA_CONTROLPLANE_CONTEXT} clusters
```
> **Remember to update path to your Nova Control Plane kubeconfig**

```text
NAME    K8S-VERSION   K8S-CLUSTER   REGION        ZONE            READY   IDLE   STANDBY
wlc-1   1.32          nova-wlc-1    us-central1   us-central1-f   True    True   False
wlc-2   1.32          nova-wlc-2    us-central1   us-central1-c   True    True   False
```

#### What if I don't see my workload cluster listed?

Visit the [Troubleshooting section](troubleshooting.md).

### Install other workload clusters

If you have a second cluster, run the same commands with a different cluster and cluster name, e.g.,

```bash
kubectl --context=${K8S_CLUSTER_CONTEXT_2} create namespace ${NOVA_NAMESPACE}
```
```bash
  kubectl --context=${NOVA_CONTROLPLANE_CONTEXT} get secret --namespace=${NOVA_NAMESPACE} nova-cluster-init-kubeconfig -o yaml | kubectl --context=${K8S_CLUSTER_CONTEXT_2} apply -f -
```
```bash
  kubectl nova install agent --context=${K8S_CLUSTER_CONTEXT_2} --namespace=${NOVA_NAMESPACE} ${NOVA_WORKLOAD_CLUSTER_2}
```

```text
Installing Nova Agent... 🪄
Nova Agent components installed! 🚀

...
<abbreviated for readability>
...
```

### Post installation check

We should now see the newly added workload cluster registered in Nova Control Plane:

```bash
kubectl --context=${NOVA_CONTROLPLANE_CONTEXT} get clusters
```

```text
NAME    K8S-VERSION   K8S-CLUSTER   REGION        ZONE            READY   IDLE   STANDBY
wlc-1   1.32          nova-wlc-1    us-central1   us-central1-f   True    True   False
wlc-2   1.32          nova-wlc-2    us-central1   us-central1-c   True    True   False
```

To get further insight into the clusters' available resources, use the following command. Please note that this command runs `get clusters` along with the Nova plugin.

```bash
kubectl nova --context=${NOVA_CONTROLPLANE_CONTEXT} get clusters
```

```text

  | CLUSTER NAME                  | K8S VERSION | CLOUD PROVIDER | REGION        | STATUS        | 
  |----------------------------------------------------------------------------------------------|  
  | wlc-1                         | 1.32        | gce            | us-central1   | ClusterReady  | 
  |----------------------------------------------------------------------------------------------|  
  |                                              NODES                                           |  
  |----------------------------------------------------------------------------------------------|  
  | NAME                                                 | AVAILABLE   | AVAILABLE   | AVAILABLE | 
  |                                                      | CPU         | MEMORY      | GPU       | 
  |                                                                                              | 
  | gke-nova-wlc-1-default-pool-6d89fc13-n5p8            | 328m        | 2137252992  | 0         | 
  | gke-nova-wlc-1-default-pool-b3163bd9-q21c            | 419m        | 2315296512  | 0         | 
  | gke-nova-wlc-1-default-pool-b7f3238d-mwzb            | 586m        | 2278604544  | 0         | 
  |                                                                                              | 
  |                      NODES' TAINTS                                                           |
  |                                                                                              |                                                                     
  |----------------------------------------------------------------------------------------------|  



  | CLUSTER NAME                  | K8S VERSION | CLOUD PROVIDER | REGION        | STATUS        | 
  |----------------------------------------------------------------------------------------------|  
  | wlc-2                         | 1.32        | gce            | us-central1   | ClusterReady  | 
  |----------------------------------------------------------------------------------------------|  
  |                                              NODES                                           |  
  |----------------------------------------------------------------------------------------------|  
  | NAME                                                 | AVAILABLE   | AVAILABLE   | AVAILABLE | 
  |                                                      | CPU         | MEMORY      | GPU       | 
  |                                                                                              | 
  | gke-nova-wlc-2-default-pool-51b8e1fa-pbp7            | 404m        | 2252381952  | 0         | 
  | gke-nova-wlc-2-default-pool-7d936330-jvsl            | 555m        | 2242110592  | 0         | 
  | gke-nova-wlc-2-default-pool-cc368a7e-f5xq            | 374m        | 2236653312  | 0         | 
  |                                                                                              | 
  |                      NODES' TAINTS                                                           |
  |                                                                                              |                                                                     
  |----------------------------------------------------------------------------------------------|  

```

# Run Workloads 

You can now run workloads on your workload clusters by following the various tutorials available here:

[Nova Tutorials](Tutorials/poc-policy-based-scheduling.md)

# Uninstall Nova


## Uninstall Nova Agent from Workload cluster

```bash
 kubectl nova uninstall agent --context=${K8S_CLUSTER_CONTEXT_1} ${NOVA_WORKLOAD_CLUSTER_1}
```

Note that `kubectl nova uninstall agent` does not delete the $\{NOVA_NAMESPACE\} from the workload cluster.
Feel free to manually delete the $\{NOVA_NAMESPACE\} from the workload cluster, unless that cluster is hosting the Nova Control Plane.

## Uninstall Nova Control Plane
To uninstall Nova Control Plane components, run:

```bash
kubectl nova uninstall control-plane --context=${K8S_HOSTING_CLUSTER_CONTEXT} ${NOVA_CONTROLPLANE_CONTEXT}
```

Here, `nova` specified as the last argument is the name of your Nova control plane (chosen at the install step).
Default namespace is `elotl`.

When removing the control plane we leave the `nova-scheduling-exclusions` ConfigMap in place. If You want to remove it as well, run:

```bash
kubectl delete configmap nova-scheduling-exclusions -n ${NOVA_NAMESPACE} --context=${K8S_HOSTING_CLUSTER_CONTEXT}
```

{/* --- */}
[etcd]: https://etcd.io/ "etcd"
{/* --- */}
