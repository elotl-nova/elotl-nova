# Support

Nova is a community project. Its maintainers and contributors help on a
best-effort basis: there is no commercial support and no response-time
commitment.

## Getting help

- **Questions:** ask in `#elotl-nova` on the [CNCF Slack](https://slack.cncf.io),
  or search the [issues](https://github.com/elotl-nova/elotl-nova/issues) and
  open one.
- **Bugs:** search the issues first, then open one with the bug report
  template. Include the Nova version, the Kubernetes version and cloud (or
  kind) of the hosting and workload clusters, the `SchedulePolicy` and
  resources involved, and what you expected to happen.
- **Diagnostics:** `kubectl nova status` checks the Nova Control Plane and its
  CRDs; [Troubleshooting](docs/troubleshooting.md) shows how to collect the
  control-plane and agent pod logs. Review logs and remove anything you don't
  want to share before attaching them to a public issue.
- **Feature ideas:** open a feature request, or add a comment or a thumbs-up
  to an existing one. Planned work is listed in [ROADMAP.md](ROADMAP.md).
- **Security vulnerabilities:** don't open a public issue. Follow
  [SECURITY.md](SECURITY.md).

## Supported versions

Fixes are made on `main` and ship in the next release. Only the latest
release is supported, so please check whether a problem still happens on it
before reporting.

## Documentation

- [Introduction](docs/intro.md) and the [docs site](https://docs.elotl.co/nova/intro/)
- [Installation with novactl](docs/installation_novactl.md) and [Upgrading](docs/upgrading.md)
- [Troubleshooting](docs/troubleshooting.md)
- [Release notes](CHANGELOG.md)
