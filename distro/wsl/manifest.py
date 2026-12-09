#!/usr/bin/env python3
"""Print one line per member of a rootfs tarball: name, type, mode, owner,
mtime, size, link target and SHA-256. Diff two manifests to see why two
builds of the image differ."""
import hashlib
import sys
import tarfile

with tarfile.open(sys.argv[1]) as t:
    for m in t:
        h = ""
        if m.isfile():
            f = t.extractfile(m)
            h = hashlib.sha256(f.read()).hexdigest()
        print(m.name, m.type.decode(), oct(m.mode), f"{m.uid}:{m.gid}", m.mtime, m.size, m.linkname, h, sep="\t")
