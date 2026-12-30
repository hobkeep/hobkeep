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
> release, Windows is experimental (not yet run on a real PC or GPU), and
> macOS has been run on one Mac only. Do not rely
> on Hobkeep to protect sensitive data yet. Found a hole? See
> [SECURITY.md](SECURITY.md).

What works today, on Linux: `hobkeep up` (the stack on rootless Docker under a
dedicated service user), verified model downloads, hardware detection, the
model recommender, `hobkeep doctor`, the egress log, per-app API keys, game
mode, optional Grafana dashboards, a local web dashboard, and a clean
`hobkeep uninstall`. On a Mac with Apple Silicon the same works, with the
models on the GPU outside Docker (see [docs/macos.md](docs/macos.md)). Follow the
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

## Install

See [docs/releases.md](docs/releases.md): one command on Linux, macOS or
Windows. The binary is checksum-verified and, with cosign installed,
signature-verified before anything is installed.

## Try it (developers, Linux)

```bash
go run ./cmd/hobkeep hardware
go run ./cmd/hobkeep models recommend
go run ./cmd/hobkeep doctor
```

## How it works

```mermaid
flowchart LR
    A["Install<br/>service user,<br/>rootless Docker"] --> B["Detect<br/>hardware"] --> C["Recommend<br/>models that fit"] --> D["Verified download<br/>allowlist + SHA-256"] --> E["hobkeep up"] --> F["status · doctor ·<br/>egress watch"]
```

```mermaid
flowchart LR
    CLI["hobkeep CLI / TUI"] -- "Unix socket,<br/>no TCP port" --> ENG["hobkeep engine<br/>(_hobkeep user)"]
    APP["Browser / local apps"] -- "127.0.0.1:7000 only" --> EDGE
    subgraph DOCKER["rootless Docker"]
        EDGE["hobkeep-edge<br/>auth + policy"] --> UI["Open WebUI"]
        EDGE --> LS["llama-swap<br/>(llama.cpp)"]
        UI --> LS
        DNS["hobkeep-dns"]
    end
    ENG --> DOCKER
    ENG -- "only on request,<br/>allowlisted + logged" --> NET(("Hugging Face,<br/>signed catalog"))
```

The CLI and terminal dashboard are thin clients of the engine's versioned
local API (`/v1/...`), which the web dashboard will also use. The AI
containers sit on an internal Docker network with no route to the internet;
only the engine reaches out, for downloads you ask for and signed catalog
updates, and every connection goes to the egress log.

See [docs/architecture.md](docs/architecture.md) for trust boundaries, every
egress point, the Windows (WSL2) and macOS splits, and what is still planned.

## Platforms

| Platform | State |
|---|---|
| Linux | First-class |
| Windows 11 with WSL2 | **Experimental.** The CLI, the installer, the locked-down WSL distro and the stack inside it are tested in CI; not yet tested on desktop Windows 11 or with a real NVIDIA card |
| macOS on Apple Silicon | **Experimental.** The models run natively on Metal in a sandbox and the rest in Docker Desktop; tested in CI and on an M4 Mac |

## Security

See [SECURITY.md](SECURITY.md) to report a vulnerability.

## Licence

[Apache License 2.0](LICENSE).
