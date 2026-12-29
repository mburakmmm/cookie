"""m10abi.py OUT [cookie|linux]...: the display and input ABI test
(tests/m10/abi) on Cookie and on Linux 6.12 with a screen, keyboard, mouse
and tablet; sends the input it asks for, takes the screen shots, compares
lines and pixels. Env: ACCEL, CPU, SMP, QEMU, BUILD, ARCH, BUS=pci (Cookie's devices on PCI). "screen" is Cookie on the framebuffer
of the firmware instead of virtio-gpu (x86-64). Exit 1 on a difference."""
import hashlib, os, re, shutil, subprocess, sys, tempfile, threading, time
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))  # (not run with -I: qmp.py is beside it)
import qmp

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
ARCH = os.environ.get("ARCH", "arm64")
AMD64 = ARCH == "amd64"
BUILD = os.environ.get("BUILD") or os.path.join(ROOT, "build", *(["amd64"] if AMD64 else []))
QEMU = os.environ.get("QEMU") or ("qemu-system-x86_64" if AMD64 else "qemu-system-aarch64")
E2 = os.environ.get("E2FSPROGS", "/opt/homebrew/opt/e2fsprogs/sbin")
DEB = "https://deb.debian.org/debian/pool/main/l/linux/linux-image-6.12.107+deb13-%s-unsigned_6.12.107-1_%s.deb" % (ARCH, ARCH)
SHA = {"arm64": "2f986ade1a1336423adf2316ea89c3525dd4c05a646b2141626490ca2f388339",
       "amd64": "7d13cd82a1d377e40826c313f5dbbdb2edf1b48c713a375e4cfe5e207749cb4e"}[ARCH]
MODS = ["virtio/virtio_mmio", "virtio/virtio_dma_buf", "gpu/drm/drm", "gpu/drm/drm_kms_helper", "gpu/drm/drm_shmem_helper",
        "gpu/drm/virtio/virtio-gpu", "virtio/virtio_input", "input/evdev", "block/virtio_blk"]
if AMD64:  # no virtio-mmio there
    MODS.remove("virtio/virtio_mmio")
DEVICES = ["-device", "virtio-rng-device", "-device", "virtio-gpu-device,xres=1280,yres=800", "-device", "virtio-keyboard-device", "-device", "virtio-mouse-device", "-device", "virtio-tablet-device", "-device", "virtio-multitouch-device"]


def reference():
    ref = os.path.join(BUILD, "linux-ref-full")
    os.makedirs(ref + "/mods", exist_ok=True)
    if not os.path.exists(ref + "/Image") or len(os.listdir(ref + "/mods")) < len(MODS):
        if not os.path.exists(ref + "/k.deb"):
            subprocess.run(["curl", "-sSfL", "-o", ref + "/k.part", DEB], check=True)
            os.rename(ref + "/k.part", ref + "/k.deb")
        if hashlib.sha256(open(ref + "/k.deb", "rb").read()).hexdigest() != SHA:
            sys.exit("m10abi: the kernel package has the wrong hash")
        subprocess.run(["ar", "x", "k.deb", "data.tar.xz"], cwd=ref, check=True)
        want = ["./usr/lib/modules/6.12.107+deb13-%s/kernel/drivers/%s.ko.xz" % (ARCH, m) for m in MODS]
        subprocess.run(["tar", "-xf", "data.tar.xz", "./boot/vmlinuz-6.12.107+deb13-" + ARCH] + want, cwd=ref, check=True)
        shutil.move(ref + "/boot/vmlinuz-6.12.107+deb13-" + ARCH, ref + "/Image")
        for m, p in zip(MODS, want):
            with open("%s/mods/%s.ko" % (ref, os.path.basename(m)), "wb") as f:
                subprocess.run(["xz", "-dc", os.path.join(ref, p)], stdout=f, check=True)
        os.unlink(ref + "/data.tar.xz")
    return ref


def touch(q):
    """Two fingers: down one after the other, one moves, both leave."""
    ev = lambda kind, slot, **v: {"type": "mtt", "data": dict({"type": kind, "slot": slot, "tracking-id": 40 + slot, "axis": "x", "value": 0}, **v)}
    at = lambda slot, x, y: [ev("data", slot, axis="x", value=x), ev("data", slot, axis="y", value=y)]
    q.events(ev("begin", 0), *at(0, 1000, 2000))
    q.events(ev("begin", 1), *at(1, 1000, 2000))
    q.events(ev("update", 0), *at(0, 1000, 2000), ev("update", 1), *at(1, 1500, 2000))
    q.events(ev("update", 1), *at(1, 1500, 2000))  # nothing new
    q.events(ev("end", 0))
    q.events(ev("begin", 3), *at(3, 9, 9))


def boot(kind, out, prog):
    sock = tempfile.mkdtemp(prefix="ck", dir="/tmp") + "/q"
    accel = os.environ.get("ACCEL", "tcg")
    pci = AMD64 or kind != "linux" and os.environ.get("BUS") == "pci"
    # (without the PC's own keyboard controller and display)
    machine = ["-M", "q35,i8042=off", "-vga", "none", "-cpu", os.environ.get("CPU", "max")] if AMD64 else ["-M", "virt,gic-version=3", "-cpu", os.environ.get("CPU", "cortex-a72"), "-global", "virtio-mmio.force-legacy=false"]
    args = [QEMU] + machine + [ "-accel", accel, "-m", "1G", "-smp", os.environ.get("SMP", "2"),
            "-nic", "none", "-display", "none", "-monitor", "none", "-serial", "stdio", "-no-reboot", "-qmp", "unix:%s,server=on,wait=off" % sock]
    if kind == "linux":
        ref = reference()
        order = os.path.join(out, "order")
        open(order, "w").write("\n".join(os.path.basename(m) + ".ko" for m in MODS))
        cpio = os.path.join(out, "linux.cpio")
        subprocess.run([sys.executable, "-I", ROOT + "/scripts/mkcpio.py", cpio, "/init=" + prog, "/mods/order=" + order] +
                       ["/mods/%s.ko=%s/mods/%s.ko" % (n, ref, n) for n in map(os.path.basename, MODS)], check=True)
        args += ["-kernel", ref + "/Image", "-initrd", cpio, "-append", "console=%s rdinit=/init quiet" % ("ttyS0" if AMD64 else "ttyAMA0")]
    else:
        with tempfile.TemporaryDirectory() as d:
            for n in ("dev", "proc", "sbin"):
                os.mkdir(d + "/" + n)
            shutil.copy(prog, d + "/sbin/init")
            disk = os.path.join(out, kind + ".img")
            subprocess.run([E2 + "/mke2fs", "-q", "-F", "-t", "ext4", "-E", "root_owner=0:0", "-d", d, disk, "32M"], check=True)
        args += ["-kernel", BUILD + "/cookie-m00.img", "-append", "boot root=/dev/vda rootfstype=ext4 rw",
                 "-drive", "file=%s,if=none,format=raw,id=d0" % disk, "-device", "virtio-blk-device,drive=d0"]
    scratch = os.path.join(out, kind + "-scratch.img")
    with open(scratch, "wb") as f:
        f.truncate((16 << 20) + 512)
    second = ["-drive", "file=%s,if=none,format=raw,id=s0" % scratch, "-device", "virtio-blk-device,drive=s0"]
    args = args + second if pci else args[:1] + second + args[1:]  # (the last virtio-mmio device is the first disk, on PCI the first)
    log = open(os.path.join(out, kind + ".log"), "w")
    args += DEVICES
    if kind == "screen":
        i = args.index("-vga"); del args[i:i + 2]
        args[args.index("virtio-gpu-device,xres=1280,yres=800")] = "VGA"
    if AMD64 and kind != "linux":
        args += ["-drive", "if=pflash,format=raw,readonly=on,file=" + os.environ["EDK2_CODE"]]
    if pci:
        args = [re.sub("^(virtio-[a-z]+)-device", r"\1-pci", a) for a in args]
    p = subprocess.Popen(args, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
    timer = threading.Timer(float(os.environ.get("TIMEOUT", "180")), p.kill)
    timer.start()
    q = qmp.QMP(sock)
    for line in iter(p.stdout.readline, b""):
        line = line.decode(errors="replace").replace("\r", "")
        log.write(line)
        log.flush()
        try:
            if m := re.match(r"SCREEN (\w+)", line):
                time.sleep(0.3)
                q.shot("%s/%s-%s.png" % (out, kind, m[1]))
            elif m := re.match(r"(INPUT|GRABBED) .*(Keyboard|Mouse|Tablet|MultiTouch|Multitouch)", line):
                time.sleep(0.2)
                if m[2] == "Keyboard":
                    q.key("a")
                    if m[1] == "INPUT":
                        q.key("shift", "b", hold=0.9)
                        q.key("ret")
                elif m[2] == "Mouse":
                    q.events({"type": "rel", "data": {"axis": "x", "value": 5}}, {"type": "rel", "data": {"axis": "y", "value": -7}})
                elif m[2] != "Tablet":
                    touch(q)
                else:
                    q.move(400, 300, 1280, 800)
                    q.move(640, 300, 1280, 800)
                    q.move(640, 301, 1280, 800)
        except (OSError, EOFError, RuntimeError) as e:
            log.write("qmp: %s\n" % e)
    p.wait()
    timer.cancel()
    shutil.rmtree(os.path.dirname(sock))
    os.unlink(scratch)
    if kind != "linux":
        os.unlink(disk)


def modules(mods):
    """The reference kernel and these modules of it: (directory, {name: file})."""
    ref = reference()
    have = {m: "%s/mods/%s.ko" % (ref, os.path.basename(m)) for m in mods}
    missing = [m for m, p in have.items() if not os.path.exists(p)]
    if missing:
        want = ["./usr/lib/modules/6.12.107+deb13-%s/kernel/%s.ko.xz" % (ARCH, m[1:] if m[0] == "/" else "drivers/" + m) for m in missing]
        with tempfile.TemporaryDirectory() as d:
            subprocess.run(["ar", "x", ref + "/k.deb", "data.tar.xz"], cwd=d, check=True)
            subprocess.run(["tar", "-xf", "data.tar.xz"] + want, cwd=d, check=True)
            for m, p in zip(missing, want):
                part = "%s.%d-%d" % (have[m], os.getpid(), threading.get_ident())  # (others may do the same at the same time)
                with open(part, "wb") as f:
                    subprocess.run(["xz", "-dc", os.path.join(d, p)], stdout=f, check=True)
                os.rename(part, have[m])
    return ref, have


def section(path):
    t = open(path).read()
    if "== START" not in t or "== END" not in t:
        return None
    return [l for l in t[t.index("== START"):t.index("== END")].split("\n") if not re.match(r"^\[(shim|linux|virtio)\]|^\[ *\d+\.\d+\]|^qmp:|^COOKIE", l)]


# What the firmware's screen says differently from virtio-gpu.
SCREEN = {"version ok virtio_gpu": "version ok simpledrm",
          "connector ok encoders 1 modes>0 true type 15 1 status 1": "connector ok encoders 1 modes>0 true type 0 1 status 1",
          "encoder ok type 5 possible 1": "encoder ok type 0 possible 1"}


def main():
    out = os.path.abspath(sys.argv[1])
    kinds = sys.argv[2:] or ["cookie", "linux"]
    os.makedirs(out, exist_ok=True)
    prog = os.path.join(out, "abi")
    subprocess.run(["go", "build", "-trimpath", "-o", prog, "./tests/m10/abi"], cwd=ROOT, check=True, env=dict(os.environ, GOOS="linux", GOARCH=ARCH, CGO_ENABLED="0"))
    ts = [threading.Thread(target=boot, args=(k, out, prog)) for k in kinds]
    [t.start() for t in ts]
    [t.join() for t in ts]
    logs = {k: section("%s/%s.log" % (out, k)) for k in ("cookie", "linux", "screen") if k in kinds and os.path.exists("%s/%s.log" % (out, k))}
    if None in logs.values() or len(logs) < max(2, len(kinds)) or "linux" not in logs:
        sys.exit("m10abi: a run is missing or did not finish")
    import difflib
    diff, shots = [], 0
    for k in kinds:
        if k == "linux":
            continue
        want = [SCREEN.get(l, l) for l in logs["linux"]] if k == "screen" else logs["linux"]
        diff += [l for l in difflib.unified_diff(want, logs[k], "linux", k, lineterm="", n=0) if not l.startswith(("---", "+++"))]
        for s in ("gradient", "plain", "box"):
            a, b = (qmp.png("%s/%s-%s.png" % (out, n, s)) for n in (k, "linux"))
            shots += a == b
            if a != b:
                diff.append("%s: screen shot %s differs" % (k, s))
    open(out + "/diff.txt", "w").write("\n".join(diff) + "\n")
    print("\n".join(diff[:60]))
    print("DIFF-LINUX compared_lines=%d screens=%d differences=%d" % (len(logs["linux"]), shots, len(diff)))
    sys.exit(bool(diff))


if __name__ == "__main__":
    main()
