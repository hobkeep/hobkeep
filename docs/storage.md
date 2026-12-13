# Storage and the models drive

## Units

Disk sizes are decimal: 1 GB is 1,000,000,000 bytes, as drives are sold
and as catalog file sizes read. GiB (2^30 bytes) is used only for memory
(VRAM, RAM) and for the 1 GiB safety margin below, and is always written
GiB.

## Before a download

`hobkeep models pull` works out what is left to download (a file already
there costs nothing; a partial download only its rest) and checks the drive
holding the models folder:

- it **refuses** a download that would leave less than 1 GiB or 1% of the
  drive free, whichever is larger;
- it **warns** when the drive would end over 80% full.

`hobkeep storage estimate [MODEL...]` shows the same for every drive, so
you can choose before downloading. With no models named, it estimates the
recommended ones (`hobkeep models recommend`).

```
Download: qwen3.6-35b-a3b-q4_k_m, qwen3.8-27b-iq3_xxs, 32.2 GB in all

  DRIVE     KIND      NEEDS    FREE NOW  FREE AFTER  USED AFTER  STATUS
* C:\       nvme      32.2 GB  200.0 GB  167.8 GB    83%         over 80% full
  E:\       hdd, usb  32.2 GB  3.9 TB    3.9 TB      3%          ok, slow loads
```

## Choosing the models drive

```
hobkeep storage set-models-dir /mnt/ext/hobkeep-models
```

- The folder is created private (0700) with this install's marker, or must
  be an empty folder (it is tightened to 0700). A folder holding anything
  else, or another install's marker, is refused.
- Symlinks in the path are resolved once and the real path is stored. The
  folder itself must not be a symlink.
- On Linux and macOS the folder must be owned by the user hobkeep runs as,
  and its parent must not be writable by every user unless it has the
  sticky bit (otherwise another user could swap the folder).
- The drive must keep Unix permissions: ext4, XFS, Btrfs, APFS. exFAT and
  FAT32 do not, and are refused. On Windows, NTFS.
- Models are not moved. The current folder must hold no models; remove
  them, set the new folder, and pull again (downloads are verified, so a
  re-download is as trustworthy as the first).
- On Windows, name a folder on a Windows drive; see
  [wsl.md](wsl.md#a-models-folder-on-a-windows-drive).
- The change takes effect at the next `hobkeep up`. Pass the default
  folder (`hobkeep storage` shows it) to go back.

A spinning disk or USB drive works, but loads are slow (a 20 GB model
takes minutes from an HDD, seconds from NVMe), so the command asks first
(`--yes` skips the question). Windows drives seen from WSL2 (`/mnt/c`) go
through the 9P bridge and are slower still.

Under the service user the engine creates the folder, so its parent must
be writable by `_hobkeep`. Or create it first:

```
sudo install -d -o _hobkeep -g _hobkeep -m 0700 /mnt/ext/hobkeep-models
```

### If the drive is missing

`hobkeep up` and `hobkeep models pull` stop with "is its drive connected?"
and never fall back to another folder. `hobkeep storage` shows the problem,
and `set-models-dir` works even while the old folder is gone.

### Removable drives and integrity

A removable drive can be changed on another machine. Every `hobkeep up`
re-checks each model's GGUF structure, size and pinned chat templates
(see [downloads](downloads.md)), which covers the parser and template
attack paths, but not a full SHA-256 of the weights, which would take
minutes per start on an HDD. `hobkeep models verify` does the full
re-hash: it compares every model with the SHA-256 it was installed with,
which is kept in the hobkeep directory, not on the drive. Run it after the
drive has been in another machine.

### Uninstall

The folder is recorded in the install manifest. `hobkeep uninstall` deletes
a models folder on another drive only if it still carries this install's
marker and you confirm; `--keep-models` keeps it.
