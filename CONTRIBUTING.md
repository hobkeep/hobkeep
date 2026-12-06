# Contributing to Hobkeep

Thanks for helping. Hobkeep is security-first, so a few rules are stricter than
in most projects.

## Before you start

- For anything bigger than a small fix, open an issue first so we can agree the
  approach.
- Security problems go through [SECURITY.md](SECURITY.md), never a public issue.

## Development setup

You need Go (the version in `go.mod`) and git.

```bash
git clone git@github.com:hobkeep/hobkeep.git
cd hobkeep
go test ./...
go run ./cmd/hobkeep version
```

Run the engine and CLI against a throwaway socket:

```bash
go run ./cmd/hobkeep --socket /tmp/hk/engine.sock engine &
go run ./cmd/hobkeep --socket /tmp/hk/engine.sock version
```

Before pushing, run what CI runs:

```bash
gofmt -l .
go vet ./...
go test -race ./...
go run golang.org/x/vuln/cmd/govulncheck@latest ./...
go run github.com/securego/gosec/v2/cmd/gosec@latest ./...
```

## Pull requests

- Keep each PR to one change, with tests. Hardware detection changes need
  fixtures captured from real command output.
- New network listeners, egress paths, privileges, or dependencies need a line
  in the PR description explaining why, and what the security impact is.
- Do not silence a `gosec` finding without a `//nolint:gosec // reason` comment
  that says why it is safe.
- Pin any new GitHub Action by full commit SHA with the version in a comment.
- Commits should be signed (`git commit -S`).

## Licence

By contributing you agree that your contributions are licensed under the
Apache License 2.0, the licence of this project.
