# Schedule Prometheus + Grafana stack via Nova

```ssh
./systest/nova/setup_e2e_test_novactl.sh
```

```
kubectx nova

kubectl apply -f namespace-policy.yaml
kubectl apply -f namespace.yaml

kubectl apply -f policy.yaml
```

```ssh
# Install complete stack with Helm
helm repo add prometheus-community https://prometheus-community.github.io/helm-charts
helm repo update

# Install with everything (Prometheus, Alertmanager, Grafana)
helm install prom prometheus-community/kube-prometheus-stack \
  --namespace monitoring --create-namespace\
  --set prometheus.prometheusSpec.resources.requests.memory=512Mi \
  --set prometheus.prometheusSpec.resources.requests.cpu=100m \
  --set alertmanager.alertmanagerSpec.resources.requests.memory=128Mi \
  --set alertmanager.alertmanagerSpec.resources.requests.cpu=50m \
  --set grafana.resources.requests.memory=128Mi \
  --set grafana.resources.requests.cpu=50m \
  --wait --timeout 5m
```

Label CRDs while hel install is in progress.
```
PROM_CRDS=(
  "alertmanagerconfigs.monitoring.coreos.com"
  "alertmanagers.monitoring.coreos.com" 
  "podmonitors.monitoring.coreos.com"
  "probes.monitoring.coreos.com"
  "prometheusagents.monitoring.coreos.com"
  "prometheuses.monitoring.coreos.com"
  "prometheusrules.monitoring.coreos.com"
  "scrapeconfigs.monitoring.coreos.com"
  "servicemonitors.monitoring.coreos.com"
  "thanosrulers.monitoring.coreos.com"
)

# Patch with idempotent merge (safe to re-run)
for CRD in "${PROM_CRDS[@]}"; do
  echo "Labeling $CRD..."
  kubectl patch crd "$CRD" --type=merge -p '{
    "metadata": {
      "labels": {
        "app.kubernetes.io/instance": "prom"
      }
    }
  }'
done
```

Wait for all pods to be ready (takes 2-3 minutes)
```ssh
kubectl wait --for=condition=ready pod -l app.kubernetes.io/name=prometheus -n monitoring --timeout=300s --context kind-workload-1
kubectl wait --for=condition=ready pod -l app.kubernetes.io/name=alertmanager -n monitoring --timeout=300s --context kind-workload-1
kubectl wait --for=condition=ready pod -l app.kubernetes.io/name=grafana -n monitoring --timeout=300s --context kind-workload-1
```

Check if working
```ssh
# Prometheus
kubectl port-forward -n monitoring svc/prom-kube-prometheus-stack-prometheus 9090:9090 --context kind-workload-1

# Alertmanager  
kubectl port-forward -n monitoring svc/prom-kube-prometheus-stack-alertmanager 9093:9093 --context kind-workload-1

# Grafana
kubectl port-forward -n monitoring svc/prom-grafana 3000:80 --context kind-workload-1
```

```ssh
./systest/nova/teardown_kind_cluster.sh
```