# hobkeep doctor

`hobkeep doctor` checks that hobkeep works and that its secure defaults are
still in place **on the running system**, not only in the generated files.
Each check prints ok, WARN, FAIL or skip, with a fix for warnings and
failures. Any FAIL makes the command exit non-zero. `--json` prints the
report as JSON.

Under the service user the engine runs the checks (it owns the hobkeep
directory and Docker), and the CLI adds the socket, GPU and (on Windows) WSL checks from your
side.

| Check | Fails when |
|---|---|
| socket | the engine socket or its folder lets other users in (0600 in 0700 for a user engine; 0660 in 0750 for the service) |
| home | the hobkeep directory or a folder in it is not 0700 |
| secrets | a secret file is not 0600, or is a symlink |
| disk | the models folder is missing (drive unplugged) or its drive is below the safety margin; warns above 80% full |
| catalog | warns when the signed catalog has expired or was never fetched |
| wsl | inside WSL, warns when automount or interop is on (see [wsl.md](wsl.md)) |
| docker | warns when Docker runs as root |
| containers | a hobkeep container is privileged, adds capabilities, does not drop all, shares a host namespace (network, pid, ipc, userns), has a writable root, lacks no-new-privileges, runs as root under rootful Docker, has the Docker socket mounted, or runs an image not pinned by digest |
| ports | any published port is bound beyond 127.0.0.1 or ::1 |
| telemetry | Open WebUI's analytics, update checks, offline mode or model auto-downloads are not set as hobkeep sets them |
| networks | `hobkeep_core` is not internal, or `hobkeep_ingress` masquerades or binds beyond loopback |
| egress | the live probe reached anything |
| gpu | warns when a GPU was found that hobkeep cannot use (for example no NVIDIA driver), so models would run on the CPU; under WSL the driver belongs on Windows only |
| wsl-distro | (Windows) warns when the hobkeep WSL distro is not installed |
| hyperv-firewall | (Windows) warns when inbound connections to the WSL VM are not blocked; skipped before Windows 11 22H2 |

## The egress probe

The probe is a throwaway container from hobkeep's own runtime image, which
is already on the machine, so nothing is pulled. It runs once on
`hobkeep_core` and once on `hobkeep_ingress`, the network only hobkeep-edge
uses. It has hobkeep-dns as its resolver and the same baseline as the stack
(no capabilities, read-only, unprivileged user, 64 MB, 64 processes), and
tries to:

- open TCP connections to 1.1.1.1:443, 8.8.8.8:443 and
  [2606:4700:4700::1111]:443 (handshake only, no data);
- send a DNS query straight to 8.8.8.8:53, bypassing hobkeep-dns;
- resolve example.com through hobkeep-dns.

The check passes only if every attempt fails. The denied lookup appears in
the egress log under the container name `hobkeep-doctor-probe-…`, which
also shows that the logging resolver works. `--skip-egress` leaves the
probe out.

A probe can only show the paths it tries. A connection to an address it
does not try, or a covert channel, is not covered; the network being
`internal` (checked under networks) is what closes those.

`hobkeep up` refuses Docker Desktop. It runs containers in a virtual machine
that gives every network except internal ones a way to the internet, so
hobkeep-edge would have one too. Use Docker Engine.

The probe looks for answers. It does not see a packet that leaves the machine
and gets none.
