# Model downloads

`hobkeep models list` shows the catalog. `hobkeep models pull ID` downloads a
model into the models folder. Under the system service the engine does the
download as `_hobkeep`; otherwise the CLI does it in-process. Run `hobkeep up`
afterwards to load the model.

## What is pinned

Every catalog file names:

- a **source** (today only Hugging Face) and the hosts it may use, including
  redirect targets: `huggingface.co` and `*.hf.co` (its CDN);
- a **repository and an immutable revision** (a 40-character commit id, never
  a branch), so the URL always means the same bytes;
- the **size** and **SHA-256** of the file;
- the **licence**. A licence marked `requires_acceptance` must be accepted
  (interactively, or with `--accept-licence`) before anything is fetched, and
  the acceptance is recorded.

The starter catalog is embedded in the binary. The full catalog, with
hardware fit data, will come in a signed data bundle.

## How a file is fetched

1. The URL must be `https`, port 443, without user info, on an allowed host.
   Each redirect (at most 5) is checked the same way. The HTTP client ignores
   proxy environment variables and requires TLS 1.2 or later.
2. The body is capped at the catalog size, and a `Content-Length` that
   disagrees is refused. A download that makes no progress for a while is
   stopped.
3. Bytes go to `NAME.part` (0600). An interrupted download resumes: the part
   file is rehashed and a `Range` request sent. A server that answers with
   the whole file restarts the download; a `Content-Range` that does not
   match is refused.
4. The file is synced, its SHA-256 checked, and only then renamed into place.
   A file that fails the check never appears in the models folder.
5. An existing file with the same name is verified, never replaced.
6. Every connection, each redirect included, is written to the egress log
   (`hobkeep egress watch`) with source `downloader` and rule
   `catalog-allowlist`.

A record of each installed model (files, URLs, hashes, licence, acceptance,
time) is kept in `state/models/ID.json`.

## Not yet

- The containers never download anything: the stack has no internet route.
  Downloads are done by hobkeep itself, outside the containers.
- Signed catalog updates (TUF) and the hardware recommender come next.
