# Hardware fixtures

Each directory under `machines/` is one machine, in the layout written by
`hobkeep hardware capture`:

- `machine.json`: OS, architecture, description, and `source`.
- `<probe>.out`: raw stdout of a probe (see `probes.go` for the commands).
- `<probe>.err`: a probe that failed, replayed as that error.
- `root/`: files read on Linux (`/proc/...`, `/sys/class/drm/...`).
- `expected.json`: the report `Detect` must produce. Regenerate with
  `go test ./internal/hardware -update` and review the diff.

## Captured vs synthetic

| Machine | Source |
|---|---|
| `macbook-air-m4` | captured |
| `wsl2-ryzen9600x-rtx5060ti` | synthetic, replace with a real capture |
| `windows11-ryzen9600x-rtx5060ti` | synthetic, replace with a real capture |
| `linux-ryzen7-rx7900xt` | synthetic (AMD GPU, old lsblk string booleans) |
| `linux-nvidia-no-driver` | synthetic (GPU without driver, failing lsblk) |

Synthetic fixtures follow the tools' documented formats and include odd cases
on purpose (PowerShell enum names vs numbers, drive letters as code points,
a mountpoint with a space). Real captures always win: when you capture a new
machine, add it here and keep the synthetic one only if it covers a case the
real one does not.

## Adding a machine

```bash
hobkeep hardware capture -o internal/hardware/testdata/machines/<name>
```

Capture removes serial numbers, UUIDs, your user name and host name. Read
every file before committing it anyway.
