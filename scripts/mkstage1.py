"""Finish the M07 stage-1 cpio: append BusyBox applet symlinks and /newroot
(Linux unpacks concatenated archives; Cookie's initramfs reader too)."""
import sys
out = sys.argv[1]
ino = [10000]
def entry(f, name, mode, data=b""):
    ino[0] += 1
    hdr = "070701" + "".join("%08x" % v for v in (ino[0], mode, 0, 0, 1, 0, len(data), 0, 0, 0, 0, len(name) + 1, 0))
    f.write(hdr.encode() + name.encode() + b"\0")
    f.write(b"\0" * ((4 - (110 + len(name) + 1) % 4) % 4))
    f.write(data)
    f.write(b"\0" * ((4 - len(data) % 4) % 4))
data = open(out, "rb").read()
end = data.rfind(b"070701")  # drop the trailer; a new one ends the archive
with open(out, "wb") as f:
    f.write(data[:end])
    entry(f, "newroot", 0o040755)
    entry(f, "lib", 0o040755)
    entry(f, "lib/modules", 0o040755)
    for a in ["sh", "mount", "mkdir", "switch_root", "insmod", "sleep", "uname", "echo", "cat"]:
        entry(f, "bin/" + a, 0o120777, b"busybox")
    entry(f, "TRAILER!!!", 0)
