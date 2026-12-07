# Windows: the hobkeep WSL distro and the WSL VM

On Windows the stack runs in a dedicated WSL distro, `hobkeep`. The distro
must not be a bridge into Windows. This page covers the lockdown pieces;
creating the distro itself is separate work (#18).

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

`hobkeep wsl fstab 'E:\hobkeep-models' /var/lib/hobkeep/data/models --uid N --gid N`
prints the fstab line that mounts that one folder (never a whole drive)
with drvfs:

```
E:/hobkeep-models /var/lib/hobkeep/data/models drvfs metadata,uid=N,gid=N,umask=077,fmask=077,dmask=077,noexec,nosuid,nodev 0 0
```

Spaces, `#` and backslashes are escaped. Control characters, `.` and `..`
segments, UNC paths and bare drives are refused, so a path cannot inject a
second fstab line.

drvfs goes through the 9P bridge and is slow for multi-GB files. An ext4
VHDX on the chosen drive is faster; it is planned.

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
