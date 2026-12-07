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
- the SHA-256 of every **chat template** in the file (`chat_templates`). A
  file must carry exactly the pinned templates; none listed means none allowed;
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
4. The file is synced and its SHA-256 checked. Then its GGUF structure is
   checked (below) and its chat templates compared with the pins. Only then
   is it renamed into place: a file that fails never appears in the models
   folder, and is deleted.
5. An existing file with the same name is verified the same way, never
   replaced.
6. Every connection, each redirect included, is written to the egress log
   (`hobkeep egress watch`) with source `downloader` and rule
   `catalog-allowlist`.

A record of each installed model (files, URLs, hashes, licence, acceptance,
time) is kept in `state/models/ID.json`.

## GGUF structure check

Before any runtime sees a file, a bounds-checked Go parser reads its header
(never its tensor data) and refuses it unless:

- the magic is `GGUF` and the version is 2 or 3 (v1 and other-endian files
  are refused);
- the counts of metadata pairs, tensors and array elements, and the lengths
  of keys and strings, are under fixed limits, and the header is under
  512 MiB;
- every metadata value has a known type; nested arrays are refused;
  duplicate keys are refused; `general.alignment` is a power of two;
- every tensor has a unique name under 64 bytes, at most 4 dimensions, an
  element count that does not overflow, a known ggml type (removed types
  such as `Q4_0_4_4` are refused), rows that are a whole number of blocks,
  and an offset exactly where the previous tensor ended;
- all tensor data lies inside the file.

These mirror and tighten llama.cpp's own loader checks, so a malformed file
is caught by code that has no memory-safety bugs to exploit. The parser is
fuzzed in CI.

## Chat templates

Chat templates are Jinja programs inside the model file. They have been an
injection route (CVE-2024-34359) and can carry hidden system instructions.
The catalog pins each template's SHA-256; the text verified at install is
kept in the model's record. At every `hobkeep up`, each model file is checked
again: GGUF structure, size against the record, and templates against the
recorded text. A file that fails is left out of the runtime, and a changed
template is reported with the first line that differs.

A `.gguf` file put in the models folder by hand still gets the structure
check and loads with a note that its source and templates are unverified.

## Not yet

- The containers never download anything: the stack has no internet route.
  Downloads are done by hobkeep itself, outside the containers.
- Signed catalog updates (TUF) and the hardware recommender come next.
