#!/bin/sh
# Gives a CI machine a stand-in NVIDIA GPU for TestRealDockerGPUPlumbing.
# Needs root. Never run it on a machine with a real GPU.
set -eu
[ ! -e /dev/nvidia0 ] && [ ! -e /usr/bin/nvidia-smi ] || { echo "this machine has a real NVIDIA GPU" >&2; exit 1; }
here=$(cd "$(dirname "$0")" && pwd)
fix=$here/../../hardware/testdata/machines/wsl2-ryzen9600x-rtx5060ti
install -d /usr/local/share/hobkeep-fake-gpu /etc/cdi
install -m 0644 "$fix/nvidia-smi-query.out" "$fix/nvidia-smi-version.out" /usr/local/share/hobkeep-fake-gpu/
cat >/usr/local/bin/nvidia-smi <<'SH'
#!/bin/sh
case "$*" in
*--query-gpu=*) cat /usr/local/share/hobkeep-fake-gpu/nvidia-smi-query.out ;;
*) cat /usr/local/share/hobkeep-fake-gpu/nvidia-smi-version.out ;;
esac
SH
chmod 0755 /usr/local/bin/nvidia-smi
cat >/etc/cdi/nvidia.yaml <<'YAML'
cdiVersion: 0.6.0
kind: nvidia.com/gpu
devices:
  - name: all
    containerEdits:
      deviceNodes:
        - path: /dev/nvidia0
          hostPath: /dev/null
YAML
