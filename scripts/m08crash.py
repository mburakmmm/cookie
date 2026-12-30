#!/usr/bin/env python3
"""The last words of a kernel that ends abnormally, kept in UEFI variables
(shim/crash.go). On EDK2, with the variables of one machine from start to start:
a kernel panic is read at the next start with its text, and deleting it works;
crash after crash fills no more than the limit; a Go panic of the kernel is kept;
a fault in the firmware on the way does not keep the machine from ending; an
orderly end leaves nothing. Usage: m08crash.py OUTDIR (ARCH, BUILD, CACHE,
EDK2_CODE, EDK2_VARS)."""
import os, re, shutil, subprocess, sys, tarfile, threading, time
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import m10abi

INIT = r"""#!/bin/sh
export PATH=/usr/bin:/bin:/sbin
mount -t proc proc /proc; mount -t sysfs sysfs /sys; mount -t devtmpfs dev /dev 2>/dev/null
V=/sys/firmware/efi/efivars; G=cfc8fc79-be2e-4ddc-97f0-9f98bfe298a0
mount -t efivarfs efivarfs $V
grep -q m08.fill /proc/cmdline && for i in 1 2 3 4 5 6 7 8 9 10 11 12 13 14; do printf '\007\000\000\000old' > $V/dump-type0-1-$i-1000000000-D-$G; done
echo "E kept $(ls $V | grep -c ^dump-type0-)"
echo "E names $(ls $V | grep ^dump-type0- | grep -vcE "^dump-type0-[1-8]-1-1[0-9]{9}-D-$G\$")"
i=9; while [ $i -gt 1 ]; do i=$((i-1)); for f in $V/dump-type0-$i-*; do [ -f $f ] && tail -c +5 $f | sed 's/^/T /'; done; done
grep -q m08.drop /proc/cmdline && { rm $V/dump-type0-*; echo "E drop $?"; }
grep -q m08.off /proc/cmdline && poweroff -f
echo "E bye"
exit 7
"""
CACHE = os.environ.get("CACHE") or os.path.join(m10abi.BUILD, "alpine")
MINI = [os.path.join(CACHE, n) for n in os.listdir(CACHE) if n.startswith("alpine-minirootfs")][0]
ARCH = os.environ.get("ARCH", "arm64")
OUT = sys.argv[1]
MACHINE = (["-M", "q35"] if ARCH == "amd64" else ["-M", "virt,gic-version=3,acpi=off"]) + ["-cpu", "max", "-m", "1G"]


def disk(programs=()):
    d = os.path.join(OUT, "root")
    shutil.rmtree(d, ignore_errors=True)
    with tarfile.open(MINI, "r:gz") as t:
        t.extractall(d, filter="tar")
    with open(d + "/sbin/first", "w") as f:
        f.write(INIT)
    os.chmod(d + "/sbin/first", 0o755)
    for f in programs:
        shutil.copy(f, d + "/sbin/")
    subprocess.run([m10abi.E2 + "/mke2fs", "-q", "-F", "-t", "ext4", "-E", "root_owner=0:0", "-d", d, OUT + "/root.img", "96M"], check=True)
    shutil.rmtree(d)


def boot(m, n, args):
    """one start of machine m, whose variables are OUT/m.fd"""
    fd, log = "%s/%s.fd" % (OUT, m), "%s/%s-%d.log" % (OUT, m, n)
    if not os.path.exists(fd):
        shutil.copy(os.environ["EDK2_VARS"], fd)
    cmd = [m10abi.QEMU] + MACHINE + ["-accel", os.environ.get("ACCEL", "tcg"), "-smp", "2", "-nic", "none", "-display", "none", "-monitor", "none", "-serial", "stdio", "-no-reboot",
                  "-kernel", m10abi.BUILD + "/cookie-m00.img", "-append", args,
                  "-drive", "file=%s/root.img,if=none,format=raw,id=d0,snapshot=on" % OUT, "-device", "virtio-blk-pci,drive=d0", "-device", "virtio-rng-pci",
                  "-drive", "if=pflash,format=raw,readonly=on,file=" + os.environ["EDK2_CODE"], "-drive", "if=pflash,format=raw,file=" + fd]
    p = subprocess.Popen(cmd, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
    late = []
    timer = threading.Timer(float(os.environ.get("TIMEOUT", "150")), lambda: (late.append(1), p.kill()))
    timer.start()
    text = p.stdout.read().decode(errors="replace").replace("\r", "")
    p.wait()
    timer.cancel()
    open(log, "w").write(text)
    got = dict(l[2:].split(" ", 1) if " " in l[2:] else (l[2:], "") for l in text.split("\n") if l.startswith("E "))
    return text, got, "\n".join(l[2:] for l in text.split("\n") if l.startswith("T ")), bool(late)


ROOT = "boot root=/dev/vda rootfstype=ext4 rw init=/sbin/first panic=-1"
bad = []


def want(what, ok, seen=""):
    if not ok:
        bad.append("%s (%s)" % (what, str(seen)[-200:]))


def panics():
    t, g, _, late = boot("panic", 1, ROOT)
    want("panic: nothing at first", g.get("kept") == "0", g)
    want("panic: says so", re.search(r"these last words are kept for the next start, parts=([1-8]) of \1\n", t) and not late, t)
    t, g, x, _ = boot("panic", 2, ROOT + " m08.drop")
    want("panic: names", g.get("names") == "0" and int(g.get("kept", 0)) > 0, g)
    want("panic: text", "Panic#1 Part1" in x and "Kernel panic - not syncing: Attempted to kill init!" in x and "[shim] EXIT code=" in x, x)
    want("panic: drop", g.get("drop") == "0", g)
    # That start ended with a panic too; this one ends in good order.
    boot("panic", 3, ROOT + " m08.drop m08.off")
    t, g, _, _ = boot("panic", 4, ROOT + " m08.off")
    want("panic: an orderly end leaves nothing", g.get("kept") == "0" and "last words" not in t, g)


def many():
    # 14 of an earlier time, and then those of the first end: enough.
    t, g, _, _ = boot("many", 1, ROOT + " m08.fill")
    want("many: written while there are few", g.get("kept") == "14" and "last words are kept" in t, g)
    t, g, _, _ = boot("many", 2, ROOT)
    want("many: stops", "no room to keep" in t and 16 <= int(g.get("kept", 0)) <= 22, g)
    _, h, _, _ = boot("many", 3, ROOT + " m08.off")
    want("many: no more than before", h.get("kept") == g.get("kept"), h)


def other():
    t, _, _, late = boot("go", 1, "panic")
    want("go: kept", "last words are kept" in t and not late, t)
    _, g, x, _ = boot("go", 2, ROOT + " m08.off")
    want("go: text", re.search(r"^(panic|fatal error): ", x, re.M) and "goroutine " in x, x)
    t, _, _, late = boot("fault", 1, "panic panic=-1 cookie.efi=nx")
    want("fault: the machine ends", "[shim] RESET" in t and "last words are kept" not in t and "fault" in t and not late, t)


if __name__ == "__main__":
    os.makedirs(OUT, exist_ok=True)
    disk()
    runs = [threading.Thread(target=f) for f in (panics, many, other)]
    for r in runs:
        r.start()
    for r in runs:
        r.join()
    for n in os.listdir(OUT):
        if n.endswith((".fd", ".img")):
            os.unlink(os.path.join(OUT, n))
    print("\n".join(bad) if bad else "M08 crash: the last words are there at the next start")
    sys.exit(bool(bad))
