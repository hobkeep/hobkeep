# NVIDIA GPUs

`hobkeep up` runs models on an NVIDIA GPU when the machine has a working
driver and Docker can hand the GPU to a container. It prints which it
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

AMD and Intel GPUs are detected, but models run on the CPU there for now.
