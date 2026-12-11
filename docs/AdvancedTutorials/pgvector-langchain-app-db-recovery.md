---
title: Disaster Recovery for PGVector Langchain Application with Percona PostgreSQL
sidebar_position: 3
description: Disaster Recovery for PGVector Langchain Application with Percona PostgreSQL Tutorial
---

# Disaster Recovery for PGVector Langchain Application with Percona PostgreSQL

**Note:** This tutorial is based on **Nova 0.9.3**. Newer versions may require adjustments.

## Overview

This tutorial shows disaster recovery for the PostgreSQL database behind an AI application that stores embeddings with the [pgvector](https://github.com/pgvector/pgvector) extension, for example a Langchain application. Nova places the primary and standby Percona PostgreSQL clusters on different workload clusters. A `RecoveryPlan` fails over to the standby and points HAProxy to it.

You will:
* set up S3 backups and upload the `pgvector` extension for the Percona operator
* install the Percona operator through Nova `SchedulePolicy` resources
* define a `RecoveryPlan` that sets the old primary to standby, promotes the standby, and points HAProxy to it
* simulate an alert, then verify that cluster 2 is the new primary and HAProxy points to it
* clean up

## Prerequisites

* AWS Cli
* yq
* kubectl
* Nova Control Plane installed with 3 workload clusters connected

The paths to files will be defined relatively to [try-nova](https://github.com/elotl/try-nova) root directory.

We will first export these environment variables so that subsequent steps in this tutorial can be easily followed.

```sh { name=init_variables category=ignore }
export NOVA_NAMESPACE=elotl
export NOVA_CONTROLPLANE_CONTEXT=nova
export NOVA_WORKLOAD_CLUSTER_1=wlc-1
export NOVA_WORKLOAD_CLUSTER_2=wlc-2
```

Export these additional environment variables if you installed Nova using the tarball.

```sh { name=init_variables category=ignore }
export K8S_HOSTING_CLUSTER_CONTEXT=k8s-cluster-hosting-cp
export NOVA_WORKLOAD_CLUSTER_1=wlc-1
export NOVA_WORKLOAD_CLUSTER_2=wlc-2
```

Alternatively export these environment variables if you installed Nova using setup scripts provided in the [try-nova repository](https://github.com/elotl/try-nova).

```sh { name=init_variables category=ignore }
export K8S_HOSTING_CLUSTER_CONTEXT=kind-hosting-cluster
export K8S_CLUSTER_CONTEXT_1=kind-wlc-1
export K8S_CLUSTER_CONTEXT_2=kind-wlc-2
```

## Setting Up S3 Access for Backups
Our first step involves setting up an S3 bucket for backups. Follow these commands to create a bucket and configure access:

1. Create S3 bucket

```sh
REGION=eu-west-2

aws s3api create-bucket \
    --bucket nova-postgresql-backup \
    --region $REGION \
    --create-bucket-configuration LocationConstraint=$REGION
```

2. Create IAM Policy:

```sh
aws iam create-policy \
    --policy-name read-write-list-s3-nova-postgresql-backup \
    --policy-document file://examples/pgvector-disaster-recovery/s3-policy.json
```

3. List Policies to Verify:

```sh
aws iam list-policies --query 'Policies[?PolicyName==`read-write-list-s3-nova-postgresql-backup`].Arn' --output text
```

4. Create User and Attach Policy:

```sh
aws iam create-user --no-cli-pager --user-name s3-backup-service-account

POLICYARN=$(aws iam list-policies --query 'Policies[?PolicyName==`read-write-list-s3-nova-postgresql-backup`].Arn' --output text)
aws iam attach-user-policy \
    --policy-arn $POLICYARN \
    --user-name s3-backup-service-account

aws iam create-access-key --user-name s3-backup-service-account
```

***NOTE*** Before rerunning this tutorial make sure that used bucket is empty.

```sh
{
    "AccessKey": {
        "UserName": "s3-backup-service-account",
        "AccessKeyId": "AKIAXXXX",
        "Status": "Active",
        "SecretAccessKey": "VaC0xxxx",
        "CreateDate": "2023-12-13T13:59:34+00:00"
    }
}
```

Note down the AccessKeyId and SecretAccessKey values and substitute in `examples/pgvector-disaster-recovery/template-s3-bucket-access-key-secret.txt`

```sh
base64 -i examples/pgvector-disaster-recovery/template-s3-bucket-access-key-secret.txt
```

Place output in `examples/pgvector-disaster-recovery/s3-access-secret.yaml`

## Uploading pgvector Postgres extension

In order to use pgvector we need to place it in s3 so that Percona operator can find it and install it. In this example we'll use the same s3 bucket as we do for backups, just for simplicity. To do that, simply run

```sh  { name=upload-to-s3 cwd=../../try-nova-public-dir category=step-1 }
aws s3 cp --profile my-aws-profile --endpoint-url http://172.18.255.240:9000 examples/pgvector-disaster-recovery/pgvector-pg15-0.5.1.tar.gz s3://nova-postgresql-backup/pgvector-pg15-0.5.1.tar.gz
```

## Installing Percona PostgreSQL Operator

Now let's install the Percona PostgreSQL Operator and set up the clusters:

1. Create Schedule Policies:
Below policies will schedule PostgreSQL Operator to cluster 1 and 2, primary PostgreSQL cluster to 1 and standby to 2. HaProxy will be also scheduled to cluster 2.

```sh { name=install-percona-operator-in-nova cwd=../../try-nova-public-dir category=step-1 }
kubectl --context=${NOVA_CONTROLPLANE_CONTEXT} create -f examples/pgvector-disaster-recovery/schedule-policies.yaml
```

2. Clone Percona PostgreSQL Repository:

```sh { name=clone-psql-repository cwd=../../try-nova-public-dir category=step-1 }
REPO_DIR="percona-postgresql-operator"
REPO_URL="https://github.com/percona/percona-postgresql-operator"
REPO_BRANCH="v2.3.0"

if [ -d "$REPO_DIR" ]; then
    rm -rf $REPO_DIR
fi

git clone -b $REPO_BRANCH $REPO_URL
```

3. Proceed with installing Percona PostgreSQL Operator

```sh { name=install-psql-cluster-1 cwd=../../try-nova-public-dir category=step-1 }
echo "Creating operator namespace"
kubectl --context=${NOVA_CONTROLPLANE_CONTEXT} create ns pgvector-operator --dry-run=client -o yaml | yq e ".metadata.labels.psql-cluster = \"all\"" | kubectl --context=${NOVA_CONTROLPLANE_CONTEXT} apply -f -

echo "Installing operator to cluster all"
cat percona-postgresql-operator/deploy/bundle.yaml | \
./add_labels.sh -l psql-cluster=all | \
-f -
```

When running on AWS use:

```sh { name=install-s3-secret cwd=../../try-nova-public-dir }
# echo "Settting up s3 access"
cat examples/pgvector-disaster-recovery/s3-access-secret.yaml | \
./add_labels.sh -l psql-cluster=all | \
kubectl --context=${NOVA_CONTROLPLANE_CONTEXT} --namespace pgvector-operator create -f -
```

and when running locally with Minio:

```sh { name=install-s3-secret-minio cwd=../../try-nova-public-dir category=step-1 }
# echo "Settting up s3 access"
cat examples/pgvector-disaster-recovery/s3-access-secret-minio.yaml | \
./add_labels.sh -l psql-cluster=all | \
kubectl --context=${NOVA_CONTROLPLANE_CONTEXT} --namespace pgvector-operator create -f -
```

4. Configure 2 PostgreSQL clusters

```sh { name=install-psql-cluster-1 cwd=../../try-nova-public-dir category=step-1 }
cat examples/pgvector-disaster-recovery/cluster_1_cr.yaml | \
./add_labels.sh -l psql-cluster=cluster-1 | \
kubectl --context=${NOVA_CONTROLPLANE_CONTEXT} --namespace pgvector-operator create -f -
```

```sh { name=install-psql-cluster-2 cwd=../../try-nova-public-dir category=step-1 }
cat examples/pgvector-disaster-recovery/cluster_2_cr.yaml | \
./add_labels.sh -l psql-cluster=cluster-2 | \
kubectl --context=${NOVA_CONTROLPLANE_CONTEXT} --namespace pgvector-operator create -f -
```

5. Setup loadbalancer in front of our databases.
LoadBalancer is needed to keep supporting client connection after the recovery switch is made. For our example we'll use HAProxy. We'll need address of our active PostgreSQL cluster. To get it, you can run:

```sh { name=get-pg-cluster1-host cwd=../../try-nova-public-dir category=step-1 }
kubectl wait perconapgcluster/cluster1 -n psql-operator --context=${K8S_CLUSTER_CONTEXT_1} '--for=jsonpath={.status.host}' --timeout=300s
DB_HOST=$(kubectl --context=${K8S_CLUSTER_CONTEXT_1} get perconapgcluster/cluster1 -n psql-operator -o jsonpath='{.status.host}')
```

```sh { name=create-haproxy-config cwd=../../try-nova-public-dir category=step-1 }
envsubst < "examples/pgvector-disaster-recovery/haproxy.cfg" > "./haproxy.cfg"
kubectl --context=${NOVA_CONTROLPLANE_CONTEXT} create configmap haproxy-config --from-file=haproxy.cfg=./haproxy.cfg --dry-run=client -o yaml | \
./add_labels.sh -l cluster=cluster-ha-proxy | \
kubectl --context=${NOVA_CONTROLPLANE_CONTEXT} apply -f -
```

And then apply actual HAProxy deployment and service

```sh { name=install-haproxy cwd=../../try-nova-public-dir category=step-1 }
kubectl --context=${NOVA_CONTROLPLANE_CONTEXT} create -f examples/pgvector-disaster-recovery/haproxy.yaml
```

## Setup RecoveryPlan

```yaml
apiVersion: recovery.elotl.co/v1alpha1
kind: RecoveryPlan
metadata:
  name: psql-primary-failover-plan
spec:
  alertLabels:
    app: percona-postgresql-cluster-1
  steps:
    - type: patch  # set cluster 1 to standby
      patch:
        apiVersion: "pgv2.percona.com/v2
        resource: "perconapgclusters"
        namespace: "pgvector-operator"
        name: "cluster1"
        override:
          fieldPath: "spec.standby.enabled"
          value:
            raw: true
        patchType: "application/merge-patch+json"
    - type: patch  # set cluster 2 as new primery
      patch:
        apiVersion: "pgv2.percona.com/v2"
        resource: "perconapgclusters"
        namespace: "pgvector-operator"
        name: "cluster2"
        override:
          fieldPath: "spec.standby.enabled"
          value:
            raw: false
        patchType: "application/merge-patch+json"
    - type: readField  # read cluster 2 host
      readField:
        apiVersion: "pgv2.percona.com/v2"
        resource: "perconapgclusters"
        namespace: "pgvector-operator"
        name: "cluster2"
        fieldPath: "status.host"
        outputKey: "Cluster2IP"
    - type: patch  # update HAProxy to point to cluster 2
      patch:
        apiVersion: "v1"
        resource: "configmaps"
        namespace: "default"
        name: "haproxy-config"
        override:
          fieldPath: "data"
          value:
            raw: {"haproxy.cfg": "defaults\n    mode tcp\n    timeout connect 5000ms\n    timeout client 50000ms\n    timeout server 50000ms\n\nfrontend fe_main\n    bind *:5432\n    default_backend be_db_2\n\nbackend be_db_2\n    server db2 {{ .Values.Cluster2IP }}:5432 check"}
        patchType: "application/merge-patch+json"

```

### Let's run

Recovery plan will read the host of standby cluster, so we need to make sure it was assigned, before proceeding
```sh { name=is-host-set-for-pgcluster2 cwd=../../try-nova-public-dir category=step-1 }
kubectl wait perconapgclusters/cluster2 -n pgvector-operator --context=${NOVA_CONTROLPLANE_CONTEXT} '--for=jsonpath={.status.host}' --timeout=300s
```

Add recovery plan
```sh { name=create-recovery-plan cwd=../../try-nova-public-dir category=step-1 }
kubectl --context=${NOVA_CONTROLPLANE_CONTEXT} create -f examples/pgvector-disaster-recovery/recovery-plan.yaml
```

In production systems alerts will be sent to Nova through recovery webhook, by some metrics service like Prometheus with Alertmanager. For ease of this tutorial we will simulate receiving an alert by adding it to Nova. When the alert is added Nova looks for recovery plan by matching alert labels to recovery plan labels. Once it finds the recovery plan it executes it.
```sh { name=create-received-alert cwd=../../try-nova-public-dir category=step-1 }
kubectl --context=${NOVA_CONTROLPLANE_CONTEXT} create -f examples/pgvector-disaster-recovery/received-alert.yaml
```

### Let's verify if recovery succeeded

Check if cluster 1 (in our tutorial we assume it fails) is set to standby.
```sh { category=input name=get-cluster-1-standby-enabled category=step-1 }
kubectl wait perconapgclusters/cluster1 -n pgvector-operator --context=${NOVA_CONTROLPLANE_CONTEXT} '--for=jsonpath={.spec.standby.enabled}'=true --timeout=180s
```

Check if cluster 2 took over the role of primary - standby false.
```sh { category=input name=get-cluster-2-standby-disabled category=step-1}
kubectl wait perconapgclusters/cluster2 -n pgvector-operator --context=${NOVA_CONTROLPLANE_CONTEXT} '--for=jsonpath={.spec.standby.enabled}'=false --timeout=180s
```

Check if HAProxy is now connected to the new primary cluster - cluster 2.
```sh { category=input name=get-ha-proxy-changed-to-db2 category=step-1 }
kubectl get cm/haproxy-config --context=${NOVA_CONTROLPLANE_CONTEXT} -n default -o jsonpath='{.data.haproxy\.cfg}' | grep 'server db2'
```

``` sh {category=output}
server db2 172.18.255.240:5432 check
```

# Cleanup

```sh { name=delete-received-alert cwd=../../try-nova-public-dir category=step-1}
kubectl --context=${NOVA_CONTROLPLANE_CONTEXT} delete -f examples/pgvector-disaster-recovery/received-alert.yaml
```

```sh { name=delete-recovery-plan cwd=../../try-nova-public-dir category=step-1 }
kubectl --context=${NOVA_CONTROLPLANE_CONTEXT} delete -f examples/pgvector-disaster-recovery/recovery-plan.yaml
```

```sh { name=delete-haproxy cwd=../../try-nova-public-dir category=step-1 }
kubectl --context=${NOVA_CONTROLPLANE_CONTEXT} delete -f examples/pgvector-disaster-recovery/haproxy.yaml
```

```sh { name=delete-haproxy-config cwd=../../try-nova-public-dir category=step-1 }
kubectl --context=${NOVA_CONTROLPLANE_CONTEXT} create configmap haproxy-config --from-file=haproxy.cfg=examples/pgvector-disaster-recovery/haproxy.cfg --dry-run=client -o yaml | \
./add_labels.sh -l cluster=cluster-ha-proxy | \
kubectl --context=${NOVA_CONTROLPLANE_CONTEXT} delete -f -
```

```sh { name=delete-psql-cluster-1 cwd=../../try-nova-public-dir category=step-1 }
cat examples/pgvector-disaster-recovery/cluster_1_cr.yaml | \
./add_labels.sh -l psql-cluster=cluster-1 | \
kubectl --context=${NOVA_CONTROLPLANE_CONTEXT} --namespace pgvector-operator delete -f -
```

```sh { name=delete-psql-cluster-2 cwd=../../try-nova-public-dir category=step-1 }
cat examples/pgvector-disaster-recovery/cluster_2_cr.yaml | \
./add_labels.sh -l psql-cluster=cluster-2 | \
kubectl --context=${NOVA_CONTROLPLANE_CONTEXT} --namespace pgvector-operator delete -f -
```

```sh { name=delete-pgvector-operator cwd=../../try-nova-public-dir category=step-1 }
cat percona-postgresql-operator/deploy/bundle.yaml | \
./add_labels.sh -l psql-cluster=all | \
kubectl --context=${NOVA_CONTROLPLANE_CONTEXT} --namespace pgvector-operator delete -f -
```

```sh { name=delete-pgvector-operator-namespace cwd=../../try-nova-public-dir category=step-1 }
kubectl --context=${NOVA_CONTROLPLANE_CONTEXT} create ns pgvector-operator --dry-run=client -o yaml | yq e ".metadata.labels.psql-cluster = \"all\"" | kubectl --context=${NOVA_CONTROLPLANE_CONTEXT} delete -f -
```

```sh { name=delete-schedule-policies cwd=../../try-nova-public-dir category=step-1 }
kubectl --context=${NOVA_CONTROLPLANE_CONTEXT} delete -f examples/pgvector-disaster-recovery/schedule-policies.yaml
```
