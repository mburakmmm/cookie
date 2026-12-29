"""m115ts.py OUT A B: two machines on a cable (each "cookie" or "linux"), the
unmodified programs of Tailscale and Headscale (scripts/fetch-tailscale.sh) on
them: tests/m11/tailscale/init.sh. Env: ARCH, BUILD, EDK2_CODE (x86-64), ACCEL,
SMP, TIMEOUT, KARGS."""
import os, re, socket, subprocess, sys, tempfile, threading
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import m10abi

R, B, AMD64 = m10abi.ROOT, m10abi.BUILD, m10abi.AMD64
CON = "ttyS0" if AMD64 else "ttyAMA0"


def disk(path):
    busy = subprocess.run(["bash", R + "/scripts/userland.sh"], check=True, capture_output=True, text=True, env=dict(os.environ, BUILD=B)).stdout.split()[-1] + "/bin/busybox.static"
    ts, web = B + "/tailscale", path + ".web"
    subprocess.run(["go", "build", "-trimpath", "-o", web, "./tests/m11/tailscale/web"], cwd=R, check=True, env=dict(os.environ, GOOS="linux", GOARCH=m10abi.ARCH, CGO_ENABLED="0"))
    subprocess.run(["truncate", "-s", "512M", path], check=True)
    subprocess.run([m10abi.E2 + "/mke2fs", "-q", "-F", "-t", "ext4", path], check=True)
    l = []
    for d in "bin", "proc", "sys", "dev", "run", "tmp", "root", "etc", "var", "var/lib":
        l.append("mkdir /" + d)
    for a, b in ((R + "/tests/m11/tailscale/init.sh", "/init"), (busy, "/busybox"), (web, "/bin/web")) + tuple((f"{ts}/{n}", "/bin/" + n) for n in ("tailscale", "tailscaled", "headscale")):
        l += [f"write {a} {b}", f"sif {b} mode 0100755"]
    r = subprocess.run([m10abi.E2 + "/debugfs", "-w", "-f", "-", path], input="\n".join(l) + "\n", capture_output=True, text=True)
    bad = [x for x in r.stderr.splitlines() if not x.startswith("debugfs ")]
    os.unlink(web)
    if bad:
        sys.exit("m115ts: " + "\n".join(bad))


def tun(ref):
    """The reference kernel's module for /dev/net/tun."""
    path = ref + "/tun.ko"
    if not os.path.exists(path):
        with tempfile.TemporaryDirectory() as d:
            subprocess.run(["ar", "x", os.path.realpath(ref) + "/k.deb", "data.tar.xz"], cwd=d, check=True)
            subprocess.run(["tar", "-xf", "data.tar.xz", f"./usr/lib/modules/6.12.107+deb13-cloud-{m10abi.ARCH}/kernel/drivers/net/tun.ko.xz"], cwd=d, check=True)
            part = f"{path}.{os.getpid()}-{threading.get_ident()}"
            with open(part, "wb") as f:
                subprocess.run(["xz", "-dc", f"{d}/usr/lib/modules/6.12.107+deb13-cloud-{m10abi.ARCH}/kernel/drivers/net/tun.ko.xz"], stdout=f, check=True)
            os.rename(part, path)
    return path


def boot(out, who, kind, port):
    img, name = f"{out}/{who}.img", f"{out}/{who}-{kind}"
    disk(img)
    accel = os.environ.get("ACCEL", "tcg" if AMD64 else "hvf")
    cpu = os.environ.get("CPU", "max" if AMD64 or accel == "tcg" else "host")
    bus = "pci" if AMD64 else "device"
    args = [m10abi.QEMU] + (["-M", "q35,i8042=off", "-vga", "none"] if AMD64 else ["-M", "virt,gic-version=3", "-global", "virtio-mmio.force-legacy=false"])
    args += ["-cpu", cpu, "-accel", accel, "-m", "1G", "-smp", os.environ.get("SMP", "2"), "-display", "none", "-monitor", "none", "-serial", "stdio",
             "-no-reboot", "-nodefaults", "-drive", f"file={img},if=none,format=raw,id=d0,cache=writeback", "-device", f"virtio-blk-{bus},drive=d0", "-device", "virtio-rng-" + bus,
             "-netdev", f"dgram,id=n0,remote.type=inet,remote.host=127.0.0.1,remote.port={port[who != 'a']},local.type=inet,local.host=127.0.0.1,local.port={port[who == 'a']}",
             "-device", f"virtio-net-{bus},netdev=n0,mac=52:54:00:12:34:{'0a' if who == 'a' else '0b'}"]
    tail = f"machine={who} " + os.environ.get("KARGS", "")
    if kind == "linux":
        ref, cpio = B + "/linux-ref", name + ".cpio"
        S = subprocess.run(["bash", R + "/scripts/userland.sh"], check=True, capture_output=True, text=True, env=dict(os.environ, BUILD=B)).stdout.split()[-1]
        mods = [f"/mods/{m}={ref}/mods/{m}" for m in os.listdir(ref + "/mods")] + ["/mods/tun.ko=" + tun(ref)]
        subprocess.run([sys.executable, "-I", R + "/scripts/mkcpio.py", cpio, "/init=" + R + "/tests/m11/arch/initramfs", "/bin/busybox=" + S + "/bin/busybox.static"] + mods, check=True)
        args += ["-kernel", ref + "/Image", "-initrd", cpio, "-append", f"console={CON} rdinit=/init quiet go=/init " + tail]
    else:
        args += ["-kernel", B + "/cookie-m00.img", "-append", "boot root=/dev/vda rootfstype=ext4 rw init=/init " + tail]
        if AMD64:
            args += ["-drive", "if=pflash,format=raw,readonly=on,file=" + os.environ["EDK2_CODE"]]
    with open(name + ".log", "w") as log:
        p = subprocess.Popen(args, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
        timer = threading.Timer(float(os.environ.get("TIMEOUT", "240")), p.kill)
        timer.start()
        for line in iter(p.stdout.readline, b""):
            log.write(line.decode(errors="replace").replace("\r", ""))
            log.flush()
        p.wait()
        timer.cancel()
    os.unlink(img)


# What must have been seen, by machine.
WANT = {"a": ["up 0", "3 packets received"], "b": ["up 0", "3 packets received", "from a", "big 0 big: OK", "down 0"]}


def main():
    out, kinds = os.path.abspath(sys.argv[1]), sys.argv[2:4]
    os.makedirs(out, exist_ok=True)
    port = []
    socks = [socket.socket(socket.AF_INET, socket.SOCK_DGRAM) for _ in range(2)]
    for s in socks:
        s.bind(("127.0.0.1", 0))
        port.append(s.getsockname()[1])
    [s.close() for s in socks]
    ts = [threading.Thread(target=boot, args=(out, w, k, port)) for w, k in zip("ab", kinds)]
    [t.start() for t in ts]
    [t.join() for t in ts]
    bad, seen = [], 0
    for w, k in zip("ab", kinds):
        l = m10abi.section(f"{out}/{w}-{k}.log")
        if l is None:
            bad.append(f"{w} ({k}) did not finish")
            continue
        for want in WANT[w]:
            if any(want in x for x in l):
                seen += 1
            else:
                bad.append(f"{w} ({k}): no {want!r}")
        if w == "b" and sum(x.strip() == "from a" for x in l) < 3:
            bad.append("b: the page did not come over IPv4, IPv6 and after down and up")
        bad += [f"{w} ({k}): {x}" for x in l if "gave up" in x]
    print(f"M11.5 {m10abi.ARCH} tailscale {'-'.join(kinds)}: seen={seen} " + ("BROKEN: " + "; ".join(bad) if bad else "ok"))
    sys.exit(bool(bad))


if __name__ == "__main__":
    main()
