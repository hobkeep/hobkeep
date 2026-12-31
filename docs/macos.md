# macOS

How hobkeep runs on a Mac with Apple Silicon, and why it differs from Linux.
It is experimental: tested in CI and on one M4 Mac.

## Layout

Docker on a Mac has no GPU, so the models run outside it.

| Part | Where |
|---|---|
| Open WebUI, hobkeep-edge, hobkeep-dns, dashboards | Docker Desktop |
| llama-swap and llama-server, on Metal | Natively, in a macOS sandbox |
| hobkeep engine and the link to the edge | Natively, as your user |

Chat and API requests still all pass through hobkeep-edge, so keys, game mode,
limits and metrics work as they do on Linux.

## Keeping containers offline

On Linux, hobkeep-edge's network is kept offline with
`enable_ip_masquerade=false`. Docker Desktop ignores that. Tested on an M4
with Docker 28.1.1:

| Network | Internet | Programs on the Mac |
|---|---|---|
| `internal` (hobkeep_core) | blocked | blocked |
| no masquerade (hobkeep_ingress) | **open** | **open, even those bound to 127.0.0.1** |
| no masquerade, default route removed | blocked | blocked |

So on a Mac:

1. After the edge starts, a one-shot helper in the edge's network namespace
   removes its default route. The helper has `NET_ADMIN`; the edge has no
   capabilities and cannot put the route back (tested). The published port on
   127.0.0.1 keeps working (tested).
2. A container restart brings the route back (tested). The edge therefore
   refuses every request while it has a default route, and the engine runs the
   helper again.
3. `hobkeep doctor` probes the edge's own namespace, not only its settings.

## Reaching the models

If the edge could connect to the Mac, it could connect to everything that
listens on the Mac. So the connection goes the other way: a native hobkeep
process opens connections to the edge's published port, proves itself with a
token, and the edge sends model requests back through them. No container needs
a way out, and Open WebUI notices no difference.

## The native runtime

Outside a container the runtime would have your account's rights, so:

- **Sandbox:** it runs under `sandbox-exec` with a deny-by-default profile
  (`internal/native/sandbox.go`). It may read its own programs, the models and
  its config, use the GPU and Metal's shader caches, write its own temporary
  folder, listen and connect on 127.0.0.1, and stop its own processes. No other
  connections, no name lookups (DNS can carry data out), no other files: not
  even the rest of your temporary and cache folders, which hold other apps'
  files. Apple calls `sandbox-exec` deprecated, but macOS still ships it.
- **Self-test:** before every start, hobkeep runs its own binary inside the
  same profile and checks that the internet, name lookups and a secret file are
  blocked and that 127.0.0.1 is not. If anything is off it refuses to start.
  The self-test found the one hole an early profile had: it opened all of
  `/private/var/folders`.
- **Key:** it accepts only requests with the generated upstream key, because
  any program on the Mac can reach a port on 127.0.0.1.
- **Pinned files:** the same llama-swap (v275) and llama.cpp (b12464) versions
  as on Linux, from their GitHub releases, checked against SHA-256 hashes
  (`internal/native/pins.go`) and downloaded through the logged downloader.
  Neither has a developer signature, only an ad-hoc one, so the hash is the
  only link to the release. Archives are unpacked through `os.Root`: no entry
  can land outside the folder, and links out, hard links and devices are
  refused.

There is no separate service user, unlike on Linux. A compromised engine would
have your account's rights.

## Differences you will notice

- **Port:** AirPlay Receiver uses 7000 on macOS, so another default is needed.
- **Memory:** the GPU shares memory with everything else, and Docker Desktop
  reserves a share (8 GB on the 16 GB test Mac). The recommender has to count
  both.
- **Game mode** stops the native runtime instead of a container.

## Testing

GitHub's hosted Macs cannot run Docker Desktop. CI can test the sandbox, the
native runtime on the CPU and the link; the whole stack has to be tested on a
real Mac before each release.

## Order of work

1. The link, with tests on Linux, where it changes nothing else.
2. The native runtime: download, sandbox, start, stop.
3. The edge's route guard and `hobkeep up` on macOS.
4. Doctor, uninstall and the recommender's memory limits.

## Checking and removing it

- `hobkeep status` shows the models as `hobkeep-models`, with the LaunchAgent's state and whether the runtime answers. The dashboard lists it too.
- `hobkeep doctor` probes the internet from inside hobkeep-edge's own network namespace, not from the ingress network, which Docker Desktop leaves open. It also checks that the LaunchAgent is running and that the runtime answers its `/health` within two seconds (a hung runtime still accepts connections; skipped in game mode, when it is stopped on purpose), reruns the sandbox self-test with the runtime's profile, and tries the runtime's port on every non-loopback address of the Mac. The isolate helper is the only container allowed a capability, and only when it is hobkeep's own image running `edge isolate` as `hobkeep-isolate-*` in the edge's namespace with NET_ADMIN alone.
- Docker Desktop runs containers as root inside its Linux VM. `doctor` reports that as a warning, since an escape reaches the VM and the folders it shares from the Mac.
- `hobkeep down` stops the LaunchAgent first, then the containers. `hobkeep up` starts it again.
- `hobkeep uninstall` stops and removes the LaunchAgent before anything else (it is recorded in the manifest as `service io.hobkeep.native`), and removes one the manifest lost track of.

## The Linux build in the containers

hobkeep-edge, hobkeep-dns and the isolate helper run hobkeep itself, built for Linux. A macOS release carries the SHA-256 and size of the Linux binary from the same release, set at build time by `scripts/release/build.sh`, the same way hobkeep.exe pins the binary it puts in the WSL distro. `hobkeep up` downloads that file from the release into `state/linux` in the private hobkeep folder, checks it there, and reuses a copy that still matches. A development build has no pin and needs `--linux-binary FILE`.
