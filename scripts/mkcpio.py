"""Write a newc initramfs: /dev/console (c 5 1), /dev, and the given files
(dest=src, mode 0755). Pure Python, no root needed."""
import sys

def entry(out, name, mode, data=b"", rdev=(0, 0), ino=[1]):
    ino[0] += 1
    hdr = "070701" + "".join("%08x" % v for v in (
        ino[0], mode, 0, 0, 1, 0, len(data), 0, 0, rdev[0], rdev[1], len(name) + 1, 0))
    out.write(hdr.encode() + name.encode() + b"\0")
    out.write(b"\0" * ((4 - (110 + len(name) + 1) % 4) % 4))
    out.write(data)
    out.write(b"\0" * ((4 - len(data) % 4) % 4))

with open(sys.argv[1], "wb") as out:
    entry(out, "dev", 0o040755)
    entry(out, "dev/console", 0o020600, rdev=(5, 1))
    made = {"dev"}
    for a in sys.argv[2:]:
        dst, src = a.split("=", 1)
        parts = dst.strip("/").split("/")
        for i in range(1, len(parts)):  # parent directories first
            d = "/".join(parts[:i])
            if d not in made:
                made.add(d)
                entry(out, d, 0o040755)
        entry(out, dst.lstrip("/"), 0o100755, open(src, "rb").read())
    entry(out, "TRAILER!!!", 0)
