#!/usr/bin/env python3
"""Measures catalog models and writes their entries into catalog.json.

  scripts/catalog/measure.py WORKDIR internal/catalog/catalog.json

Needs Docker and about 1 GB of disk. For each model in models.json it:
  - pins the Hugging Face repo's current commit, and the file's size and
    SHA-256 from the repo's LFS record;
  - downloads only the start of the file (metadata and tensor list) and
    extends it, sparse, to its full size;
  - reads from the GGUF header: longest
    context, chat templates, and for MoE models the expert tensors;
  - runs the runtime image from the stack lock on it, with no network, and
    reads the memory llama.cpp says it needs at 16k tokens with its default
    number of slots. The weights are holes, so no output is meaningful;
    memory sizes do not depend on them.

hobkeep verifies the whole file against the SHA-256 when it is pulled.
"""
import datetime, hashlib, json, math, os, pathlib, re, struct, subprocess, sys, urllib.request

HEAD, CTX = 64 << 20, 16384
here = pathlib.Path(__file__).resolve().parent
work, out = pathlib.Path(sys.argv[1]).resolve(), pathlib.Path(sys.argv[2])
work.mkdir(parents=True, exist_ok=True)
lock = json.loads((here / "../../internal/stack/lock.json").read_text())
image = lock["images"]["llama-swap"]["ref"]


def get(url, headers={}):
    with urllib.request.urlopen(urllib.request.Request(url, headers=headers), timeout=300) as r:
        return r.read()


SCALAR = {0: "B", 1: "b", 2: "H", 3: "h", 4: "I", 5: "i", 6: "f", 7: "?", 10: "Q", 11: "q", 12: "d"}


def header(path):
    """Returns the metadata and {tensor name: bytes} of a GGUF file."""
    f = open(path, "rb")
    rd = lambda fmt: struct.unpack("<" + fmt, f.read(struct.calcsize("<" + fmt)))[0]
    string = lambda: f.read(rd("Q"))

    def value(t):
        if t == 8:
            return string()
        if t == 9:
            et, n = rd("I"), rd("Q")
            return [value(et) for _ in range(n)]
        return rd(SCALAR[t])

    if f.read(4) != b"GGUF":
        sys.exit(f"{path}: not GGUF")
    rd("I")
    nt, nkv = rd("Q"), rd("Q")
    kv = {}
    for _ in range(nkv):
        k = string().decode()
        kv[k] = value(rd("I"))
    offs = []
    for _ in range(nt):
        name = string().decode()
        for _ in range(rd("I")):
            rd("Q")
        rd("I")
        offs.append((rd("Q"), name))
    if f.tell() > HEAD:
        sys.exit(f"{path}: the header is longer than {HEAD} bytes")
    align = kv.get("general.alignment", 32)
    end = os.path.getsize(path) - (f.tell() + align - 1) // align * align
    offs.sort()
    ends = [o for o, _ in offs[1:]] + [end]
    return kv, {n: e - o for (o, n), e in zip(offs, ends)}


def cache_bytes(path, kvtype):
    cmd = ["docker", "run", "--rm", "--network", "none", "--cap-drop", "ALL", "-v", f"{path.parent}:/m:ro",
           "--entrypoint", "timeout", image, "8", "/app/llama-server", "-m", f"/m/{path.name}", "-c", str(CTX),
           "--no-warmup", "-fa", "on", "-ctk", kvtype, "-ctv", kvtype, "--host", "127.0.0.1", "--port", "9000", "-v"]
    log = subprocess.run(cmd, stdin=subprocess.DEVNULL, capture_output=True).stderr.decode(errors="replace")
    # One line per cache: full attention, sliding window, recurrent state.
    # The same lines repeat when the fit dry run is followed by a load.
    sizes = {m.group(0): float(m.group(1)) for m in re.finditer(r"llama_\w+: size = *([0-9.]+) MiB \(.*", log)}
    if not sizes:
        sys.exit(f"{path.name}: no cache sizes in the log:\n{log[-2000:]}")
    return sum(sizes.values()) * (1 << 20)


entries = []
for m in json.loads((here / "models.json").read_text())["models"]:
    info = json.loads(get(f"https://huggingface.co/api/models/{m['repo']}?blobs=true"))
    if info["cardData"]["license"] != "apache-2.0" or info["gated"]:
        sys.exit(f"{m['repo']}: licence {info['cardData']['license']}, gated {info['gated']}")
    blob = next(s for s in info["siblings"] if s["rfilename"] == m["file"])
    rev, size, sha = info["sha"], blob["size"], blob["lfs"]["sha256"]
    path = work / f"{sha[:12]}-{m['file']}"
    if not path.exists():
        data = get(f"https://huggingface.co/{m['repo']}/resolve/{rev}/{m['file']}", {"Range": f"bytes=0-{HEAD - 1}"})
        path.write_bytes(data)
        os.truncate(path, size)
    kv, tensors = header(path)
    arch = kv["general.architecture"].decode()
    fit = {
        "family": m["family"], "quant": m["quant"], "quality": m["quality"],
        "kv_bytes_per_token": {t: math.ceil(cache_bytes(path, t) / CTX) for t in ("f16", "q8_0")},
        "max_context": kv[f"{arch}.context_length"],
    }
    experts = sum(b for n, b in tensors.items() if "_exps" in n)
    if experts:
        used, count = kv[f"{arch}.expert_used_count"], kv[f"{arch}.expert_count"]
        shared = sum(tensors.values()) - experts
        fit |= {"moe": True, "active_bytes": shared + experts * used // count, "shared_bytes": shared}
    file = {"name": m["file"], "source": "huggingface", "repo": m["repo"], "revision": rev, "path": m["file"], "sha256": sha, "size": size}
    templates = {k: hashlib.sha256(v).hexdigest() for k, v in kv.items()
                 if k == "tokenizer.chat_template" or k.startswith("tokenizer.chat_template.")}
    if templates:
        file["chat_templates"] = templates
    entries.append({"id": m["id"], "name": m["name"], "tasks": sorted(m["quality"]),
                    "licence": {"id": "Apache-2.0", "url": "https://www.apache.org/licenses/LICENSE-2.0", "requires_acceptance": False},
                    "files": [file], "fit": fit})
    print(m["id"], size, fit["kv_bytes_per_token"], fit["max_context"], fit.get("active_bytes"), fit.get("shared_bytes"), len(templates), flush=True)

cat = json.loads(out.read_text())
ids = {e["id"] for e in entries}
cat["models"] = [x for x in cat["models"] if x["id"] not in ids] + entries
cat["published"] = datetime.date.today().isoformat()
cat["note"] = "Sizes and memory needs are measured by scripts/catalog/measure.py. Quality scores are hobkeep's own estimates, not benchmark results."
text = json.dumps(cat, indent=2, ensure_ascii=False)
# Lists of plain strings go on one line.
text = re.sub(r'\[\s+("[^"\]]*"(?:,\s+"[^"\]]*")*)\s+\]', lambda m: "[" + re.sub(r",\s+", ", ", m.group(1)) + "]", text)
out.write_text(text + "\n")
