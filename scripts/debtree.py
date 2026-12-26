"""debtree.py LIST DIR: unpack the data of .deb files (debian.py fetch's
output) below DIR, without dpkg and without running their scripts."""
import io, lzma, os, sys, tarfile

for line in open(sys.argv[1]):
    path = line.split()[2]
    b, at = open(path, "rb").read(), 8
    while at < len(b):
        n, size = b[at:at + 16].decode().strip().rstrip("/"), int(b[at + 48:at + 58])
        if n.startswith("data.tar"):
            d = b[at + 60:at + 60 + size]
            if n not in ("data.tar.xz", "data.tar"):
                sys.exit(f"debtree: {path}: {n}")
            with tarfile.open(fileobj=io.BytesIO(lzma.decompress(d) if n.endswith(".xz") else d)) as t:
                for m in t:
                    if "/share/doc/" in m.name or "/share/man/" in m.name or "/share/locale/" in m.name:
                        continue
                    t.extract(m, sys.argv[2], filter="tar")
        at += 60 + size + size % 2
