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

## Not yet

- The trusted root and the repository are not published: they come from
  the key ceremony. Until then `root.json` is empty and the built-in
  catalog is used.
- The publishing tool (sign targets, snapshot, timestamp; re-sign the
  timestamp on a schedule).
- Benchmark data, security advisories and the source allowlist join the
  bundle as further targets.
