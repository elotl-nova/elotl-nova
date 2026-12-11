---
title: Supported API Resources
sidebar_label: Supported API Resources
description: 'Kubernetes API Resources Supported by Nova'
---
# Supported API Resources

### Standard Kubernetes Objects

Nova supports scheduling the following standard Kubernetes objects:

* configmaps
* namespaces
* persistentvolumeclaims
* pods
* secrets
* serviceaccounts
* services
* daemonsets
* deployments
* replicasets
* statefulsets
* horizontalpodautoscalers
* cronjobs
* jobs
* ingressclasses
* ingresses
* networkpolicies
* clusterrolebindings
* clusterroles
* rolebindings
* roles
* mutatingwebhookconfigurations
* validatingwebhookconfigurations
* priorityclasses
* resourceclaimtemplates
* resourceclaims
* customresourcedefinitions

### Custom Resource Objects

Nova also supports scheduling custom resource objects defined by CRDs.  If a custom resource object uses compute resources, Nova needs to be able to determine the object's resource requirements to perform capacity-aware placement.  Nova currently recognizes the resource requirements for the following AI-related custom resource objects:

* NIMCaches, NIMServices; handled on the target workload cluster by NVIDIA [NIM Operator](https://docs.nvidia.com/nim-operator/latest/quickstart.html)
* RayClusters, RayServices, and RayJobs; handled on the target workload cluster by [KubeRay](https://docs.ray.io/en/latest/cluster/kubernetes/index.html)
* DynamoGraphDeployments; handled on the target workload cluster by NVIDIA [Dynamo](https://github.com/ai-dynamo/dynamo)
* LeaderWorkerSet; handled on the target workload cluster by Kubernetes [LeaderWorkerSet Operator](https://lws.sigs.k8s.io/docs/overview/)
* InferenceService; handled on the target workload cluster by [KServe](https://kserve.github.io/website/docs/intro)
* PyTorchJob; handled on the target workload cluster by [Kubeflow Training Operator V1](https://www.kubeflow.org/docs/components/trainer/legacy-v1/user-guides/pytorch/)
* JobSet; handled on the target workload cluster by [Kubernetes Jobset Controller](https://github.com/kubernetes-sigs/jobset)
* Milvus; handled on the target workload cluster by [Milvus Operator](https://github.com/zilliztech/milvus-operator)

For most of these custom resource object types, Nova uses [Karta](https://github.com/run-ai/karta) to parse the associated resource requirements.

### Note on Webhook Objects

Note that special care must be taken when Nova is used to place mutatingwebhookconfigurations or validatingwebhookconfigurations objects.
While webhooks scheduled by Nova on target workload cluster(s) work as expected, the webhook versions deployed on the Nova control plane
always fail, since no pods run directly on the Nova CP.  Hence, webhooks submitted for Nova scheduling should have failurePolicy set to
Ignore and timeoutSeconds set to (say) 1.  Nova can be configured to replace those values in the version it places on the target workload cluster(s) via
per-cluster field overrides included the relevant placement policy.
