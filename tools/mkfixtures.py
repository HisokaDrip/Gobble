"""Builds the small zip fixtures used by internal/zipr tests.

    python3 tools/mkfixtures.py internal/zipr/testdata
"""
import os, sys, random, zipfile
import pyzipper

out = sys.argv[1]
os.makedirs(out, exist_ok=True)
rng = random.Random(7)
text = ("Gobble eats the archive while it extracts. " * 400).encode()
noise = bytes(rng.getrandbits(8) for _ in range(70000))
files = {
    "readme.txt": text,
    "data/noise.bin": noise,
    "data/empty.txt": b"",
    "unicode/café ☕.txt": "naïve résumé".encode(),
}

def write(name, compression, **kw):
    with zipfile.ZipFile(os.path.join(out, name), "w", compression=compression, **kw) as z:
        z.writestr("data/", b"")
        for k, v in files.items():
            z.writestr(k, v)

write("store.zip", zipfile.ZIP_STORED)
write("deflate.zip", zipfile.ZIP_DEFLATED)
write("bzip2.zip", zipfile.ZIP_BZIP2)
write("lzma.zip", zipfile.ZIP_LZMA)

# zip64 records forced on
with zipfile.ZipFile(os.path.join(out, "zip64.zip"), "w", zipfile.ZIP_DEFLATED) as z:
    for k, v in files.items():
        with z.open(k, "w", force_zip64=True) as f:
            f.write(v)

z = pyzipper.AESZipFile(os.path.join(out, "aes256.zip"), "w", compression=pyzipper.ZIP_DEFLATED, encryption=pyzipper.WZ_AES)
z.setencryption(pyzipper.WZ_AES, nbits=256)
z.setpassword(b"goat")
for k, v in files.items():
    z.writestr(k, v)
z.close()

# Traditional ZipCrypto via Info-ZIP: one normal entry and one streamed entry
# (streamed = data descriptor, which changes the password check byte).
import subprocess, tempfile
with tempfile.TemporaryDirectory() as d:
    with open(os.path.join(d, "secret.txt"), "wb") as f:
        f.write(text)
    zc = os.path.abspath(os.path.join(out, "zipcrypto.zip"))
    if os.path.exists(zc):
        os.remove(zc)
    subprocess.run(["zip", "-q", "-P", "goat", zc, "secret.txt"], cwd=d, check=True)
    subprocess.run(["zip", "-q", "-P", "goat", zc, "-"], input=noise, cwd=d, check=True)

# prepended junk (like a self-extractor stub)
with open(os.path.join(out, "deflate.zip"), "rb") as f:
    body = f.read()
with open(os.path.join(out, "prefixed.zip"), "wb") as f:
    f.write(b"MZ" + b"\0" * 1000)
    f.write(body)
