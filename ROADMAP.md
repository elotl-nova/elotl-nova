# Nova Roadmap

This roadmap lists the main areas the Nova maintainers plan to work on. It is a statement of intent, not
a commitment to specific dates. Priorities are discussed in GitHub issues; feedback and contributions are
welcome.

## Planned

### Interoperating with the Run:ai scheduler

Investigate how Nova can interoperate with the Run:ai scheduler to add automatic, resource-aware cluster
selection to Run:ai, building on Nova's earlier
[MultiKueue integration demo](https://www.youtube.com/watch?v=liab5OhkD7s&t=8s).

### Extending DRA support

Nova's GPU-aware placement works with Dynamic Resource Allocation (DRA) for NVIDIA GPUs, including
single-node topology constraints and multi-node NVLink (`ComputeDomain`) constraints. Next, extend DRA
support to AMD GPUs.

## Proposing roadmap items

Open a [feature request](https://github.com/elotl-nova/elotl-nova/issues/new?template=feature_request.md) describing
the use case. Maintainers review proposals and update this roadmap as priorities change.
