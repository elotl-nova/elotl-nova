# Nova + Truss on kind

Nova places a [Truss](https://github.com/basetenlabs/truss) model server onto one of two kind
workload clusters, then moves it to the other one when the `SchedulePolicy` changes.

The model (`truss-demo/model/model.py`) is a dependency-free keyword sentiment scorer, so the image
builds quickly and runs on CPU. Its response includes the node name, which shows which
workload cluster served the request.

## Prerequisites

docker, kind, kubectl, jq, envsubst, python3, and `kubectl nova` (see `try-nova-public-dir/README.md`).
`run.sh build` installs Truss into `./.venv` if it isn't already there.

## Run

```bash
./run.sh all           # kind clusters + Nova, build/load image, apply policy + workload, predict
./run.sh move wlc-2    # retarget the policy; Nova moves the Deployment + Service
./run.sh test          # port-forward to wherever it landed and send a prediction
./run.sh clean         # remove workload + policy from Nova
./run.sh down          # delete the kind clusters
```

The steps are also available one at a time: `up`, `build`, `deploy`, `status`, `test`.
Set `TARGET_CLUSTER` to pick the initial cluster (default `wlc-1`).

## How it fits together

- `run.sh up` runs `try-nova-public-dir/scripts/setup_env_on_kind.sh` from this directory, so the
  `kubeconfig-*` files land here instead of in the repo root. Contexts: `nova` (in
  `~/.nova/nova/nova-kubeconfig`), `kind-wlc-1`, and `kind-wlc-2`.
- `truss image build` produces `truss-demo:dev`, which serves on port 8080 at `/v1/models/model`
  (health) and `/v1/models/model:predict`. It is side-loaded into **both** workload clusters with
  `kind load docker-image`. The Nova control plane doesn't run pods, so it doesn't need the image.
  The manifest uses `imagePullPolicy: Never`.
- `policy.yaml` selects resources labeled `nova-policy: truss` in `default` and pins them with
  `clusterSelector` on `kubernetes.io/metadata.name`. The Deployment and Service both carry the label,
  so they move together.
