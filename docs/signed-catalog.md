# Signed catalog

The model catalog (sources, pinned files, hashes, chat templates, licences)
is updated from a signed data bundle verified with
[The Update Framework](https://theupdateframework.io/) through
[go-tuf](https://github.com/theupdateframework/go-tuf). TUF is used, not a
single signed file, because it already handles rollback, freeze,
mix-and-match and key compromise, with threshold signatures and key
rotation.

## What the client does

- The trusted root ships in the binary (`internal/bundle/root.json`). Newer
  roots are followed only when signed by the previous root's threshold, and
  the newest verified root is kept in `state/bundle/metadata`.
- `hobkeep update check` (and the engine, daily) refreshes the metadata from
  one https host (the allowlist is that host alone, redirects included),
  then downloads `catalog.json` and checks its length and SHA-256 against
  the signed targets metadata. Every request goes to the egress log with
  source `updater` and rule `bundle-repository`.
- The catalog is then parsed strictly: unknown fields, unpinned revisions,
  bad hashes and the rest are refused. It is capped at 4 MiB. It is data
  only: nothing in it is evaluated.
- Only then does it become the last good catalog (`state/bundle/catalog.json`).
  A targets version lower than the last good one is refused.
- Any failure keeps the last good catalog and is shown by
  `hobkeep update status`. Past the timestamp's expiry (a freeze: an old but
  validly signed bundle), the catalog is still used and marked stale.
- Of the built-in catalog and the signed one, the one with the later
  `published` date is used.
- A bundle can change what can be downloaded. Nothing downloads without the
  person asking for it, by name.

## Roles

| Role | Key | Expiry | Where it is |
| --- | --- | --- | --- |
| root | 3 keys, any 2 sign | 1 year | a YubiKey (generated on the device), an encrypted key file in a password manager, an encrypted paper backup |
| targets | 1 key | 3 months | hobkeep/data `targets` environment secret; every use waits for the maintainer's approval |
| snapshot | 1 key | 1 month | hobkeep/data `signing` environment secret |
| timestamp | 1 key | 7 days | hobkeep/data `signing` environment secret |

[catalog-keys.md](catalog-keys.md) is the runbook, and also covers the
threat model of this split: what each compromise or loss costs, and how
to recover from it. In short, no single compromise (the password manager,
the signing machine, the house) reaches two root keys, and no single
loss leaves fewer than two. The snapshot and timestamp keys on their own
can re-sign what is already published or hold back a newer catalog (a
freeze, which clients detect by the expiry), but they cannot publish a
catalog the targets key did not sign. The targets key is the online
weak point: it is guarded by GitHub's environment approval, and so by
the maintainer's GitHub account and its hardware second factor.

Key types are Ed25519 and ECDSA P-256 (for YubiKeys before firmware 5.7).
`hobkeep-publish` refuses any other type, a key reused across roles, and a
root that does not verify against its own threshold before it is written.
A key change is a root rotation (the current root signs its successor),
so installed clients follow without a reinstall.

Release binaries and the WSL image are signed with keyless cosign (GitHub
OIDC): no long-lived key, and every signature is in the public Rekor
transparency log.

## Post-quantum readiness

Signatures are what a quantum computer would break here: a forged root or
targets signature could ship a malicious catalog. Nothing is encrypted for
the long term, so "harvest now, decrypt later" does not apply; the risk
starts only once such a machine exists, and it is worst for the long-lived
root keys.

The plan is crypto agility rather than a switch today:

- Metadata names each key's type and scheme, and the client refuses a
  signature it cannot verify rather than counting it. A key type the
  client does not know is never trusted.
- When ML-DSA (FIPS 204) is supported by Go's standard library, go-tuf and
  sigstore, each root holder adds an ML-DSA key next to their Ed25519 key,
  and the root threshold rises so that both kinds must sign (hybrid). The
  same applies to targets, snapshot and timestamp, and to release signing
  with cosign.
- Clients that understand ML-DSA must ship before the root requires it:
  an older client cannot reach the higher threshold and would keep the
  last good catalog, marked stale, until updated.
- Commit signing stays Ed25519 (SSH). A commit signature is checked when
  the commit is pushed and merged, so a later break does not reach back
  into what the rules on `main` already accepted.

## Tested

`internal/bundle` tests run a real TUF repository over TLS and check:
a freeze (expired timestamp) keeps the last good catalog and marks it stale;
a rollback to older metadata is refused; targets signed by an unknown key,
a tampered target, and a validly signed but invalid catalog are refused;
a root rotation (new root and timestamp keys, signed by old and new root)
is followed and persisted, after which the old timestamp key is refused.

## Publishing

The repository is [hobkeep/data](https://github.com/hobkeep/data), served by
GitHub Pages at `https://hobkeep.github.io/data`, the one host the client
allows. `cmd/hobkeep-publish` writes it; it never touches the network.
Changes reach `main` of hobkeep/data by pull request: `catalog.json`, and
new root versions in `root/N.root.json` (signed on the maintainer's
machine with `init-root` or `next-root`). On merge, its `sign` workflow:

1. **Checks roots**: `hobkeep-publish add-root` publishes each new root
   only if it is the next version and is signed by the threshold of the
   current root and of its own.
2. **Waits for approval**, then signs the targets in the `targets`
   environment:
   `hobkeep-publish sign-targets -dir SITE -catalog catalog.json -targets-key K -out signed/`
   checks the catalog with the client's own strict parser and size cap
   (a catalog the client would refuse is never signed) and writes the next
   targets version.
3. **Releases** in the `signing` environment:
   `hobkeep-publish release -dir SITE -staged signed/ -snapshot-key K -timestamp-key K`
   refuses targets that are not signed by the key(s) the newest root
   names for targets, are not exactly the next version, have expired, or
   do not name exactly this catalog; then writes
   `targets/<sha256>.catalog.json`, the targets file byte for byte as
   signed, and the next snapshot and timestamp.

Monthly, `sign` re-signs an unchanged catalog when its targets expire
within 45 days (with approval again). Daily, `refresh` re-signs the
timestamp with a new 7-day expiry, so a quiet catalog does not look
frozen, and renews the snapshot when it has 14 days left. Both use only the
online keys, and the snapshot names the same targets. It fails loudly when
the targets or the root are close to expiring.

Keys come from `hobkeep-publish keygen [-encrypt] KEYFILE`: Ed25519,
PKCS#8, mode 0600, never overwriting. `-encrypt` (for the root key files)
encrypts with scrypt (N=2^17, r=8, p=1) and NaCl secretbox, the format
TUF and Sigstore tooling use; passphrases are at least 16 characters and
are read from the terminal only, never from flags or the environment.
`init-root` writes `metadata/1.root.json` with consistent snapshots on;
root keys that do not sign this time (the paper backup) are named with
`-root-pub`, and `-threshold` sets how many must sign (2 of 3).
`next-root` writes the next version: a yearly renewal, or adding,
removing and replacing keys. Keys on a YubiKey are named `yubikey:9c` in a
`hobkeep-publish` built with `-tags yubikey` (cgo and PC/SC; release
binaries leave it out). `pubkey` checks the YubiKey's attestation (the key
was generated on the device and cannot be exported; PIN and touch for
every signature) up to Yubico's CA.

`internal/tufrepo` tests publish with this code and read the result with
the real client over TLS: first and second publishes, a refresh after the
timestamp expired, targets signed by the wrong key, a different catalog,
expired targets and a replayed targets version (all refused before
anything is written), targets written byte for byte as signed, roots of 2 of 3 keys including ECDSA P-256 hardware keys, renewal, replacing a lost YubiKey with the other two keys, a forged one-key root refused by `add-root`, and
encrypted keys (wrong passphrase, no passphrase and short passphrases
refused).

## Not yet

- The real keys: they come from the key ceremony in
  [catalog-keys.md](catalog-keys.md), a release blocker. Until then
  hobkeep/data is signed with **test keys**, and the binary's `root.json`
  stays empty, so the built-in catalog is used.
- Benchmark data, security advisories and the source allowlist join the
  bundle as further targets.
