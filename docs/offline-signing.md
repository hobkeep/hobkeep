# Offline signing runbook

The root and targets keys of the signed catalog ([signed-catalog.md](signed-catalog.md))
are passphrase-encrypted files that only ever touch a clean, offline
machine. This page lists the steps. Follow it exactly. Any step done on an
everyday, online machine defeats the point.

## What you need

- **A live USB** of a current Linux, such as Debian live, verified against
  its published checksum and signature before first use.
- **Two key USB drives**, labelled `ROOT-A` and `ROOT-B`, kept in different
  places. `ROOT-B` should be away from home.
  - `ROOT-A` also holds the targets key.
  - Each key file is encrypted on its own, with its own passphrase. Store
    the passphrases in a password manager, not on the drives.
- **A transfer USB drive** for what goes in and out: the `hobkeep-publish`
  binary, a checkout of hobkeep/data, the signed output.
- **`hobkeep-publish`**, built from a tagged hobkeep commit. Use one from a
  release, and check it with cosign before copying it onto the transfer
  drive:

  ```
  cosign verify-blob hobkeep-publish-linux-amd64 \
    --bundle hobkeep-publish-linux-amd64.sigstore.json \
    --certificate-identity-regexp '^https://github.com/hobkeep/hobkeep/' \
    --certificate-oidc-issuer https://token.actions.githubusercontent.com
  ```

## Every session

1. Boot the live USB with networking off: unplug the cable and turn off
   Wi-Fi in firmware if you can. Do not connect to a network at any point.
2. Plug in the transfer drive, then only the key drive you need, and only
   for as long as you need it.
3. Afterwards, unplug the key drive before you plug the transfer drive
   into an online machine. Power off: the live system keeps nothing.

## Key ceremony (once, and again for each rotation)

On the offline boot:

```
hobkeep-publish keygen -encrypt /media/ROOT-A/root-a.pem
hobkeep-publish keygen -encrypt /media/ROOT-B/root-b.pem
hobkeep-publish keygen -encrypt /media/ROOT-A/targets.pem
hobkeep-publish keygen /media/TRANSFER/snapshot.pem       # online key: plain
hobkeep-publish keygen /media/TRANSFER/timestamp.pem      # online key: plain
hobkeep-publish init-root -dir /media/TRANSFER/site \
  -root-key /media/ROOT-A/root-a.pem -root-key /media/ROOT-B/root-b.pem \
  -targets-pub /media/ROOT-A/targets.pem.pub \
  -snapshot-pub /media/TRANSFER/snapshot.pem.pub \
  -timestamp-pub /media/TRANSFER/timestamp.pem.pub
```

Then, on the online machine:

- Set `snapshot.pem` and `timestamp.pem` as the `TUF_SNAPSHOT_KEY` and
  `TUF_TIMESTAMP_KEY` secrets of hobkeep/data's `signing` environment. Then
  securely delete them from the transfer drive.
- Commit `site/metadata/1.root.json` to hobkeep/data's `pages` branch.
- In hobkeep, embed the same file as `internal/bundle/root.json` in a
  reviewed PR, and compare their SHA-256 sums first.
- Record the public keys' fingerprints in the PR description.

## Publishing a catalog change

1. Online: merge the catalog change into hobkeep/data's `main` (it
   contains `catalog.json`). Copy a fresh checkout of `main` and of the
   `pages` branch (as `site/`) to the transfer drive.
2. Offline:

   ```
   hobkeep-publish sign-targets -dir /media/TRANSFER/site \
     -catalog /media/TRANSFER/data/catalog.json \
     -targets-key /media/ROOT-A/targets.pem \
     -out /media/TRANSFER/signed
   ```

   This refuses a catalog that hobkeep would refuse, so a broken catalog
   is caught here and never signed.
3. Online: open a pull request that adds `signed/targets.json` and
   `signed/catalog.json` to hobkeep/data. When it merges, the `publish`
   workflow checks the signature against the root, the version and the
   catalog hash, then publishes. If anything is off, it refuses and
   publishes nothing.

The targets metadata expires after 3 months. Re-sign before then, even if
the catalog has not changed: run step 2 on the same catalog.

## The root (yearly, or to rotate a key)

The root expires after a year. Writing a new root version (rotating a key,
moving to hardware keys, raising the threshold for post-quantum keys) needs
both root drives and both passphrases in the same offline session. It is
not automated yet. Until it is, a root signing is a task in this repository.

## If a key may be compromised

- **Snapshot or timestamp:** rotate it with a new root version. Clients
  stop trusting the old key once they fetch the new root.
- **Targets:** the same, and treat any catalog signed after the suspected
  compromise as untrusted.
- **One root key:** the threshold is 2 of 2, so one key alone cannot sign a
  root. Use both drives to sign a new root that replaces the lost key.
  Until that is done, keep the other drive especially safe.
- **Both root keys:** existing installs cannot be moved on safely. Publish a
  new hobkeep release with a new embedded root, and announce it in a
  security advisory.
