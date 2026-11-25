# Security policy

## Reporting a vulnerability

Please report security problems **privately** using GitHub's "Report a
vulnerability" feature on this repository's Security tab (private vulnerability
reporting). Do not open a public issue for a security problem, and do not
include real stream keys, tokens or personal data in a report.

This is a personal project: there is no guaranteed response time and no bug
bounty. Reports that include steps to reproduce against a local setup are the
most useful.

## Supported versions

Only the latest release receives fixes.

## What the project does about security

- Secrets are never stored in the repository or the configuration: only
  SHA-256 digests of relay keys and paths to secret files. Twitch stream keys
  are fetched when streaming starts and never stored or logged; Twitch refresh
  tokens are stored encrypted (AES-256-GCM) with a key kept outside the data
  directory.
- Every commit and push passes a fail-closed publication gate (project privacy
  rules plus Gitleaks); CI repeats it.
- Publishing to Twitch is locked server-side: only local test sinks by default;
  private tests and public broadcasts need explicit configuration, and CI and
  tests can never enable them.
- Dependencies: the relay has no third-party Go modules; the Go standard library
  is checked with `govulncheck` weekly; GitHub Actions and base images are
  pinned to exact commits and digests.

See [docs/architecture.md](docs/architecture.md) ("Security model") and
[docs/deployment.md](docs/deployment.md).
