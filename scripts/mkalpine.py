"""Compose the M07 root file system as one tar (ADR-0008): the pinned Alpine
minirootfs, the locked .apk files under /cookie/pkgs, the M07 tests and
binaries under /cookie. Everything added is owned by root with fixed
times. Usage: mkalpine.py OUT.tar MINIROOTFS.tar.gz DISKDIR BIN=SRC... -- APK..."""
import os
MACH = os.environ.get("MACH", "aarch64")
import io, os, sys, tarfile

out, mini, disk = sys.argv[1:4]
rest = sys.argv[4:]
sep = rest.index("--")
bins, apks = rest[:sep], rest[sep + 1:]
MTIME = 1797000000

def add(t, name, data=None, mode=0o644, typ=tarfile.REGTYPE):
    i = tarfile.TarInfo(name)
    i.uid = i.gid = 0
    i.uname = i.gname = "root"
    i.mtime = MTIME
    i.mode = mode
    i.type = typ
    if data is not None:
        i.size = len(data)
        t.addfile(i, io.BytesIO(data))
    else:
        t.addfile(i)

with tarfile.open(mini, "r:gz") as src, tarfile.open(out, "w", format=tarfile.GNU_FORMAT) as dst:
    for m in src.getmembers():
        dst.addfile(m, src.extractfile(m) if m.isfile() else None)
    repos = sorted({a.split("=", 1)[0] for a in apks})
    for d in ["cookie", "cookie/repo", "cookie/bin", "cookie/tests"] + \
             [f"cookie/repo/{r}" for r in repos] + [f"cookie/repo/{r}/{MACH}" for r in repos]:
        add(dst, "./" + d, mode=0o755, typ=tarfile.DIRTYPE)
    for root, dirs, files in os.walk(disk):
        rel = os.path.relpath(root, disk)
        for d in sorted(dirs):
            p = os.path.normpath(os.path.join(rel, d))
            if p not in ("cookie", "cookie/tests"):
                add(dst, "./" + p, mode=0o755, typ=tarfile.DIRTYPE)
        for f in sorted(files):
            p = os.path.normpath(os.path.join(rel, f))
            data = open(os.path.join(root, f), "rb").read()
            add(dst, "./" + p, data, 0o755 if f.endswith(".sh") or f == "stage2" else 0o644)
    for b in bins:
        name, srcp = b.split("=", 1)
        add(dst, "./cookie/bin/" + name, open(srcp, "rb").read(), 0o755)
    for a in apks:  # a local copy of the official repository (signed index + packages)
        r, p = a.split("=", 1)
        name = os.path.basename(p)
        if name.startswith("APKINDEX-"):
            name = "APKINDEX.tar.gz"
        add(dst, f"./cookie/repo/{r}/{MACH}/{name}", open(p, "rb").read(), 0o644)
