[![Lint and Unit Test](https://github.com/elotl-nova/elotl-nova/actions/workflows/unit_test.yml/badge.svg?branch=main)](https://github.com/elotl-nova/elotl-nova/actions/workflows/unit_test.yml?query=branch%3Amain)
[![E2E kind](https://github.com/elotl-nova/elotl-nova/actions/workflows/e2e_kind.yaml/badge.svg?branch=main)](https://github.com/elotl-nova/elotl-nova/actions/workflows/e2e_kind.yaml?query=branch%3Amain)

# Nova

Nova is a policy-driven, cloud-agnostic, fleet manager for Kubernetes clusters. It enables users to schedule Kubernetes workloads across a fleet of clusters
via a number of flexible scheduling policies. 

Schedule Policy types supported in Nova, include
* [Capacity-based Scheduling](https://docs.elotl.co/nova/Tutorials/poc-capacity-based-scheduling/): Allows Kubernetes workloads to be placed
on those workload clusters that have sufficient capacity of CPU, Memory and GPUs.

* [Group Scheduling](https://docs.elotl.co/nova/concepts/placement-behavior/grouping-and-co-location/): Allows a group of Kubernetes workloads to be placed together
on the same workload cluster.

* [Spread Scheduling](https://docs.elotl.co/nova/concepts/placement-behavior/spread-scheduling/): Allows the same Kubernetes workloads to be duplicated
across a set of workload clusters in the fleet.

* [Fill-and-Spill Scheduling](https://docs.elotl.co/nova/concepts/placement-behavior/fill-and-spill-scheduling/): Allows workloads to be preferentially placed
on higher-priority workload clusters.

In addition to scheduling workloads, Nova provides these features for fleet management:
* [Just-in-Time Workload Clusters](https://docs.elotl.co/nova/concepts/placement-lifecycle/just-in-time-workload-clusters/)
JIT clusters is the capability in Nova to automatically delete (or put in standby-mode) those workload clusters in the fleet that do not 
have Nova-scheduled workloads.  When new workloads are received at the Nova control plane, these deleted (or standby) clusters will be 
recreated (or resumed) as needed.

* [Disaster Recovery - Tech Preview](https://docs.elotl.co/nova/advanced-use-cases/disaster-recovery-and-failover/): Nova allows for the automation of the 
disaster recovery of databases such as [Postgres](https://docs.elotl.co/nova/AdvancedTutorials/pgvector-langchain-app-db-recovery/) 
and [FerretDB](https://docs.elotl.co/nova/AdvancedTutorials/ferretdb-percona-psql-operator-disaster-recovery/).

## Quick start

Try Nova on your laptop with three [Kind](https://kind.sigs.k8s.io/) clusters: one hosts the Nova control
plane and two are workload clusters. You need Docker, kind, kubectl, jq and envsubst.

1. Install `novactl` from the [latest release](https://github.com/elotl-nova/elotl-nova/releases/latest), make it
   executable, put it on your `PATH`, and install it as a kubectl plugin with `sudo novactl kubectl-install`.
2. Create the clusters and install Nova (the same scripts are published as
   [elotl/try-nova](https://github.com/elotl/try-nova)):

   ```sh
   cd try-nova-public-dir
   export NOVA_NAMESPACE=elotl NOVA_CONTROLPLANE_CONTEXT=nova \
     K8S_CLUSTER_CONTEXT_1=k8s-cluster-1 K8S_CLUSTER_CONTEXT_2=k8s-cluster-2 \
     K8S_HOSTING_CLUSTER_CONTEXT=kind-hosting-cluster K8S_HOSTING_CLUSTER=hosting-cluster \
     NOVA_WORKLOAD_CLUSTER_1=wlc-1 NOVA_WORKLOAD_CLUSTER_2=wlc-2
   ./scripts/setup_env_on_kind.sh
   export KUBECONFIG=$HOME/.nova/nova/nova-kubeconfig:$PWD/kubeconfig-cp:$PWD/kubeconfig-workload-1:$PWD/kubeconfig-workload-2
   kubectl --context=nova get clusters
   ```

3. Continue with the first tutorial in [try-nova-public-dir/README.md](try-nova-public-dir/README.md), which
   spreads an Nginx deployment 20:80 across the two workload clusters. That README also covers inotify
   limits on Linux and teardown.

## Architecture

```mermaid
flowchart LR
  user(["kubectl / CI / GitOps"]) -->|"apply workloads and SchedulePolicies"| api
  subgraph cp["Nova control plane (hosting cluster)"]
    api["Nova API server<br/>(kube-apiserver, etcd, controller-manager)"]
    sched["nova-scheduler"]
    sched <-->|"watch policies and workloads,<br/>record placement decisions"| api
  end
  subgraph w1["Workload cluster 1"]
    a1["nova-agent"] --> k1["Kubernetes API"]
  end
  subgraph w2["Workload cluster N"]
    a2["nova-agent"] --> k2["Kubernetes API"]
  end
  a1 <-->|"pull scheduled objects,<br/>report cluster and object status"| api
  a2 <--> api
```

Users talk to the Nova API server as if it were a single Kubernetes cluster. `nova-scheduler` matches each
resource against `SchedulePolicy` objects and picks the workload cluster(s) to place it on. A `nova-agent`
in each workload cluster creates the placed objects locally and reports status back. Agents communicate
with the control plane only through the Kubernetes API; there is no direct connection between the scheduler
and the agents. See [Concepts](docs/concepts/index.md) for details.

## Design and process notes

* **End-to-end testing:** E2E suite is expensive to run, so they are not automatically initiated on every commit. Instead, before a PR is
reviewed, developer runs all e2e tests and all tutorials on Kind. Cloud e2e tests are also invoked by the developer, from the PR, rather than required before merge, because of costs involved.

* **Just-in-Time clusters:** JIT calls each cloud provider's tools directly instead of going through a cloud-agnostic
abstraction layer. This is deliberate: we want to evaluate JIT against a range of organizational goals before adding an
abstraction.

* **Disaster recovery** is a Tech Preview feature.

## Releases

* [Nova v1.5](https://docs.elotl.co/nova/intro/)
  * Improved scalability
  * Helm installation
  * Resource-aware placement support for NVIDIA GPU DRA and for Dynamo, LeaderWorkerSet, and KServe custom resources
  * Schedule-only mode

* [Nova v1.4](https://docs.elotl.co/nova/intro/)
  * Adds improvements in security, usability, and scale testing.
  * Adds support for placement of Nova interoperation with NVIDIA NIM, including NIMService placement on a single cluster (SkyNIM) and across clusters (SuperSkyNIM).

* [Nova v1.3](https://docs.elotl.co/nova/intro/)
  * Adds support for cross-cluster placement (aka SuperNova), with specialized support for SkyRay cross-cluster scheduling with Cluster Mesh (aka SuperSkyRay)

* [Nova v1.2](https://docs.elotl.co/nova/intro/)
  * Adds support for AMD GPU resource handling

* [Nova v1.1](https://docs.elotl.co/nova/intro/)
  * Adds support for [Nova interoperation with KubeRay (SkyRay)](https://www.youtube.com/watch?v=JyRZApYsci4)
  * Adds [Fill-and-Spill Schedule Policy](https://docs.elotl.co/nova/Tutorials/fill-and-spill-scheduling/)
  * Adds updates to [Just-in-Time workload clusters](https://docs.elotl.co/nova/Tutorials/poc-standby-workload-cluster/) 

* Nova v1.0
  * Adds support for [Nova interoperation with Luna](https://www.elotl.co/blog/right-place-right-size-using-an-autoscaler-aware-multi-cluster-kubernetes-fleet-manager-for-mlai-workloads)

* Nova <=v0.9.8
  * Capacity-based scheduling, Group Scheduling, Spread Scheduling
  * Just-in-Time workload clusters
  * Automation of Disaster-Recovery for Databases

## Related projects

* Luna is a Kubernetes cluster autoscaler from Elotl, the original authors of Nova.
Luna is optional: Nova works with no autoscaler, with the Kubernetes Cluster Autoscaler, or with Luna.

## Documentation

The documentation source lives in [docs/](docs/) and is published at
[docs.elotl.co](https://docs.elotl.co/nova/intro/):

| Topic | In this repo | Published |
| --- | --- | --- |
| Introduction | [docs/intro.md](docs/intro.md) | [docs.elotl.co](https://docs.elotl.co/nova/intro/) |
| Installation | [docs/installation_novactl.md](docs/installation_novactl.md) | [docs.elotl.co](https://docs.elotl.co/nova/installation_novactl/) |
| Concepts | [docs/concepts/](docs/concepts/index.md) | [docs.elotl.co](https://docs.elotl.co/nova/concepts/) |
| Schedule Policy configuration | [docs/configuration.md](docs/configuration.md) | [docs.elotl.co](https://docs.elotl.co/nova/configuration/) |
| Tutorials | [docs/Tutorials/](docs/Tutorials/) | [docs.elotl.co](https://docs.elotl.co/nova/Tutorials/poc-policy-based-scheduling/) |
| `kubectl nova` reference | [docs/KubectlNovaReference/](docs/KubectlNovaReference/) | |
| Troubleshooting | [docs/troubleshooting.md](docs/troubleshooting.md) | [docs.elotl.co](https://docs.elotl.co/nova/troubleshooting/) |
| FAQ | [docs/faq.md](docs/faq.md) | [docs.elotl.co](https://docs.elotl.co/nova/faq/) |

### Conference Talks

2024
* **SkyRay: Seamlessly Extending KubeRay to Multi-Cluster Multi-Cloud Operation**: https://www.youtube.com/watch?v=JyRZApYsci4, Anne Holler, KubeCon NA, AI Day, Nov 2024.
* **Gen-AI at Scale: Simplifying Orchestration of Healthcare Applications Across Multi-Clusters**: https://www.youtube.com/watch?v=BWV4MOBUd34, Selvi Kadirvel, Christoper Nuland, KubeCon EU, AI day, March 2024. 
* **Resource-Aware Scheduling for Production GenAI with RAG running on Multicluster Cloud Kubernetes**: https://www.youtube.com/watch?v=ZeCy-Fhkbk0, Anne Holler, Dave Southwell, KubeCon NA, AI Day, Nov 2024.

2023
* **Zero-touch fault-tolerance for Cloud-native Geo-distributed Databases**: https://www.youtube.com/watch?v=0raGKsu_UPIData, Selvi Kadirvel, Aman Nijhawan, KubeCon NA, Data on Kubernetes, Nov 2023.
* **Stop Worrying and Keep Querying, Using Automated Multi-Region Disaster Recovery**: https://www.youtube.com/watch?v=G4qkCPdV56M, Shivani Gupta, Sergey Pronin, KubeCon NA, Data on Kubernetes, Nov 2023.
* **The missing piece of your GitOps pipeline**: https://www.youtube.com/watch?v=t4s9s8N5erw, Selvi Kadirvel, Pawel Bojanowski, CloudNative Rejekts, KubeCon EU, April 2023.
* **Reducing the Toil and Risk of Multi-cluster K8s Version Upgrade using Elotl Nova + JIT Clusters**: https://www.youtube.com/watch?v=8wRSw9EZUQI, Anne Holler, CloudNative Rejekts, KubeCon EU, April 2023.

## Contributing

Contributions are welcome. Start with [CONTRIBUTING.md](CONTRIBUTING.md), which covers the development
setup and which tests you can run locally, including the end-to-end tests on Kind. See also the
[Code of Conduct](CODE_OF_CONDUCT.md), [Governance](GOVERNANCE.md), [Roadmap](ROADMAP.md) and, for
reporting vulnerabilities, [SECURITY.md](SECURITY.md).

## Support, Discussion, and Community

If you have questions about Nova and/or need help with installation or usage, please join us in `#elotl-nova` on the [CNCF Slack](https://slack.cncf.io). [SUPPORT.md](SUPPORT.md) explains how to get help, report a bug and which
releases are supported.


## License
Copyright The Nova Authors

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the License. You may obtain a copy of the License at

http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific language governing permissions and limitations under the License.

## Contributors

* Anne Holler (@amholler)
* Maciek Urbański (@murbans1)
* Selvi Kadirvel (@selvik)
* Paweł Bojanowski (@hidalgopl)
* Jan Baraniewski (@janekbaraniewski)
* Chi Su (@sunstick)
* Aruna Vellanki (@arunavellanki2023)
* Henry Prêcheur (@henryprecheur)
* Justin Willoughby (@githubjbw)
* Gus Waldspurger (@gustrain)
* Shivani Gupta
* Mary Anthony (@moxiegirl)
* Madhuri Yechuri (@myechuri)

