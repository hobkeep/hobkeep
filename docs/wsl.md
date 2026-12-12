# Windows: the hobkeep WSL distro and the WSL VM

On Windows the stack runs in a dedicated WSL distro, `hobkeep`. The distro
must not be a bridge into Windows. This page covers the image the distro
is made from and the lockdown pieces.

## The image

hobkeep does not use a Microsoft Store distro or install packages at
install time. It imports its own minimal Debian 13 (trixie) rootfs, built
by [`distro/wsl/build.sh`](../distro/wsl/build.sh):

- **Pinned inputs.** The builder image by digest, every Debian package
  from one snapshot.debian.org timestamp, Docker's packages
  (`docker-ce`, `docker-ce-rootless-extras`, `containerd.io`) by exact
  version from Docker's repo and, on x86, `nvidia-container-toolkit-base`
  from NVIDIA's, each checked against the vendored key and its
  fingerprint, and the clock by `SOURCE_DATE_EPOCH`.
- **Reproducible.** Two builds of the same commit give the same bytes.
  CI builds it twice and compares, so anyone can rebuild it and check.
- **Pinned in the binary.** The tarball's SHA-256 and size are in
  `internal/wsl/rootfs.json`, compiled into hobkeep.exe. hobkeep imports
  only a tarball that matches the pin (`wsl --import hobkeep … --version
  2`), so the signed binary is what vouches for the image, wherever the
  tarball was downloaded from.
- **Signed.** On a release tag, CI rebuilds the image, checks it against
  the pin, signs it with cosign (keyless, GitHub OIDC) and attaches the
  tarball, its `.sha256` and its Sigstore bundle to the release. To check
  one by hand:

  ```
  cosign verify-blob hobkeep-wsl-rootfs-amd64.tar.gz \
    --bundle hobkeep-wsl-rootfs-amd64.tar.gz.sigstore.json \
    --certificate-identity-regexp '^https://github.com/hobkeep/hobkeep/\.github/workflows/rootfs\.yml@refs/tags/v' \
    --certificate-oidc-issuer https://token.actions.githubusercontent.com
  ```

- **No apt.** The image ships with no package sources, lists or caches,
  so nothing in the distro can fetch packages. Updates come as a whole new
  signed image (a newer snapshot), never as patches in place.
- **Small.** `minbase` plus systemd, D-Bus, `uidmap`, `iptables`,
  `slirp4netns`, `procps`, `ca-certificates`, Docker's rootless packages
  and its Compose plugin; no
  docs, man pages or locales. Rootful `docker.service`,
  `docker.socket` and `containerd.service` are masked: the stack runs
  in rootless Docker as the `_hobkeep` service user
  ([service-user.md](service-user.md)).
- `/etc/wsl.conf` is baked in (below), and `/etc/machine-id` is empty,
  so each install gets its own on first boot.

### Installing it

`hobkeep wsl install` (Windows):

1. Downloads `hobkeep-wsl-rootfs-<arch>.tar.gz` from the GitHub release
   matching this hobkeep's version into the private `wsl` folder inside the
   hobkeep directory. Only github.com and its asset host are allowed, and
   the connection is written to the egress log. A development build has no
   release, so it asks for `--image FILE`, which copies a local file into
   the same folder instead. Either way the image sits where it cannot be
   swapped between the check and the import.
2. Checks its size and SHA-256 against the pin in this binary and refuses
   anything else.
3. Runs `%SystemRoot%\System32\wsl.exe --import hobkeep <hobkeep>\wsl\disk
   <image> --version 2` (by absolute path, with an argument list, not a
   shell), then deletes the copy.
4. Blocks inbound connections to the WSL VM (see below). Without
   administrator rights it warns and says how to do it later.

5. Puts `hobkeep-linux-<arch>` of the same release in the distro and runs
   `hobkeep system install` there ([service-user.md](service-user.md)). The
   binary's SHA-256 is compiled into hobkeep.exe and is checked again inside
   the distro. A development build needs `--linux-binary FILE`.

Running it again updates the service when hobkeep.exe is newer.

Each step goes in the install manifest before it runs. `hobkeep
uninstall` (on Windows) runs `wsl --unregister hobkeep`, which deletes the
distro's disk, and puts the firewall back. It only ever unregisters the
distro named `hobkeep`, and only when the manifest recorded it. A `hobkeep`
distro the manifest doesn't know about is reported, not removed, because
it may be someone else's.

The release's cosign signature on the image is a second, public check.
The install itself does not need it, because the hash compiled into the
signed hobkeep binary already pins the exact bytes.

`wsl-e2e.yml` runs all of this on a real WSL2, on GitHub's Windows Server
runner: it builds the image, installs it, checks the lockdown from inside
(including trying to start a Windows program copied into the distro), runs
the stack and asks it something from Windows, and uninstalls. It does not cover desktop Windows 11 or a GPU.

## Using the stack from Windows

`hobkeep up`, `down`, `status`, `keys`, `models`, `egress watch` and
`storage` run inside the distro: hobkeep.exe checks the flags, then starts
`wsl.exe --exec /usr/local/lib/hobkeep/hobkeep` with the same arguments and
no shell. They run as `hobkeep-cli`, an account with no password, shell or
home that may only talk to the engine's socket.

- The stack is on `http://chat.hobkeep.localhost:7000` in a Windows browser.
  WSL passes the distro's loopback port to Windows' loopback; the inbound
  block does not affect it, and nothing listens on the LAN.
- WSL stops a distro soon after its last Windows-side process ends, even
  with services running. `hobkeep up` therefore leaves one hidden
  `wsl.exe` running (`sleep infinity` in the distro). Your `.wslconfig` is
  not changed.
- Now and then WSL brings a distro up with systemd stuck (seen once in
  CI). If the engine is not there after 90 seconds, `hobkeep up` restarts
  the distro once and says so.
- `hobkeep down` stops the stack and then the distro, which gives its
  memory back to Windows.
- The distro's disk is a file on your Windows drive that grows as needed, so
  `storage` shows a virtual 1 TB for it. `hobkeep models pull` and
  `hobkeep models choose` go by the real space on the Windows drive.
- The stack does not start with Windows; run `hobkeep up` after a restart.
- `hobkeep doctor` checks the Windows side and then runs doctor inside the
  distro.

An NVIDIA GPU is passed in by WSL and used when there is one; see
[gpu.md](gpu.md#on-windows). This has not yet been run on a real card.

To take Debian security updates, bump the snapshot in
`distro/wsl/mkrootfs.sh`; the rootfs CI job prints the new hash and size
to put in the pin.

## wsl.conf

`hobkeep wsl conf` prints the distro's `/etc/wsl.conf`:

| Setting | Why |
|---|---|
| `[boot] systemd=true` | the engine and rootless Docker run as services |
| `[automount] enabled=false` | no `/mnt/c`: Windows drives are invisible to Linux |
| `[automount] mountFsTab=true` | only the fstab entries hobkeep writes are mounted |
| `[interop] enabled=false` | Linux cannot start `cmd.exe` or `powershell.exe` |
| `[interop] appendWindowsPath=false` | no Windows PATH inside the distro |

Windows can still drive the distro (`wsl -d hobkeep`). With interop off,
hardware detection inside the distro cannot call `powershell.exe`, so
hobkeep.exe will run the Windows inventory on the Windows side and pass it
in.

`hobkeep wsl check-conf [FILE]` checks a wsl.conf (default
`/etc/wsl.conf`) and lists every setting that is missing or wrong. Values
are compared case-insensitively, as WSL reads them, and the last value of
a setting wins. `hobkeep doctor --security` will run this check.

GPU access is not affected: WSL injects the NVIDIA libraries at
`/usr/lib/wsl/lib`, which is not an automount.

## A models folder on a Windows drive

By default models are in the distro's own disk, on the Windows drive that
holds the hobkeep folder. To keep them on another drive:

```powershell
hobkeep storage set-models-dir E:\hobkeep-models
hobkeep models pull ...
hobkeep up
```

`default` instead of a folder goes back. Models are not moved, so the
current folder must be empty first.

- hobkeep.exe creates the folder, private to you and with its marker. The
  distro gets only its `models` subfolder, never the whole drive, mounted
  with drvfs through `/etc/fstab`:

  ```
  E:/hobkeep-models/models /var/lib/hobkeep/windows-models drvfs metadata,uid=N,gid=N,umask=077,fmask=077,dmask=077,noexec,nosuid,nodev,nofail 0 0
  ```

- Spaces, `#` and backslashes are escaped. Control characters, `.` and
  `..` segments, UNC paths and bare drives are refused, so a path cannot
  inject a second fstab line.
- The change restarts the distro, because containers see only what was
  mounted before Docker started.
- If the drive is not connected, `hobkeep up` says so. It never falls back
  to the distro's disk. Connect the drive and run `hobkeep up` again.
- The drive should be NTFS. exFAT keeps no permissions and is refused.
- drvfs goes through a bridge (9P), so models load more slowly than from
  the distro's disk. On a hard disk or USB drive the drive itself is
  usually the limit.
- `hobkeep uninstall` asks before it deletes the folder, and keeps it with
  `--yes`.

## Hyper-V firewall (Windows 11 22H2 and later)

`hobkeep wsl firewall` shows the WSL VM's inbound default.
`hobkeep wsl firewall block-inbound` (as administrator) sets it to Block,
so nothing on the LAN can connect into WSL (with mirrored networking, the
host can't either) unless a rule allows it.

- The setting is per Hyper-V VM creator. WSL is one creator for **all**
  distros, so this covers every distro, not only hobkeep's.
- The previous value is written to the install manifest before the
  change. `hobkeep uninstall` (on Windows, as administrator) puts it back.
  The value read from the manifest must be one of `NotConfigured`, `Allow`
  or `Block` before it is used in a script.
- PowerShell is run from `%SystemRoot%\System32` by absolute path, with no
  profile. Scripts are constants plus validated values.

Outbound is not changed. Blocking outbound for the WSL VM would cut off
every distro and Docker Desktop's WSL backend too, not just hobkeep.
Containers already have no route out (internal networks, the logging
resolver). Whether hobkeep offers a stricter outbound mode is an open
decision.
