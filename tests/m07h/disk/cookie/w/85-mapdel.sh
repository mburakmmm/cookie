#!/bin/sh
# A mapping keeps its file alive (Linux): a 1 MiB file on the ext2 root is
# mapped, closed and unlinked, then every page is read through the mapping
# (none was touched before the unlink); after munmap its blocks come back.
python3 - <<'PY'
import hashlib, mmap, os
p = "/root/mapdel.bin"
data = bytes(range(256)) * 4096
with open(p, "wb") as f:
    f.write(data); f.flush(); os.fsync(f.fileno())
os.sync()
f = open(p, "rb")
m = mmap.mmap(f.fileno(), 0, prot=mmap.PROT_READ)
f.close()
os.unlink(p)
os.sync()
mapped = os.statvfs("/").f_bfree
ok = hashlib.sha256(m[:]).digest() == hashlib.sha256(data).digest()
print("deleted mapping intact:", ok)
m.close()
os.sync()
back = os.statvfs("/").f_bfree - mapped
print("blocks back after munmap:", back >= 200)
PY
