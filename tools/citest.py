"""Helpers for the Windows CI disk tests.

    python tools/citest.py make-zip  OUT.zip  SIZE_MB  MANIFEST.json
    python tools/citest.py make-tree DIR      SIZE_MB  MANIFEST.json
    python tools/citest.py verify    MANIFEST.json  OUTDIR

The data compresses to roughly 60% so the extracted size is clearly bigger
than the archive, like a real game download.
"""
import hashlib
import json
import os
import random
import sys
import zipfile

ZERO = bytes(4096)


def chunk(rng, n):
    b = bytearray(os.urandom(n))
    for off in range(0, n, 4096):
        if rng.random() < 0.42:
            b[off:off + 4096] = ZERO[: min(4096, n - off)]
    return bytes(b)


def plan(size_mb, seed=11):
    rng = random.Random(seed)
    total = size_mb << 20
    files = []
    left = total
    i = 0
    maxf = max(1 << 20, total // 12)
    while left > 0:
        n = min(left, int(rng.uniform(0.15, 1.0) * maxf) if i % 9 else rng.randint(0, 300000))
        name = f"Game/Content/pak{i:03d}.bin" if i % 5 else f"Game/Data/sub dir {i % 3}/file {i}.dat"
        files.append((name, n))
        left -= n
        i += 1
    files.append(("Game/empty.txt", 0))
    return rng, files


def produce(rng, n, sink, h):
    left = n
    while left > 0:
        k = min(left, 1 << 20)
        b = chunk(rng, k)
        sink(b)
        h.update(b)
        left -= k


def make_zip(out, size_mb, manifest):
    rng, files = plan(size_mb)
    os.makedirs(os.path.dirname(os.path.abspath(out)), exist_ok=True)
    man = {}
    with zipfile.ZipFile(out, "w", zipfile.ZIP_DEFLATED, compresslevel=1) as z:
        for name, n in files:
            h = hashlib.sha256()
            with z.open(name, "w", force_zip64=True) as f:
                produce(rng, n, f.write, h)
            man[name] = [n, h.hexdigest()]
    json.dump(man, open(manifest, "w"), indent=1)
    print(f"{out}: {len(files)} files, {sum(n for _, n in files) / 2**20:.0f} MB -> {os.path.getsize(out) / 2**20:.0f} MB")


def make_tree(d, size_mb, manifest):
    rng, files = plan(size_mb, seed=23)
    man = {}
    for name, n in files:
        p = os.path.join(d, *name.split("/"))
        os.makedirs(os.path.dirname(p), exist_ok=True)
        h = hashlib.sha256()
        with open(p, "wb") as f:
            produce(rng, n, f.write, h)
        man[name] = [n, h.hexdigest()]
    json.dump(man, open(manifest, "w"), indent=1)
    print(f"{d}: {len(files)} files, {sum(n for _, n in files) / 2**20:.0f} MB")


def verify(manifest, outdir):
    man = json.load(open(manifest))
    bad = 0
    for name, (n, digest) in man.items():
        p = os.path.join(outdir, *name.split("/"))
        if not os.path.exists(p):
            print("MISSING", name)
            bad += 1
            continue
        h = hashlib.sha256()
        with open(p, "rb") as f:
            for b in iter(lambda: f.read(1 << 20), b""):
                h.update(b)
        if os.path.getsize(p) != n or h.hexdigest() != digest:
            print("WRONG", name)
            bad += 1
    print(f"verified {len(man)} files, {bad} problems")
    sys.exit(1 if bad else 0)


if __name__ == "__main__":
    cmd = sys.argv[1]
    if cmd == "make-zip":
        make_zip(sys.argv[2], int(sys.argv[3]), sys.argv[4])
    elif cmd == "make-tree":
        make_tree(sys.argv[2], int(sys.argv[3]), sys.argv[4])
    elif cmd == "verify":
        verify(sys.argv[2], sys.argv[3])
    else:
        sys.exit("unknown command")
