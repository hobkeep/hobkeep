# Model recommender

`hobkeep models recommend` reads the hardware report and the catalog and
picks one model per task (chat, coding). `--all` shows every candidate and
why each was left out; `--json` gives the whole plan.

## How a model is sized

A model's memory need is its file size plus its own KV cache cost for the
task's context, plus 1 GiB of runtime overhead:

    need = file bytes + KV bytes per token x context + 1 GiB

Parameter counts are never used. The KV cost per token is measured per
model and stored in the catalog (`fit.kv_bytes_per_token`), for an f16
cache and, where supported, a q8_0 cache at half the size. The q8_0 cache
is chosen only when it gets the model a better placement.

Default contexts: chat 16k, coding 32k (`--chat-context`, `--coding-context`).

## Memory pools

| Pool | Budget |
|---|---|
| Dedicated GPU | free VRAM (or total less 1 GiB when unknown), less 0.5 GiB, less `--reserve-vram` |
| System RAM | total less 6 GiB for the OS and apps |
| Apple Silicon | 2/3 of RAM (3/4 above 36 GiB) less 1 GiB; `iogpu.wired_limit_mb` is never raised |
| WSL2 | the RAM WSL2 gives Linux, with a note when `.wslconfig` limits it |

`--reserve-vram` keeps room on the GPU for games and the desktop.

## Placements, best first

1. **GPU**: everything on the GPU.
2. **Unified**: Apple Silicon.
3. **GPU+RAM (MoE)**: a mixture-of-experts model with its experts in
   system RAM (`--cpu-moe`). Only the active experts are read per token, so
   this is often faster than a smaller dense model.
4. **GPU+RAM (dense)**: a dense model spilling at most 15% of its weights
   to RAM. Slow, so `--custom` only.
5. **CPU**: system RAM only.

## Speed

Decode is bound by memory bandwidth: each token reads the active weights
and the KV cache. Estimated speed is 1 / the sum, over pools, of
bytes read / (efficiency x bandwidth). GPU bandwidth comes from vendor
figures; efficiency starts at 0.75 (CUDA), 0.65 (Metal), 0.6 (Vulkan,
CPU). System RAM is assumed 50 GB/s until a benchmark measures it; the
output lists every assumed figure. A GPU with no known bandwidth is not
used for recommendations.

Floors: chat 10 tok/s, coding 15 tok/s. On a machine with no usable GPU
the floor is 5 tok/s and picks under 10 are marked slow.

## Picking

Score is the catalog's quality for the task times a quant factor (Q8_0 1.0
down to IQ3_XXS 0.88); quants under 3 bits are left out. Only Apache-2.0
and MIT licences are picked unless `--accept-licence` names others. Ties go
to the faster model, then the smaller download.

If the chat and coding picks cannot both stay loaded, and the coding pick
scores within 5% of the chat pick on chat, it serves both: swapping models
costs 5 to 60 seconds each time.

## Catalog data

The fit data (`fit` on each catalog model) is measured, not guessed: file
sizes from the GGUF, KV cost per token from the model's attention layout,
MoE shared and active bytes from its tensors.

`scripts/catalog/measure.py` does this for the models listed in
`scripts/catalog/models.json` and writes the built-in catalog. It pins each
file to a repository commit, SHA-256 and size, downloads only the start of
the file, and has the pinned llama.cpp image report the cache it allocates
at 16k tokens with its default number of slots. The per-token cost includes
the fixed part of the cache, so it is slightly high above 16k.

Two things are not measured:

- **Quality scores are hobkeep's own estimates.** They rank the models for
  picking and are not benchmark results. The known benchmark indexes either
  do not cover these models or do not allow their scores to be copied.
- **Speeds** are estimates from memory bandwidth, as above.

Chat templates are pinned to the hash seen when the entry was made. That
catches a later change; it does not mean the template was reviewed.

## Choosing models (custom mode)

`hobkeep models choose` opens a picker in the terminal:

- Each row is a catalog model that can run on this machine, sized as its
  best candidate: task, where it runs, estimated speed and download size.
  Models that cannot run are left out (`hobkeep models recommend --all`
  says why).
- The recommended picks start out ticked. Space ticks and unticks; the
  footer shows the download size (files already in the models folder are
  free) and what it leaves on the models drive, with a warning above 80%
  full.
- A set that would leave less than the required free space cannot be
  confirmed.
- After you confirm, it asks once more before downloading, then runs
  `hobkeep models pull` for each model, which asks about any licence that
  needs accepting.

`--reserve-vram` and `--custom` work as they do for `recommend`. Without a
terminal, use `hobkeep models recommend` and `hobkeep models pull ID`.
