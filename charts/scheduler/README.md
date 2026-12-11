# Nova Scheduler Helm Chart

This Helm chart installs etcd as a dependency for the Nova control plane scheduler.

## Prerequisites

- Kubernetes 1.19+
- Helm 3.2+

## TLS Certificates

Certificates can be configured in two ways:

### Option 1: Auto-generate (Default)

Set `etcd.certs.generate: true` (default). A Helm pre-hook Job generates certificates and creates the `etcd-cert` Secret before the etcd StatefulSet is created:

1. **`cert-generator`** container (`alpine/openssl:3.5.6`) generates CA-signed certificates into a shared `emptyDir` volume:
   - CA certificate (`etcd-ca`)
   - Server certificate signed by the CA (with SANs for Kubernetes service discovery)
   - API server etcd client certificate signed by the same CA
   - Front proxy CA and client certificate
   - API server certificate and admin client certificate
   - Service account key pair (RSA 2048)
   - Webhook TLS certificate

2. **`secret-creator`** container (`alpine/kubectl`, tag from `kubectl.image.tag`) creates the following Secrets (skipped if already existing):
   - `etcd-cert` — CA, etcd server cert/key, API server etcd client cert/key
   - `nova-cert` — front-proxy-ca, front-proxy-client, CA, apiserver cert/key, apiserver etcd client, apiserver admin client, sa key pair
   - `nova-webhook-tls` — webhook TLS cert/key
   - `nova-webhook-ca` — CA certificate

3. **etcd StatefulSet** mounts the `etcd-cert` Secret at `/etc/kubernetes/pki/etcd`

4. The **API server** and **webhook** mount their respective Secrets directly

The `etcd-cert` Secret contains these keys:
- `ca.crt` - CA certificate
- `server.crt` - Server certificate
- `server.key` - Server private key
- `apiserver-etcd-client.crt` - API server etcd client certificate
- `apiserver-etcd-client.key` - API server etcd client private key

All certificates are signed by the same CA, ensuring the API server's client certificate is trusted by etcd.

### Option 2: Provide Existing Certificates

Set `etcd.certs.generate: false` and provide a secret name via `etcd.certs.existingSecret`:

```bash
helm install nova-scheduler . \
  --namespace nova \
  --set etcd.certs.generate=false \
  --set etcd.certs.existingSecret=my-etcd-cert-secret
```

The secret must contain:
- `ca.crt` - CA certificate
- `server.crt` - Server certificate
- `server.key` - Server private key
- `apiserver-etcd-client.crt` - API server etcd client certificate
- `apiserver-etcd-client.key` - API server etcd client private key

## Installation

```bash
# Default (auto-generate certificates)
helm install nova-scheduler . \
  --namespace nova \
  --create-namespace

# With custom certificates
helm install nova-scheduler . \
  --namespace nova \
  --create-namespace \
  --set etcd.certs.generate=false \
  --set etcd.certs.existingSecret=my-etcd-cert-secret
```

## Configuration

| Parameter | Description | Default |
|-----------|-------------|---------|
| `etcd.replicaCount` | Number of etcd replicas | `1` |
| `etcd.certs.generate` | Auto-generate certificates via pre-hook Job | `true` |
| `etcd.certs.existingSecret` | Secret name for pre-existing certificates | `""` |
| `etcd.image.repository` | etcd container image | `registry.k8s.io/etcd` |
| `etcd.image.tag` | etcd image tag | `3.6.10-0` |
| `etcd.image.pullPolicy` | Image pull policy | `Always` |
| `etcd.persistence.size` | PVC size for etcd data | `50Gi` |
| `etcd.persistence.storageClass` | Storage class for PVC | `""` |
| `etcd.resources` | CPU/memory limits | See values.yaml |
| `etcd.securityContext` | Pod/container security context | See values.yaml |
| `etcd.livenessProbe` | Liveness probe configuration | See values.yaml |
| `etcd.service.type` | Service type | `ClusterIP` |
| `schedulingExclusions.create` | Create the `nova-scheduling-exclusions` ConfigMap | `true` |
| `schedulingExclusions.namespaces` | Namespace patterns excluded from scheduling | See values.yaml |
| `schedulingExclusions.clusterScoped` | Cluster-scoped resource patterns excluded from scheduling | See values.yaml |
| `schedulingExclusions.labels` | Label selectors whose matches are excluded from scheduling | See values.yaml |

## Certificate Generation Details

When `etcd.certs.generate: true`, a Helm pre-hook Job runs before the etcd StatefulSet is created. The Job has two containers that run sequentially:

### Step 1: cert-generator (alpine/openssl:3.5.6)

Generates all certificates into `/etc/kubernetes/pki/`:

```
Main CA (nova-ca)
├── etcd/ server cert + key, apiserver-etcd-client cert + key
├── front-proxy-ca cert + key, front-proxy-client cert + key
├── apiserver cert + key
├── apiserver-client cert + key (nova-admin)
├── sa.key + sa.pub
└── webhook-tls cert + key
```

### Step 2: secret-creator (alpine/kubectl)

```bash
# Create the etcd-cert Secret for the API server to consume (skipped if exists)
if kubectl get secret etcd-cert -n <namespace>; then
    echo "Secret already exists, skipping"
    exit 0
fi
kubectl create secret generic etcd-cert \
    --from-file=ca.crt --from-file=server.crt --from-file=server.key \
    --from-file=apiserver-etcd-client.crt --from-file=apiserver-etcd-client.key
```

### Server Certificate SANs

**etcd server cert:**
- `*.{namespace}.svc.cluster.local`
- `*.{namespace}.svc`
- `localhost`
- `127.0.0.1`

**API server cert:**
- `*.{namespace}.svc.cluster.local`
- `*.{namespace}.svc`
- `localhost`
- `127.0.0.1`
