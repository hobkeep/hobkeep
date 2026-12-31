# Architecture

How Hobkeep is put together, where the trust boundaries are, and every place
data can leave the machine. Diagrams show what is in `main` today. Parts that
are decided but not built yet are marked **planned**, with the release they
belong to, and drawn with dashed lines.

## How it works: from install to a running lab

```mermaid
flowchart TD
    I["<b>Install</b><br/>sudo hobkeep system install<br/>service user _hobkeep, rootless Docker,<br/>sandboxed engine service"]
    H["<b>Detect hardware</b><br/>hobkeep hardware<br/>GPU, VRAM, driver, CPU flags, RAM, disks"]
    R["<b>Recommend models</b><br/>hobkeep models recommend<br/>weights + KV cache + overhead → GPU / GPU+RAM / CPU / won't run"]
    S["<b>Check storage</b><br/>hobkeep storage estimate<br/>size, free space after, 80% warning, models drive"]
    P["<b>Verified download</b><br/>hobkeep models pull ID<br/>licence → allowlisted host → SHA-256 →<br/>GGUF + chat-template check → atomic rename"]
    U["<b>Start the lab</b><br/>hobkeep up<br/>digest-pinned images, internal network,<br/>loopback-only port"]
    O["<b>Operate</b><br/>hobkeep status · hobkeep doctor ·<br/>hobkeep egress watch · hobkeep keys"]
    C[("Model catalog<br/>embedded, or newer signed TUF bundle")]
    X["Rejected file<br/>deleted, never in the models folder"]

    I --> H --> R --> S --> P --> U --> O
    C -.-> R
    C -.-> P
    P -- "hash, structure or template mismatch" --> X
```

Under the system service, the CLI is a thin client: the engine does the work
and the CLI shows the result. Each step can be run on its own, and nothing is
downloaded unless the person asks for it by name.

**Planned:** a one-command, verify-then-run installer (v0.1, not `curl | sh`),
Auto mode with a quick benchmark (v0.1), and the web dashboard (v0.2) as a
second client of the same API.

## Infrastructure and trust boundaries (Linux, today)

```mermaid
flowchart LR
    subgraph USER["Trust zone: your login account"]
        CLI["hobkeep CLI / TUI"]
        BR["Browser, editor,<br/>other local apps"]
    end

    subgraph SVC["Trust zone: service user _hobkeep (no access to your home)"]
        ENG["hobkeep engine<br/>systemd sandbox, no capabilities"]
        DKR["rootless Docker<br/>(_hobkeep only)"]
        MOD[("models folder")]
        LOG[("egress log")]

        subgraph ING["hobkeep_ingress: no NAT, binds 127.0.0.1 only"]
            EDGE["hobkeep-edge<br/>Host allowlist, Origin checks,<br/>per-app keys, rate limits"]
        end

        subgraph CORE["hobkeep_core: internal network, no route out"]
            UI["Open WebUI"]
            LS["llama-swap<br/>(llama.cpp)"]
            DNS["hobkeep-dns<br/>resolves stack names only"]
            GW["Go gateway<br/>planned v0.4"]
        end
    end

    CLI -- "HTTP over Unix socket<br/>/run/hobkeep, 0660, peer-cred check" --> ENG
    BR -- "127.0.0.1:7000<br/>chat. / api. / admin.hobkeep.localhost" --> EDGE
    ENG -- "socket" --> DKR
    DKR -. runs .-> ING
    DKR -. runs .-> CORE
    EDGE --> UI
    EDGE -- "api: per-app key in,<br/>master key out" --> LS
    EDGE -. "planned v0.4" .-> GW -.-> LS
    UI --> LS
    MOD -- "read-only mount" --> LS
    DNS -- "refused lookups" --> LOG
    ENG --> MOD
    ENG --> LOG

    classDef planned stroke-dasharray: 5 5,color:#888
    class GW planned
```

What each boundary does:

| Boundary | Control | Checked by |
|---|---|---|
| Your account → engine | Unix socket only, no TCP port. `0750` directory, `0660` socket, `SO_PEERCRED`: only `_hobkeep`, root and the `hobkeep` group | engine at start-up, [service-user CI job](service-user.md#tested-in-ci) |
| Engine → your files | Runs as `_hobkeep` under a systemd sandbox (`ProtectHome=tmpfs`, empty capability set, syscall filter) | CI plants a `0600` file in the login user's home and checks it stays unreadable |
| Local apps → services | One published port, `127.0.0.1:7000`, on hobkeep-edge. Host allowlist (DNS-rebinding defence), Origin and `Sec-Fetch-Site` checks, per-app scoped keys, client credentials stripped | [edge.md](edge.md), fuzz tests, `hobkeep doctor` (ports) |
| Containers → internet | `hobkeep_core` is `internal: true`; hobkeep-dns answers only stack names and logs every other lookup | `hobkeep doctor` live egress probe, CI egress test |
| Container → host | Non-root where the image allows, all capabilities dropped, `no-new-privileges`, read-only root, no Docker socket, images pinned by digest, rootless Docker | `hobkeep doctor` (containers) |
| Models → runtime | Only files that passed hash, GGUF and chat-template checks reach the folder, mounted read-only | [downloads.md](downloads.md) |

## Egress: everything that can leave the machine

No container can reach the internet. Outbound traffic comes only from the
engine (or the CLI, without the system service) and from the Docker daemon,
and only to these destinations:

```mermaid
flowchart LR
    subgraph HOST["Your machine"]
        ENG["hobkeep engine"]
        DKR["rootless Docker daemon"]
        C["Containers<br/>(hobkeep_core)"]
        LOG[("egress log")]
    end
    HF["huggingface.co, *.hf.co<br/>model files"]
    TUF["hobkeep.github.io/data<br/>signed catalog (TUF)"]
    GHCR["ghcr.io<br/>container images"]
    NET(("anything else"))

    ENG -- "only on hobkeep models pull<br/>HTTPS :443, allowlist checked on every redirect,<br/>pinned commit + SHA-256" --> HF
    ENG -- "hobkeep update check, and daily<br/>single host, signed metadata" --> TUF
    DKR -- "hobkeep up, images missing locally<br/>pulled by digest" --> GHCR
    ENG --> LOG
    C -. "no route: internal network" .-x NET
```

| Egress point | When | Allowlist | Logged |
|---|---|---|---|
| Model download | Only when you run `hobkeep models pull ID` | Hosts named by the catalog for that file, every redirect re-checked | Yes, source `downloader` |
| Catalog update | `hobkeep update check` and once a day | `hobkeep.github.io` only | Yes, source `updater` |
| Image pull | `hobkeep up`, only for images not already present | Exact digests in `internal/stack/lock.json` | Not yet: done by Docker, not the engine |
| Telemetry | Never | Off in every component | n/a |

**Planned:** cloud fallback through the privacy guard (v0.4: PII redaction,
"sensitive stays local" rules, confirm-before-send, audited), and remote access
over Tailscale (v0.4: services only, no shell). Neither exists today, and
neither will be on by default.

## Platform splits

```mermaid
flowchart TB
    subgraph LIN["Linux (works today)"]
        L1["hobkeep engine as _hobkeep"] --> L2["rootless Docker:<br/>edge, dns, llama-swap, Open WebUI"]
    end

    subgraph WIN["Windows 11 (in progress, v0.1)"]
        W0["hobkeep.exe<br/>Windows hardware inventory"]
        subgraph WSL["WSL distro 'hobkeep': no /mnt/c, no interop"]
            W1["hobkeep engine"] --> W2["Docker Engine (not Docker Desktop):<br/>edge, dns, llama-swap, Open WebUI"]
        end
        W3["AMD GPUs: llama-server natively<br/>Vulkan, standard user, loopback only"]
        FW["Hyper-V firewall:<br/>inbound to the WSL VM blocked"]
        W0 --> W1
        FW --- WSL
    end

    subgraph MAC["macOS, Apple Silicon (works today)"]
        M1["llama-swap natively on Metal, in a sandbox<br/>(Docker on Mac has no GPU)"]
        M2["Docker Desktop: edge, dns, Open WebUI"]
        M2 --> M1
    end

    classDef planned stroke-dasharray: 5 5,color:#888
    class W3 planned
```

- **Windows:** the WSL lockdown (`wsl.conf`, fstab-only drive mounts, the
  Hyper-V inbound block) is in `main`; see [wsl.md](wsl.md). Creating and
  signing the minimal Debian distro, and the native AMD path, are still to
  come.
- **macOS:** models run natively, outside Docker, so they can use the GPU,
  inside a macOS sandbox and reached only through hobkeep-edge; see
  [macos.md](macos.md). `hobkeep up` handles the split.
- **GPU in containers:** on Linux and Windows with an NVIDIA GPU the stack runs
  llama-swap's CUDA image with the GPU attached through CDI, to that
  container only; see [gpu.md](gpu.md). Not yet run on a real card. On
  Linux an AMD GPU or a discrete Intel Arc card runs llama-swap's Vulkan
  image with only the card's render node attached (experimental, not yet
  run on a real card either). Integrated Intel graphics run models on the
  CPU, which is about as fast.

## Planned components

| Component | Release |
|---|---|
| Loki and Langfuse, beside the optional Grafana and Prometheus that exist today ([dashboards.md](dashboards.md)) | v0.2 |
| Our own Go gateway between edge and llama-swap; sandboxed agents, MCP tools, local RAG | v0.3 to v0.4 |
| Privacy guard, optional cloud fallback, Tailscale remote access, encrypted backup | v0.4 |
| Safe updater with rollback, full security score, tray app | v0.5 |
