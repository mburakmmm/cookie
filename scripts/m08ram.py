#!/usr/bin/env python3
"""Memory in several pieces (shim/ram.go): a machine whose memory lies half
below and half above 4 GiB has all of it, and what programs keep in it stays
right: one that holds far more than the largest piece gives it back unchanged, and the
memory is there again when it is gone. arm64: the pieces that EDK2 leaves
beside the first. Usage: m08ram.py OUTDIR (ARCH, BUILD, CACHE, EDK2_CODE)."""
import os, re, subprocess, sys
sys.argv[1:] = sys.argv[1:] or ["."]
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import m10abi, m08crash
from m08crash import ARCH, OUT, want, bad

m08crash.INIT = r"""#!/bin/sh
export PATH=/usr/bin:/bin:/sbin
mount -t proc proc /proc; mount -t sysfs sysfs /sys; mount -t devtmpfs dev /dev 2>/dev/null
kb() { sed -n "s/^$1: *\([0-9]*\) kB/\1/p" /proc/meminfo; }
echo "E total $(kb MemTotal)"; free=$(kb MemFree); echo "E free $free"
n=$(( $(kb MemTotal) * 65 / 100 / 1024 )) # (a process may have three quarters)
echo "E filled $n"; ramfill $n
sleep 1; echo "E again $(kb MemFree)"
poweroff -f
"""
SIZE = 768

if __name__ == "__main__":
    os.makedirs(OUT, exist_ok=True)
    subprocess.run(["go", "build", "-trimpath", "-o", OUT + "/ramfill", "./tests/m08/ramfill"], check=True, cwd=os.path.dirname(os.path.dirname(os.path.abspath(__file__))),
                   env=dict(os.environ, GOOS="linux", GOARCH=ARCH, CGO_ENABLED="0"))
    m08crash.disk([OUT + "/ramfill"])
    m08crash.MACHINE = ["-M", "q35,max-ram-below-4g=256M", "-cpu", os.environ.get("CPU", "max"), "-m", "%dM" % SIZE] if ARCH == "amd64" else ["-M", "virt,gic-version=3,acpi=off", "-cpu", os.environ.get("CPU", "max"), "-m", "%dM" % SIZE]
    t, g, _, late = m08crash.boot("ram", 1, m08crash.ROOT)
    n = {k: int(v or 0) for k, v in g.items()}
    want("it ends", not late and "POWEROFF" in t, t)
    m = re.search(r"pieces beside the first=(\d+)", t)
    want("pieces", m and int(m[1]) >= 1, t[:3000])
    want("nearly all of it", n.get("total", 0) > (SIZE - 130) * 1024, g)
    want("filled", n.get("filled", 0) >= 400, g)
    want("really held", n.get("left", 1 << 30) < n.get("free", 0) - 400000, g)
    want("the same everywhere", n.get("same") == n.get("filled"), g)
    want("free again", n.get("again", 0) > n.get("free", 0) - 60000, g)
    os.unlink(OUT + "/root.img"), os.unlink(OUT + "/ram.fd"), os.unlink(OUT + "/ramfill")
    print("\n".join(bad) if bad else "M08 memory: all pieces are used, %d of %d MiB; %d MiB kept by one program" % (n["total"] >> 10, SIZE, n["same"]))
    sys.exit(bool(bad))
