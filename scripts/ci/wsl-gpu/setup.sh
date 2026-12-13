#!/bin/sh
# Makes a CI machine look like a WSL distro with an NVIDIA GPU: the device,
# the driver folders WSL mounts, and NVIDIA's real container toolkit, at the
# version the hobkeep distro has. The driver itself is a stand-in, so this
# shows how the GPU is passed on, not that CUDA computes. Needs root. Never
# run it on a machine with a real GPU.
set -eu
[ ! -e /dev/nvidia0 ] && [ ! -e /dev/dxg ] && [ ! -e /usr/bin/nvidia-smi ] || { echo "this machine has a real GPU or is WSL" >&2; exit 1; }
here=$(cd "$(dirname "$0")" && pwd)
src=$here/../../..
fix=$src/internal/hardware/testdata/machines/wsl2-ryzen9600x-rtx5060ti
version=$(sed -n 's/^nvidia_version=//p' "$src/distro/wsl/mkrootfs.sh")

# What WSL mounts. The libraries only need their names.
store=/usr/lib/wsl/drivers/nv_dispi.inf_amd64_0000000000000000
install -d "$store" /usr/lib/wsl/lib
gcc -shared -fPIC -o /usr/lib/wsl/lib/libdxcore.so "$here/libdxcore.c"
# The real libcuda.so.1.1 calls itself libcuda.so.1.
for l in libcuda.so.1.1:libcuda.so.1 libcuda_loader.so:libcuda_loader.so libnvidia-ptxjitcompiler.so.1:libnvidia-ptxjitcompiler.so.1 \
	libnvidia-ml.so.1:libnvidia-ml.so.1 libnvidia-ml_loader.so:libnvidia-ml_loader.so; do
	echo 'int hobkeep_stand_in;' | gcc -shared -fPIC -Wl,-soname,"${l#*:}" -xc - -o "$store/${l%:*}"
done
: >"$store/nvcubins.bin"
install -m 0644 "$fix/nvidia-smi-query.out" "$fix/nvidia-smi-version.out" "$store/"
cat >"$store/nvidia-smi" <<SH
#!/bin/sh
case "\$*" in
*utilization.gpu*) echo "0, 42, 9000, 16380, 61, 140.50" ;;
*--query-gpu=*) cat $store/nvidia-smi-query.out ;;
*) cat $store/nvidia-smi-version.out ;;
esac
SH
chmod 0755 "$store/nvidia-smi"
cp "$store/nvidia-smi" /usr/lib/wsl/lib/nvidia-smi
echo /usr/lib/wsl/lib >/etc/ld.so.conf.d/ld.wsl.conf
ldconfig
mknod -m 0666 /dev/dxg c 1 3 # /dev/null

gpg --dearmor <"$src/distro/wsl/nvidia.asc" >/usr/share/keyrings/hobkeep-nvidia.gpg
echo "deb [signed-by=/usr/share/keyrings/hobkeep-nvidia.gpg] https://nvidia.github.io/libnvidia-container/stable/deb/amd64 /" \
	>/etc/apt/sources.list.d/hobkeep-nvidia.list
apt-get update -q
apt-get install -y -q "nvidia-container-toolkit-base=$version"
# The package may have run its service: undo that, so the test sees the
# service run only after Docker, the order hobkeep must cope with.
systemctl stop nvidia-cdi-refresh.path nvidia-cdi-refresh.service
rm -rf /run/cdi
