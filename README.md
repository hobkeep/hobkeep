# Hobkeep

A security-first, one-command local AI stack for everyday PCs.

Hobkeep sets up a private AI stack on the computer you already use for work and
gaming: it picks models that fit your hardware, keeps everything on your
machine unless you explicitly allow otherwise, shows you exactly what is
running, and gets out of the way when you start a game.

> [!WARNING]
> **Pre-alpha. Not ready for use, and its security claims are not yet proven.**
> The design aims for the properties below, and CI tests several of them on
> every change (no container egress, loopback-only ports, the container
> baseline, verified downloads). But there has been no independent review, no
> release, and Windows and macOS are not yet supported end to end. Do not rely
> on Hobkeep to protect sensitive data yet. Found a hole? See
> [SECURITY.md](SECURITY.md).

What works today, on Linux: `hobkeep up` (the stack on rootless Docker under a
dedicated service user), verified model downloads, hardware detection, the
model recommender, `hobkeep doctor`, the egress log, per-app API keys, and a
clean `hobkeep uninstall`. Follow the
[v0.1 milestone](https://github.com/hobkeep/hobkeep/milestones) for progress.

## Principles

1. **Secure by default.** Services bind to `127.0.0.1`; AI containers have no
   internet egress; telemetry is off everywhere; model downloads are
   allowlisted and checksum-verified.
2. **Daily-driver aware.** Game mode frees your GPU when a game starts and
   resumes when it ends. Requests queue, then fail; they are never silently
   sent to the cloud.
3. **Full visibility.** Metrics, logs, traces and what agents are doing.
4. **Hardware-aware.** Detects your GPU, CPU, RAM and disks, and recommends
   models that will actually run well.

## Try it (developers, Linux)

```bash
go run ./cmd/hobkeep hardware
go run ./cmd/hobkeep models recommend
go run ./cmd/hobkeep doctor
```

## Architecture (so far)

```
hobkeep (CLI / TUI) ──HTTP over Unix socket──▶ hobkeep engine
                       0700 dir, 0600 socket,
                       no TCP port
```

The CLI and terminal dashboard are thin clients. All state lives in the engine,
reached only through a versioned local API (`/v1/...`), which the web
dashboard will also use later.

## Platforms

Linux (first-class), Windows 11 with WSL2, and macOS on Apple Silicon.

## Security

See [SECURITY.md](SECURITY.md) to report a vulnerability.

## Licence

[Apache License 2.0](LICENSE).
