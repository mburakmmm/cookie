"""m11arch.py OUT [SCENARIO...]: the Arch Linux disk (scripts/mkarch.sh) on
Cookie and on Linux 6.12: the scenarios of tests/m11/arch/disk/tests, or with
INIT=systemd the distribution's own init. Compares what they print. Env: ARCH,
BUILD, EDK2_CODE (x86-64), SMP, MEM, ACCEL, CPU, KINDS, TIMEOUT."""
import difflib, os, re, subprocess, sys, tempfile, threading
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import m10abi, refcache

R, B, AMD64 = m10abi.ROOT, m10abi.BUILD, m10abi.AMD64
CON = "ttyS0" if AMD64 else "ttyAMA0"
SYSTEMD = os.environ.get("INIT") == "systemd"
FIRST = "/usr/lib/systemd/systemd" if SYSTEMD else "/cookie/stage2"  # process 1


def disk(path, only):
    """A copy of the installed disk with the scenarios on it."""
    if subprocess.run(["cp", "-c", B + "/arch/arch.img", path], stderr=subprocess.DEVNULL).returncode:
        subprocess.run(["cp", B + "/arch/arch.img", path], check=True)
    top, l = R + "/tests/m11/arch/disk", ["mkdir /cookie", "mkdir /cookie/tests", "mkdir /cookie/pk"]
    busy = subprocess.run(["bash", R + "/scripts/userland.sh"], check=True, capture_output=True, text=True, env=dict(os.environ, BUILD=B)).stdout.split()[-1] + "/bin/busybox.static"
    put = [(top + "/stage2", "/cookie/stage2", 0o755), (busy, "/cookie/busybox", 0o755)]
    put += [(f"{top}/tests/{f}", "/cookie/tests/" + f, 0o644) for f in sorted(os.listdir(top + "/tests"))]
    put += [(f"{B}/arch/more/{f}", "/cookie/pk/" + f, 0o644) for f in sorted(os.listdir(B + "/arch/more")) if ".pkg." in f]
    if SYSTEMD:
        for f in sorted(os.listdir(top + "/units")):
            put.append((f"{top}/units/{f}", "/etc/systemd/system/" + f, 0o644))
        put.append((top + "/systemd.sh", "/cookie/systemd.sh", 0o644))
        l += ["mkdir /etc/systemd/system/default.target.wants", "symlink /etc/systemd/system/default.target.wants/cookie.service /etc/systemd/system/cookie.service"]
    with tempfile.TemporaryDirectory() as t:
        if only:
            open(t + "/only", "w").write(" ".join(only))
            put.append((t + "/only", "/cookie/only", 0o644))
        for a, b, mode in put:
            l += [f"write {a} {b}", f"sif {b} mode 0100{mode:o}"]
        open(t + "/cmds", "w").write("\n".join(l) + "\n")
        r = subprocess.run([m10abi.E2 + "/debugfs", "-w", "-f", t + "/cmds", path], capture_output=True, text=True)
        bad = [x for x in r.stderr.splitlines() if not x.startswith("debugfs ")]
        if bad:
            sys.exit("m11arch: " + "\n".join(bad))


def parts(only):
    return ["f:" + R + "/tests/m11/arch", "f:" + R + "/scripts/m11arch.py", "f:" + B + "/linux-ref/Image", "s:" + B + "/arch/arch.img", " ".join(only),
            " ".join(os.environ.get(k, "") for k in ("ACCEL", "CPU", "MEM", "SMP", "INIT", "NET", "KARGS"))] + ["s:%s/arch/more/%s" % (B, f) for f in sorted(os.listdir(B + "/arch/more"))]


def boot(kind, out, only, drop=os.unlink):
    if kind == "linux" and refcache.get("arch", parts(only), f"{out}/linux.log"):
        print("linux: kept from an earlier run")
        return
    img = f"{out}/{kind}.img"
    disk(img, only)
    accel = os.environ.get("ACCEL", "tcg" if AMD64 else "hvf")
    cpu = os.environ.get("CPU", "max" if AMD64 or accel == "tcg" else "host")
    bus = "pci" if AMD64 else "device"
    init = FIRST
    args = [m10abi.QEMU] + (["-M", "q35,i8042=off", "-vga", "none"] if AMD64 else ["-M", "virt,gic-version=3", "-global", "virtio-mmio.force-legacy=false"])
    args += ["-cpu", cpu, "-accel", accel, "-m", os.environ.get("MEM", "2G"), "-smp", os.environ.get("SMP", "4"),
             "-display", "none", "-monitor", "none", "-serial", "stdio", "-no-reboot", "-nodefaults",
             "-drive", f"file={img},if=none,format=raw,id=d0,cache=writeback", "-device", f"virtio-blk-{bus},drive=d0", "-device", "virtio-rng-" + bus,
             "-netdev", "user,id=n0,net=10.0.2.0/24,restrict=" + ("off" if os.environ.get("NET") else "on"), "-device", f"virtio-net-{bus},netdev=n0,mac=52:54:00:12:34:56"]
    if kind == "linux":
        ref, cpio = B + "/linux-ref", f"{out}/linux.cpio"
        S = subprocess.run(["bash", R + "/scripts/userland.sh"], check=True, capture_output=True, text=True, env=dict(os.environ, BUILD=B)).stdout.split()[-1]
        subprocess.run([sys.executable, "-I", R + "/scripts/mkcpio.py", cpio, "/init=" + R + "/tests/m11/arch/initramfs", "/bin/busybox=" + S + "/bin/busybox.static"]
                       + [f"/mods/{m}={ref}/mods/{m}" for m in os.listdir(ref + "/mods")], check=True)
        args += ["-kernel", ref + "/Image", "-initrd", cpio, "-append", f"console={CON} rdinit=/init quiet go={init} " + os.environ.get("KARGS", "")]
    else:
        args += ["-kernel", B + "/cookie-m00.img", "-append", f"boot root=/dev/vda rootfstype=ext4 rw init={init} " + os.environ.get("KARGS", "")]
        if AMD64:
            args += ["-drive", "if=pflash,format=raw,readonly=on,file=" + os.environ["EDK2_CODE"]]
    with open(f"{out}/{kind}.log", "w") as log:
        p = subprocess.Popen(args, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
        timer = threading.Timer(float(os.environ.get("TIMEOUT", "600")), p.kill)
        timer.start()
        for line in iter(p.stdout.readline, b""):
            log.write(line.decode(errors="replace").replace("\r", ""))
            log.flush()
        p.wait()
        timer.cancel()
    with open(f"{out}/{kind}.fsck", "w") as f:
        if subprocess.run([m10abi.E2 + "/e2fsck", "-fn", img], stdout=f, stderr=subprocess.STDOUT).returncode:
            print(f"m11arch: {kind}: e2fsck reports errors")
    drop(img)


def main():
    out, only = os.path.abspath(sys.argv[1]), sys.argv[2:]
    os.makedirs(out, exist_ok=True)
    kinds = os.environ.get("KINDS", "linux cookie").split()
    ts = [threading.Thread(target=boot, args=(k, out, only)) for k in kinds]
    [t.start() for t in ts]
    [t.join() for t in ts]
    logs = {k: m10abi.section(f"{out}/{k}.log") if os.path.exists(f"{out}/{k}.log") else None for k in ("linux", "cookie")}
    if None in logs.values():
        sys.exit(f"M11 arch: did not finish: {[k for k, v in logs.items() if v is None]}")
    logs = {k: [l for l in v if not l.startswith("[time]")] for k, v in logs.items()}
    diff = [l for l in difflib.unified_diff(logs["linux"], logs["cookie"], "linux", "cookie", lineterm="", n=0) if not l.startswith(("---", "+++"))]
    print("\n".join(diff))
    # What ran and did not work is no agreement.
    bad = [f"{k}: {l}" for k, v in logs.items() for l in v if re.search(r"== STATUS .* status=(?!0$)", l)]
    if not SYSTEMD:
        ran = [l.split("== STATUS ")[1].split()[0] for l in logs["linux"] if "== STATUS " in l]
        want = sorted(f for f in os.listdir(R + "/tests/m11/arch/disk/tests") if not only or f.split("-")[0] in only)
        if ran != want:
            bad.append(f"ran {ran}, not {want}")
    if bad:
        sys.exit("M11 arch BROKEN: " + "; ".join(bad))
    if not diff:
        refcache.put("arch", parts(only), f"{out}/linux.log")
    print(f"M11 {m10abi.ARCH} arch lines={len(logs['linux'])} differences={len(diff)}")
    sys.exit(bool(diff) or len(logs["linux"]) < 20)


if __name__ == "__main__":
    main()
