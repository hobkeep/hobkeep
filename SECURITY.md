# Security policy

Hobkeep exists to run AI on your own machine without leaking anything off it.
Security bugs are the most important bugs in this project.

## Reporting a vulnerability

Please **do not** open a public issue, discussion or pull request for a
security problem.

Report it privately through GitHub: open the repository's **Security** tab and
choose **Report a vulnerability**. This creates a private advisory that only the
maintainers can see.

Include what you can of:

- the affected version (`hobkeep version --json`) and platform,
- what an attacker can do and what they need first (local user, LAN, a
  malicious model file, a prompt, a crafted web page, and so on),
- steps or a proof of concept to reproduce it.

We aim to acknowledge reports within 3 working days and to agree a fix and
disclosure date with you within 14 days. We credit reporters in the advisory
unless you ask us not to.

## Supported versions

Hobkeep is pre-1.0. Only the latest release receives security fixes.

## Scope

In scope: the `hobkeep` binary and engine, its installer, generated
configuration, container definitions, the model catalog and download
verification, and this repository's CI and release pipeline.

Particularly interesting:

- anything that makes a hobkeep service reachable from outside `127.0.0.1` or
  the engine's per-user socket, or lets another local user talk to the engine,
- any path for an AI container to reach the internet without an explicit,
  audited allowance,
- bypasses of model checksum or signature verification,
- privilege escalation via containers, the socket, or the installer,
- secrets written to logs, telemetry, or world-readable files.

Out of scope: vulnerabilities in upstream components (llama.cpp, Docker, Open
WebUI, and others) that hobkeep does not make worse; report those upstream.
Model output quality and jailbreaks of a model itself are out of scope unless
they let an agent cross a hobkeep sandbox boundary.

## How we keep the project secure

- Every pull request runs `govulncheck`, `gosec`, `gitleaks` (full history) and
  `trivy fs` on top of tests on Linux, Windows and macOS.
- GitHub Actions are pinned by commit SHA, run with least-privilege
  `permissions`, and never persist checkout credentials.
- Dependabot keeps Go modules and actions current.
- The engine API listens only on a Unix domain socket in a `0700` per-user
  directory (socket mode `0600`); it never binds a TCP port.
- Releases will be signed with cosign and ship an SBOM (planned before v1.0).
