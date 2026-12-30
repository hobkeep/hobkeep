# GPUs

`hobkeep up` runs models on an NVIDIA GPU when the machine has a working
driver and Docker can hand the GPU to a container. On Linux it can also run
them on an AMD GPU through Vulkan; that is **experimental** (see
[AMD GPUs on Linux](#amd-gpus-on-linux-experimental)). It prints which it
chose (`Runs on: ...`), and if there is a GPU it cannot use, why not.

## What you need on Linux

- An x86-64 machine with a GPU and driver that support CUDA 12.8.
- Docker 28.3 or later.
- The [NVIDIA Container Toolkit](https://docs.nvidia.com/datacenter/cloud-native/container-toolkit/latest/install-guide.html),
  which writes the CDI description of the GPU that Docker reads. Version
  1.18 and later write it at install and at every boot. With an older one:

  ```bash
  sudo nvidia-ctk cdi generate --output=/etc/cdi/nvidia.yaml
  ```

To check, as the user that runs Docker:

```bash
docker info --format '{{json .DiscoveredDevices}}'
```

The list must contain `nvidia.com/gpu=all`. Then run `hobkeep up` again.
The first start on a GPU downloads the CUDA runtime image (about 2.8 GB).

## On Windows

Install the normal NVIDIA driver on Windows and nothing else. WSL passes
the GPU into the [hobkeep distro](wsl.md) as `/dev/dxg` with the driver's
libraries, and the distro has NVIDIA's container toolkit, which describes
them to Docker at every boot. Never install a driver inside the distro.

After a driver update on Windows, run `hobkeep down` and `hobkeep up`.

To try it on a PC with a card, in PowerShell:

```powershell
nvidia-smi                         # the driver works on Windows
.\hobkeep.exe wsl install          # skip if it is installed
.\hobkeep.exe up                   # "Runs on: NVIDIA ..."
.\hobkeep.exe models choose        # pick a model, then run up again
.\hobkeep.exe up
.\hobkeep.exe doctor
nvidia-smi                         # while it answers: memory in use goes up
```

If `up` says `Runs on: the CPU`, these show where it stops:

```powershell
wsl -d hobkeep -u root -- /usr/lib/wsl/lib/nvidia-smi
wsl -d hobkeep -u root -- systemctl status nvidia-cdi-refresh --no-pager
wsl -d hobkeep -u root -- cat /run/cdi/nvidia.yaml
wsl -d hobkeep -u root -- journalctl -u hobkeep-engine --no-pager -n 50
```

## How the GPU is attached

The device goes in through CDI, not through the older `--gpus` runtime
hook. CDI works with rootless Docker and adds only the GPU's device nodes
and driver libraries. The runtime container keeps the whole baseline: no
capabilities, read-only root, no new privileges, no internet. No other
container gets a device, and `hobkeep doctor` fails if one does.

A GPU does widen the attack surface: the container can talk to the NVIDIA
kernel driver. Keep the driver up to date.

## How models are placed

For a model installed from the catalog, `hobkeep up` uses the
[recommender's](recommender.md) sizing for this machine: the best placement
it can get, then the longest default context that keeps it, and the GPU
layers and KV-cache type that go with them. It sizes against the whole card
less 1 GiB for the desktop, not against what is free at that moment, because
the memory in use may be a model hobkeep itself has loaded.

A file you put in the models folder yourself has no measured sizes, so it
keeps a 4096-token context and llama.cpp decides how many layers fit.

## Tested so far

CI runs the whole stack with the CUDA image and a stand-in device, which
covers detection, the image, the CDI device and the container baseline. A
second run passes the device in the way WSL does, with NVIDIA's real
toolkit, through the service install the distro uses. The driver is a
stand-in in both. It has **not yet been run on a real NVIDIA card**, on
Linux or on Windows.

AMD GPUs on Linux are tested the same way, through the service install
and rootless Docker, with a stand-in render node (below). Intel GPUs are detected, but models run on the CPU there for now.

## AMD GPUs on Linux (experimental)

**Not yet run on a real AMD card.** It works in CI with a stand-in device,
which proves everything around the GPU but not that Vulkan computes on it.
If you try it on a card, a `hobkeep doctor --report` helps.

What it needs:

- The `amdgpu` kernel driver (any current distro kernel has it) and a render
  node for the card, `/dev/dri/renderD128` or similar. No ROCm, nothing
  else from AMD.
- An x86-64 machine: the Vulkan runtime image is amd64 only.
- `sudo hobkeep system install`, on a machine with the `acl` package.

How the card is attached:

- The runtime runs llama.cpp's Vulkan build (the same llama-swap and
  llama.cpp versions as the CPU and CUDA images, pinned by digest) with
  the card's **render node** and nothing else from `/dev`, read and write
  only (no `mknod`). Render nodes are DRM's unprivileged compute
  interface; display nodes (`card*`) are never attached.
- Under rootless Docker the runtime runs as the `_hobkeep` service user,
  and a supplementary group such as `render` does not survive into the
  container. So `system install` writes a udev rule,
  `/etc/udev/rules.d/70-hobkeep-gpu.rules`, that adds an ACL entry for that
  one user to AMD render nodes whenever they appear. `system uninstall`
  removes the rule and the entries.
- Before using the card, `hobkeep up` checks that the runtime's user can
  open its render node, in a throwaway container with the same baseline
  and no network. If not, it says so and uses the CPU.
- No other container gets a device, and `hobkeep doctor` fails if one
  does, or if the runtime has any device other than a render node.

An NVIDIA GPU is used in preference to an AMD one. The ACL entry only
works under rootless Docker, which passes the host's node into the
container. Rootful Docker (development only) makes a copy of the node
inside, with its owner and mode but without ACLs. `up` checks either way.

The same caveat applies as for NVIDIA: the container can talk to the
`amdgpu` kernel driver and Mesa's Vulkan driver, so keep the kernel and
Mesa up to date.
