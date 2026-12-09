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
| root | 2 keys, both required | 1 year | offline, hardware tokens |
| targets | 1 key | 3 months | release workflow secret |
| snapshot | 1 key | 1 month | release workflow secret |
| timestamp | 1 key | 7 days | scheduled re-signing workflow secret |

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
allows. `cmd/hobkeep-publish` writes it; it never touches the network:

```
hobkeep-publish keygen KEYFILE                # Ed25519, PKCS#8 PEM, 0600; KEYFILE.pub beside it
hobkeep-publish init-root -dir DIR -root-key K1 -root-key K2 \
    -targets-pub P -snapshot-pub P -timestamp-pub P
hobkeep-publish publish -dir DIR -catalog catalog.json \
    -targets-key K -snapshot-key K -timestamp-key K
hobkeep-publish refresh -dir DIR -timestamp-key K
```

- `init-root` writes `metadata/1.root.json` with consistent snapshots on
  and a root threshold of every root key given (2 of 2).
- `publish` first parses the catalog with the client's own strict parser
  and size cap, so a catalog the client would refuse is never signed. It
  writes `targets/<sha256>.catalog.json` and the next `N.targets.json`,
  `N.snapshot.json` and `timestamp.json`. Every file but the timestamp is
  immutable once written.
- `refresh` re-signs the timestamp with a new 7-day expiry, for the
  scheduled job, so a quiet catalog does not look frozen.
- `internal/tufrepo` tests publish with this code and read the result
  with the real client over TLS: a publish and a second publish, a refresh
  after the timestamp expired, targets signed by the wrong key (refused),
  and a catalog the client would refuse (not signed).

## Not yet

- The real root: it comes from the key ceremony (two YubiKey 5s, 2 of 2),
  a release blocker. Until then hobkeep/data is signed with **test keys**,
  and the binary's `root.json` stays empty, so the built-in catalog is
  used.
- Benchmark data, security advisories and the source allowlist join the
  bundle as further targets.
