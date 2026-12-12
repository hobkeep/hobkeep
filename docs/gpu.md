# NVIDIA GPUs on Linux

`hobkeep up` runs models on an NVIDIA GPU when the machine has a working
driver and Docker can hand the GPU to a container. It prints which it
chose (`Runs on: ...`), and if there is a GPU it cannot use, why not.

## What you need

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
covers detection, the image, the CDI device and the container baseline. It
has **not yet been run on a real NVIDIA card**.

AMD and Intel GPUs are detected, but models run on the CPU there for now.
