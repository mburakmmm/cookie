"""m14usb.py OUT [cookie] [linux]: USB (tests/m14/usb, x86-64) on Cookie and
on Linux 6.12: keyboard, mouse, tablet and memory stick behind two hubs and
on the controller, unplugged and plugged in again; what reaches the
keyboard's lights is read from its packets. Env: SMP, CPU, ACCEL, EDK2_CODE,
BUILD. Exit 1 on a difference."""
import difflib, hashlib, os, re, shutil, struct, subprocess, sys, tempfile, threading, time
os.environ["ARCH"] = "amd64"
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import m10abi, m14kbd, qmp

MODS = ["usb/common/usb-common", "usb/core/usbcore", "usb/host/xhci-hcd", "usb/host/xhci-pci", "hid/hid", "hid/hid-generic", "hid/usbhid/usbhid",
        "scsi/scsi_common", "scsi/scsi_mod", "scsi/sd_mod", "usb/storage/usb-storage", "input/evdev"]
MIB = 1 << 20


def modules(mods=MODS):
    ref = m10abi.reference()
    have = {m: "%s/mods/%s.ko" % (ref, os.path.basename(m)) for m in mods}
    missing = [m for m, p in have.items() if not os.path.exists(p)]
    if missing:
        want = ["./usr/lib/modules/6.12.107+deb13-amd64/kernel/%s.ko.xz" % (m[1:] if m[0] == "/" else "drivers/" + m) for m in missing]
        with tempfile.TemporaryDirectory() as d:
            subprocess.run(["ar", "x", ref + "/k.deb", "data.tar.xz"], cwd=d, check=True)
            subprocess.run(["tar", "-xf", "data.tar.xz"] + want, cwd=d, check=True)
            for m, p in zip(missing, want):
                part = "%s.%d-%d" % (have[m], os.getpid(), threading.get_ident())  # (others may do the same at the same time)
                with open(part, "wb") as f:
                    subprocess.run(["xz", "-dc", os.path.join(d, p)], stdout=f, check=True)
                os.rename(part, have[m])
    return ref, have


def stick(path):
    """8 MiB, an MBR with two partitions of 3 and 2 MiB."""
    data = bytearray(b"".join(hashlib.sha256(b"%d" % i).digest() for i in range(8 * MIB // 32)))
    data[:512] = bytes(512)
    struct.pack_into("<I", data, 440, 0x12345678)
    for i, (start, n) in enumerate(((1, 3), (5, 2))):
        struct.pack_into("<B3sB3sII", data, 446 + 16 * i, 0, b"", 0x83, b"", start * MIB // 512, n * MIB // 512)
    data[510:512] = b"\x55\xaa"
    open(path, "wb").write(data)


def lights(path):
    """The data of every SET_REPORT in a capture (usbmon format)."""
    b, o, out = open(path, "rb").read(), 24, []
    while o + 16 <= len(b):
        n = struct.unpack_from("<I", b, o + 8)[0]
        p = b[o + 16:o + 16 + n]
        o += 16 + n
        if len(p) > 64 and p[8:9] == b"S" and p[14] == 0 and p[40:42] == b"\x21\x09":
            out.append(p[64:].hex())
    return out


def typing(q, log):
    keys = [k for k in m14kbd.KEYS]
    for k in keys:
        try:
            q.key(k, hold=0.03)
        except RuntimeError as e:
            log.write("no key: %s\n" % e)
    q.key("shift", "ctrl", "alt", "a", "b", "c", "d", "e", "f", hold=0.1)
    q.key("a", "b", "c", "d", "e", "f", "g", "h", hold=0.1)  # more than its reports hold
    q.key("x", hold=0.8)
    rel = lambda x, y: q.events({"type": "rel", "data": {"axis": "x", "value": x}}, {"type": "rel", "data": {"axis": "y", "value": y}})
    for x, y in (5, -7), (100, 0), (0, 127), (-300, 40):
        rel(x, y)
        time.sleep(0.05)
    for b in "left", "right", "middle", "side", "extra", "wheel-up", "wheel-down":
        q.button(True, b)
        time.sleep(0.05)
        q.button(False, b)
        time.sleep(0.05)


def boot(kind, out, prog):
    t = tempfile.mkdtemp(prefix="ck", dir="/tmp")
    base = os.path.join(out, kind)
    stick(t + "/stick")
    devices = {"tab": dict(driver="usb-tablet", port="1.1"), "kbd": dict(driver="usb-kbd", port="1.2.3", pcap=base + ".pcap"),
               "mouse": dict(driver="usb-mouse", port="2"), "stick": dict(driver="usb-storage", port="3", drive="s0")}
    args = [m10abi.QEMU, "-M", "q35,i8042=off", "-vga", "none", "-cpu", os.environ.get("CPU", "max"), "-accel", os.environ.get("ACCEL", "tcg"), "-m", "1G", "-smp", os.environ.get("SMP", "2"),
            "-nic", "none", "-display", "none", "-monitor", "none", "-serial", "stdio", "-no-reboot", "-qmp", "unix:%s/q,server=on,wait=off" % t,
            "-device", "qemu-xhci,id=x,p2=6,p3=6", "-device", "usb-hub,bus=x.0,port=1", "-device", "usb-hub,bus=x.0,port=1.2"]
    if kind == "linux":
        ref, have = modules()
        open(t + "/order", "w").write("\n".join(os.path.basename(m) + ".ko" for m in MODS))
        subprocess.run([sys.executable, "-I", m10abi.ROOT + "/scripts/mkcpio.py", t + "/cpio", "/init=" + prog, "/mods/order=" + t + "/order"] +
                       ["/mods/%s=%s" % (os.path.basename(p), p) for p in have.values()], check=True)
        args += ["-kernel", ref + "/Image", "-initrd", t + "/cpio", "-append", "console=ttyS0 rdinit=/init quiet"]
    else:
        os.makedirs(t + "/r/sbin"), os.mkdir(t + "/r/dev"), os.mkdir(t + "/r/proc")
        shutil.copy(prog, t + "/r/sbin/init")
        subprocess.run([m10abi.E2 + "/mke2fs", "-q", "-F", "-t", "ext4", "-d", t + "/r", t + "/disk", "32M"], check=True)
        args += ["-kernel", m10abi.BUILD + "/cookie-m00.img", "-append", "boot root=/dev/vda rootfstype=ext4 rw",
                 "-drive", "file=%s/disk,if=none,format=raw,id=d0" % t, "-device", "virtio-blk-pci,drive=d0", "-device", "virtio-rng-pci",
                 "-drive", "if=pflash,format=raw,readonly=on,file=" + os.environ["EDK2_CODE"]]
    drive = {"driver": "raw", "node-name": "s0", "file": {"driver": "file", "filename": t + "/stick"}}
    args += ["-blockdev", __import__("json").dumps(drive)]
    for i, d in devices.items():
        args += ["-device", ",".join(["%s,id=%s,bus=x.0" % (d["driver"], i)] + ["%s=%s" % (k, v) for k, v in d.items() if k != "driver"])]
    with open(base + ".log", "w") as log:
        p = subprocess.Popen(args, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
        timer = threading.Timer(120, p.kill)
        timer.start()
        q = qmp.QMP(t + "/q")
        for line in iter(p.stdout.readline, b""):
            line = line.decode(errors="replace").replace("\r", "")
            log.write(line)
            log.flush()
            if line == "KEYS\n":
                typing(q, log)
            elif line == "UNPLUG\n":
                lit = lights(base + ".pcap")
                for i in devices:
                    q.cmd("device_del", id=i)
            elif line == "PLUG\n":
                for i, d in devices.items():
                    q.cmd("device_add", id=i, bus="x.0", **d)
            elif line == "AGAIN\n":
                q.key("a")
        p.wait()
        timer.cancel()
    data = open(t + "/stick", "rb").read()
    with open(base + ".sent", "w") as f:
        f.write("lights %s\nstick %s\n" % (" ".join(lit[-6:]), hashlib.sha256(data).hexdigest()))
    shutil.rmtree(t)


def main():
    out = os.path.abspath(sys.argv[1])
    kinds = sys.argv[2:] or ["cookie", "linux"]
    os.makedirs(out, exist_ok=True)
    prog = os.path.join(out, "usb")
    subprocess.run(["go", "build", "-trimpath", "-o", prog, "./tests/m14/usb"], cwd=m10abi.ROOT, check=True, env=dict(os.environ, GOOS="linux", GOARCH="amd64", CGO_ENABLED="0"))
    ts = [threading.Thread(target=boot, args=(k, out, prog)) for k in kinds]
    [t.start() for t in ts]
    [t.join() for t in ts]
    logs = {}
    for k in ("cookie", "linux"):
        lines = m10abi.section("%s/%s.log" % (out, k))
        if lines is None:
            sys.exit("m14usb: the run on %s is missing or did not finish" % k)
        logs[k] = [l for l in lines if not l.startswith("[usb]")] + open("%s/%s.sent" % (out, k)).read().splitlines()
    diff = [l for l in difflib.unified_diff(logs["linux"], logs["cookie"], "linux", "cookie", lineterm="", n=0) if not l.startswith(("---", "+++"))]
    open(out + "/diff.txt", "w").write("\n".join(diff) + "\n")
    print("\n".join(diff[:90]))
    n = sum(bool(re.match("(Keyboard|Mouse|Tablet) ", l)) for l in logs["linux"])
    print("USB events=%d lines=%d differences=%d" % (n, len(logs["linux"]), len(diff)))
    sys.exit(bool(diff) or n < 250)


if __name__ == "__main__":
    main()
