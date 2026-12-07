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
go tool -modfile=tools/go.mod govulncheck ./...
go tool -modfile=tools/go.mod gosec ./...
```

## Pull requests

- Keep each PR to one change, with tests. Hardware detection changes need
  fixtures captured from real command output.
- New network listeners, egress paths, privileges, or dependencies need a line
  in the PR description explaining why, and what the security impact is.
- Do not silence a `gosec` finding without a `// #nosec G<rule> -- reason`
  comment that says why it is safe.
- Pin any new GitHub Action by full commit SHA with the version in a comment.
- Commits should be signed (`git commit -S`).

## Licence

By contributing you agree that your contributions are licensed under the
Apache License 2.0, the licence of this project.

## Maintainers: repository settings

Apply these as soon as the repository is public.

1. **Rulesets.** `.github/rulesets/` holds the intended rules: `main.json`
   (pull requests only, squash merges, linear history, signed commits, no
   force-push or deletion, required checks, no new high CodeQL alerts) and
   `release-tags.json` (only admins create, move or delete `v*` tags). The
   required checks are only those that run on every pull request (Windows,
   macOS, the stack test and the service-user test run on `main`, weekly, and
   on PRs labelled `full-ci`):

   ```bash
   gh api -X POST repos/hobkeep/hobkeep/rulesets --input .github/rulesets/main.json
   gh api -X POST repos/hobkeep/hobkeep/rulesets --input .github/rulesets/release-tags.json
   ```

   CI skips pull requests that touch only docs, so their required checks never
   report. Repository admins may bypass the rules through a pull request and
   merge those.
2. **Private vulnerability reporting**, which SECURITY.md relies on:

   ```bash
   gh api -X PUT repos/hobkeep/hobkeep/private-vulnerability-reporting
   ```
3. **Actions on fork pull requests** need approval from a maintainer:

   ```bash
   gh api -X PUT repos/hobkeep/hobkeep/actions/permissions/fork-pr-contributor-approval -f approval_policy=all_external_contributors
   ```

   Actions may only use the pinned actions the workflows already use
   (`sha_pinning_required`, and an allowlist), and the default workflow token
   is read-only and cannot approve pull requests.
   Workflows start from `permissions: {}` and never use
   `pull_request_target`.
4. **CodeQL.** The `analyze` jobs in `codeql.yml` skip on a private repo
   without GitHub Advanced Security and start running once it is public. Leave
   the default CodeQL setup off, since the workflow already runs it.
5. **Dependabot alerts and secret scanning with push protection:**

   ```bash
   gh api -X PUT repos/hobkeep/hobkeep/vulnerability-alerts
   gh api -X PATCH repos/hobkeep/hobkeep -F 'security_and_analysis[secret_scanning][status]=enabled' -F 'security_and_analysis[secret_scanning_push_protection][status]=enabled'
   ```
