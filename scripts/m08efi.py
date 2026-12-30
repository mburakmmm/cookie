#!/usr/bin/env python3
"""UEFI variables on firmware that is not as good as EDK2 (x86-64): without a
memory attributes table (cookie.efi=nomat), and with a fault in the first
runtime service (cookie.efi=nx: no firmware code may be executed). The first
must work as usual; after the second the machine goes on without variables,
and dmesg says why. Usage: m08efi.py OUTDIR (ARCH, BUILD, CACHE, EDK2_CODE, EDK2_VARS, SMP)."""
import os, shutil, subprocess, sys, tarfile, tempfile, threading
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import m10abi

INIT = r"""#!/bin/sh
export PATH=/usr/bin:/bin:/sbin
mount -t proc proc /proc; mount -t sysfs sysfs /sys; mount -t devtmpfs dev /dev 2>/dev/null
V=/sys/firmware/efi/efivars; G=8be4df61-93ca-11d2-aa0d-00e098032b8c; O=6b6f6f63-6965-4d30-3800-0000000000aa
mount -t efivarfs efivarfs $V; echo "E mount $?"
echo "E many $([ $(ls $V | wc -l) -gt 10 ] && echo yes || echo no)"
echo "E order $(od -An -tx1 $V/BootOrder-$G 2>/dev/null | wc -w | tr -d ' ' | sed 's/^[1-9].*/there/')"
printf '\007\000\000\000cookie' > $V/CookieTest-$O; echo "E write $?"
echo "E read $(tail -c 6 $V/CookieTest-$O 2>/dev/null)"
umount $V; mount -t efivarfs efivarfs $V; echo "E again $(ls $V | grep -c CookieTest)"
dmesg | sed -n 's/.*\[efi\] /E dmesg /p' | sed 's/0x[0-9a-f]*/X/g'
echo "E alive $(cat /proc/version | cut -c1-13)"
poweroff -f
"""
WORKS = ["mount 0", "many yes", "order there", "write 0", "read cookie", "again 1", "alive Linux version"]
FAULT = ["mount 0", "many no", "order 0", "write 1", "read", "again 0",
         "dmesg no more UEFI variables: the firmware faulted (exception 14 at X, address X)", "alive Linux version"]
CASES = {"table": ("", WORKS), "nomat": ("cookie.efi=nomat", WORKS), "fault": ("cookie.efi=nx", FAULT)}

CACHE = os.environ.get("CACHE") or os.path.join(m10abi.BUILD, "alpine")
MINI = [os.path.join(CACHE, n) for n in os.listdir(CACHE) if n.startswith("alpine-minirootfs")][0]


def boot(name, out, res):
    base = os.path.join(out, name)
    with tempfile.TemporaryDirectory() as d:
        with tarfile.open(MINI, "r:gz") as t:
            t.extractall(d, filter="tar")
        with open(d + "/sbin/first", "w") as f:
            f.write(INIT)
        os.chmod(d + "/sbin/first", 0o755)
        subprocess.run([m10abi.E2 + "/mke2fs", "-q", "-F", "-t", "ext4", "-E", "root_owner=0:0", "-d", d, base + ".img", "96M"], check=True)
    shutil.copy(os.environ["EDK2_VARS"], base + ".fd")
    args = [m10abi.QEMU, "-M", "q35", "-cpu", "max", "-accel", "tcg", "-m", "1G", "-smp", os.environ.get("SMP", "2"), "-nic", "none", "-display", "none",
            "-monitor", "none", "-serial", "stdio", "-no-reboot", "-kernel", m10abi.BUILD + "/cookie-m00.img",
            "-append", ("boot root=/dev/vda rootfstype=ext4 rw init=/sbin/first " + CASES[name][0]).strip(),
            "-drive", "file=%s.img,if=none,format=raw,id=d0" % base, "-device", "virtio-blk-pci,drive=d0", "-device", "virtio-rng-pci",
            "-drive", "if=pflash,format=raw,readonly=on,file=" + os.environ["EDK2_CODE"], "-drive", "if=pflash,format=raw,file=" + base + ".fd"]
    with open(base + ".log", "w") as log:
        p = subprocess.Popen(args, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
        timer = threading.Timer(float(os.environ.get("TIMEOUT", "120")), p.kill)
        timer.start()
        text = p.stdout.read().decode(errors="replace").replace("\r", "")
        p.wait()
        timer.cancel()
        log.write(text)
    for e in (".img", ".fd"):
        os.unlink(base + e)
    got = [l[2:].strip() for l in text.split("\n") if l.startswith("E ")]
    want = CASES[name][1]
    res[name] = [] if got == want else ["%s: got %s, want %s" % (name, got, want)]


if __name__ == "__main__":
    out = sys.argv[1]
    os.makedirs(out, exist_ok=True)
    res = {}
    runs = [threading.Thread(target=boot, args=(n, out, res)) for n in CASES]
    for r in runs:
        r.start()
    for r in runs:
        r.join()
    bad = [b for n in CASES for b in res.get(n, [n + ": no result"])]
    print("\n".join(bad) if bad else "M08 efi: 3 kinds of firmware as expected")
    sys.exit(bool(bad))
