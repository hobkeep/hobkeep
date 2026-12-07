# The hobkeep system service (Linux)

`sudo hobkeep system install` runs hobkeep as a dedicated, unprivileged user
instead of your own account. If a container or the engine is compromised, the
attacker gets `_hobkeep`'s rights: no access to your home directory, SSH keys,
browser profile or cloud credentials.

## What install does

Every step is written to `/etc/hobkeep/system.jsonl` (root, 0600) before it
is made, so uninstall reverses exactly these and nothing else. Accounts or
files that already exist and were not created by hobkeep are refused.

| Step | Detail |
|---|---|
| Group `hobkeep` | System group. Members can use the engine socket. |
| User `_hobkeep` | System user, own primary group, no password, `/usr/sbin/nologin`, home `/var/lib/hobkeep` (0700). |
| Subordinate ids | A free, aligned range of 65536 uids/gids for rootless Docker. |
| Your account joins `hobkeep` | Takes effect at your next login (or `newgrp hobkeep`). |
| `/usr/local/lib/hobkeep/hobkeep` | Root-owned copy of the binary, so the service cannot replace its own executable. |
| `/etc/systemd/user/hobkeep-docker.service` | Rootless Docker for `_hobkeep` only (`ConditionUser=_hobkeep`). XDG paths are pinned to `_hobkeep`'s home, so a global `/etc/environment` cannot redirect them. |
| `/etc/systemd/system/hobkeep-engine.service` | The engine as `_hobkeep`, group `hobkeep`, sandboxed (below). |
| Linger | `_hobkeep`'s systemd manager, and its Docker, run without a login. |

Prerequisites: systemd, `uidmap`, and Docker's `docker-ce-rootless-extras`
package from Docker's apt repository. On Ubuntu 24.04 and later that package
also installs the AppArmor profile rootlesskit needs; hobkeep never turns off
`kernel.apparmor_restrict_unprivileged_userns`.

## The socket

`/run/hobkeep` is created by systemd as `_hobkeep:hobkeep 0750`; the socket
is `0660`. The engine refuses to start if the directory is anything else.
Each connection is also checked with `SO_PEERCRED`: only `_hobkeep`, root and
members of `hobkeep` are served.

**Membership of `hobkeep` is control of hobkeep**: starting and stopping the
stack, managing API keys, reading the egress log. It is not control of the
machine, unlike the `docker` group, because the Docker daemon behind the
engine is rootless and never reachable from the socket.

## The engine sandbox

`NoNewPrivileges`, an empty capability bounding set, `ProtectSystem=strict`
with only `/var/lib/hobkeep` writable, `ProtectHome=tmpfs` (so `/home`, `/root`
and `/run/user` are empty, with only `_hobkeep`'s own runtime directory bound
back for its Docker socket), `PrivateTmp`, kernel and cgroup protections,
`ProtectProc=invisible`, `RestrictNamespaces`, `MemoryDenyWriteExecute`, and a
`@system-service` system call filter without `@privileged` (refused calls fail
with `EPERM`). `PrivateDevices` is off because hardware detection reads GPU
device nodes.

## Tested in CI

The `service user test (real systemd)` job installs on a fresh Ubuntu runner
and checks: socket ownership and modes, the login user reaches the engine
without sudo, a user outside the group cannot, no hobkeep process runs as the
login user, Docker for `_hobkeep` is rootless, neither `_hobkeep` nor its
containers (even `--privileged` with `/` mounted) can read a planted 0600 file
in the login user's home, `/home` is empty inside the engine's mount
namespace, and uninstall leaves no user, group, subordinate ids, units, files
or runtime directories.

## Using it

Once installed, `hobkeep up`, `down`, `status` and `keys` talk to the engine
over `/run/hobkeep/engine.sock`, and the engine does the work as `_hobkeep`.
Without the system service they run in-process as your own user.

## Uninstall

`sudo hobkeep system uninstall` stops the engine, removes the stack and the
hobkeep directory as `_hobkeep` (with its Docker still running), then reverses
every step newest first. If any step fails, the manifest is kept and the
command can be run again. Downloaded models in `/var/lib/hobkeep` are deleted.

## Models

`hobkeep models pull ID` asks the engine to download a catalog model, so it
needs no root and the file is owned by `_hobkeep`. See
[downloads.md](downloads.md).

## Egress log

The egress log lives in `_hobkeep`'s private folder, which your user
cannot read. `hobkeep egress watch` asks the engine for it instead
(`GET /v1/egress`, NDJSON): the same filters (`--all`, `--since`,
`--follow`), at most 8 streams at once, and an empty heartbeat line every
15 s while following so a dead client is noticed. Reading the log needs
no sudo; it needs membership of the `hobkeep` group, like everything else
the engine does.

## Not yet

- macOS (v0.2) and Windows/WSL2 (#18).
