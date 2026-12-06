# Security tooling

CI scanners are pinned here so Dependabot keeps them current, while every
version still needs a reviewed PR.

- `go.mod` is a separate Go module whose `tool` directives pin govulncheck,
  gosec and gitleaks. They are built from source and verified against
  `go.sum` and the Go checksum database. They are kept out of the main module
  so scanner dependencies never end up in the hobkeep binary.
- `trivy/Dockerfile` pins the Trivy image by tag and digest.

Run them locally from the repo root:

```bash
go tool -modfile=tools/go.mod govulncheck ./...
go tool -modfile=tools/go.mod gosec ./...
go tool -modfile=tools/go.mod gitleaks git . --no-banner --redact
```

Dependabot waits 7 days after a release before proposing it, so a hijacked
release has time to be caught upstream before it reaches this repo.
