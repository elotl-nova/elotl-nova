# Security Policy

## Reporting a vulnerability

Please **do not** report security vulnerabilities through public GitHub issues, pull requests or Slack.

Instead, email **security@elotl.co** with:

- a description of the issue and its impact,
- the affected component (nova-scheduler, nova-agent, novactl, Helm charts, webhooks) and version,
- steps to reproduce or a proof of concept, if available.

The Nova maintainers will acknowledge your report within 3 business days and aim to share an initial
assessment within 10 business days. We will keep you informed while we work on a fix, and we will credit
you in the release notes unless you prefer to remain anonymous.

## Supported versions

Security fixes are made on `main` and released in the next Nova release. Only the latest release
receives security fixes; please upgrade to the latest release before reporting.

## Disclosure

We follow coordinated disclosure: please give us a reasonable amount of time to release a fix before
disclosing the issue publicly. Once a fix is released, we will publish a security advisory on GitHub.
