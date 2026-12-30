"""m11.py OUT PART [ARG...]: what tests/m11/PART prints on Cookie and on Linux
6.12, both architectures (ARCH). Env: SMP, CPU, ACCEL, EDK2_CODE (x86-64),
BUILD, KINDS, TIMEOUT, MEM, KARGS (Cookie's). Exit 1 on a difference."""
import difflib, os, shutil, subprocess, sys, tempfile, threading
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import m10abi, refcache

AMD64 = m10abi.AMD64
MODS = {"tun": ["net/tun"], "ip6": ["net/tun"],
        "swap": ["virtio/virtio_mmio", "block/virtio_blk", "/lib/crc16", "/fs/mbcache", "/fs/jbd2/jbd2", "/fs/ext4/ext4", "/lib/libcrc32c", "/crypto/crc32c_generic"]}
if m10abi.AMD64:
    MODS["swap"].remove("virtio/virtio_mmio")  # what the reference kernel has as modules
CON = "ttyS0" if AMD64 else "ttyAMA0"


def parts(prog, words):
    R = m10abi.ROOT
    return ["f:" + prog, "f:" + R + "/scripts/m11.py", "f:" + R + "/scripts/m10abi.py", "f:" + m10abi.reference() + "/Image", " ".join(words),
            " ".join(os.environ.get(k, "") for k in ("ACCEL", "CPU", "MEM", "SMP"))]


def boot(kind, out, prog, words):
    if kind == "linux" and refcache.get("m11-" + os.path.basename(prog), parts(prog, words), out + "/linux.log"):
        print("linux: kept from an earlier run")
        return
    t = tempfile.mkdtemp(prefix="ck", dir="/tmp")
    accel = os.environ.get("ACCEL", "tcg" if AMD64 else "hvf")
    cpu = os.environ.get("CPU", "max" if AMD64 or accel == "tcg" else "host")
    args = [m10abi.QEMU] + (["-M", "q35,i8042=off", "-vga", "none"] if AMD64 else ["-M", "virt,gic-version=3", "-global", "virtio-mmio.force-legacy=false"])
    args += ["-cpu", cpu, "-accel", accel, "-m", os.environ.get("MEM", "1G"), "-smp", os.environ.get("SMP", "2"),
             "-display", "none", "-monitor", "none", "-serial", "stdio", "-no-reboot", "-nodefaults"]
    if kind == "linux":
        ref, have = m10abi.modules(MODS.get(os.path.basename(prog), []))
        subprocess.run([sys.executable, "-I", m10abi.ROOT + "/scripts/mkcpio.py", t + "/cpio", "/init=" + prog] +
                       ["/mods/%s.ko=%s" % (os.path.basename(m), p) for m, p in have.items()], check=True)
        args += ["-kernel", ref + "/Image", "-initrd", t + "/cpio", "-append", "console=%s rdinit=/init loglevel=1 -- %s" % (CON, " ".join(words))]
    else:
        os.makedirs(t + "/r/sbin")
        for d in "dev", "proc", "sys":
            os.mkdir(t + "/r/" + d)
        shutil.copy(prog, t + "/r/sbin/init")
        subprocess.run([m10abi.E2 + "/mke2fs", "-q", "-F", "-t", "ext4", "-d", t + "/r", t + "/root", "32M"], check=True)
        bus = "pci" if AMD64 else "device"
        args += ["-kernel", m10abi.BUILD + "/cookie-m00.img", "-append", "boot root=/dev/vda rootfstype=ext4 rw %s -- " % os.environ.get("KARGS", "") + " ".join(words),
                 "-drive", "file=%s/root,if=none,format=raw,id=d0" % t, "-device", "virtio-blk-%s,drive=d0" % bus, "-device", "virtio-rng-" + bus]
        if AMD64:
            args += ["-drive", "if=pflash,format=raw,readonly=on,file=" + os.environ["EDK2_CODE"]]
    if os.path.basename(prog) == "swap":  # an empty disk and one with a file system, and little memory
        for i, size in enumerate((700, 300)):
            with open("%s/swap%d" % (t, i), "wb") as f:
                f.truncate(size << 20)
        subprocess.run([m10abi.E2 + "/mke2fs", "-q", "-F", "-t", "ext4", "-b", "4096", t + "/swap1"], check=True)
        more = [a for i in (0, 1) for a in ("-drive", "file=%s/swap%d,if=none,format=raw,id=w%d" % (t, i, i), "-device", "virtio-blk-%s,drive=w%d" % ("pci" if AMD64 else "device", i))]
        args = args + more if AMD64 else args[:1] + more + args[1:]  # (the last virtio-mmio device is the first disk, on PCI the first)
        args[args.index("-m") + 1] = "512M"
    with open("%s/%s.log" % (out, kind), "w") as log:
        p = subprocess.Popen(args, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
        timer = threading.Timer(float(os.environ.get("TIMEOUT") or (600 if AMD64 and os.path.basename(prog) == "swap" else 120)), p.kill)
        timer.start()
        for line in iter(p.stdout.readline, b""):
            log.write(line.decode(errors="replace").replace("\r", ""))
            log.flush()
        p.wait()
        timer.cancel()
    shutil.rmtree(t)


def main():
    out, part = os.path.abspath(sys.argv[1]), sys.argv[2]
    os.makedirs(out, exist_ok=True)
    prog = os.path.join(out, part)
    subprocess.run(["go", "build", "-trimpath", "-buildvcs=false", "-o", prog, "./tests/m11/" + part], cwd=m10abi.ROOT, check=True,
                   env=dict(os.environ, GOOS="linux", GOARCH=m10abi.ARCH, CGO_ENABLED="0"))
    ts = [threading.Thread(target=boot, args=(k, out, prog, sys.argv[3:])) for k in os.environ.get("KINDS", "linux cookie").split()]
    [t.start() for t in ts]
    [t.join() for t in ts]
    logs = {k: m10abi.section("%s/%s.log" % (out, k)) if os.path.exists("%s/%s.log" % (out, k)) else None for k in ("linux", "cookie")}
    if None in logs.values():
        sys.exit("M11 %s: a run did not finish: %s" % (part, [k for k, v in logs.items() if v is None]))
    broken = [k for k, v in logs.items() if any("BROKEN" in l for l in v)]
    if broken:
        sys.exit("M11 %s: the test itself failed on %s" % (part, broken))
    diff = [l for l in difflib.unified_diff(logs["linux"], logs["cookie"], "linux", "cookie", lineterm="", n=0) if not l.startswith(("---", "+++"))]
    print("\n".join(diff))
    if len(logs["linux"]) >= 20 and not diff:  # (never a run in which chance spoke)
        refcache.put("m11-" + part, parts(prog, sys.argv[3:]), out + "/linux.log")
    print("M11 %s %s lines=%d differences=%d" % (m10abi.ARCH, part, len(logs["linux"]), len(diff)))
    sys.exit(bool(diff) or len(logs["linux"]) < 20)


if __name__ == "__main__":
    main()
