"""m14net.py OUT [card...]: network cards (tests/m14/net, x86-64) on Cookie
and on Linux 6.12: e1000e (82574L), igb (82576), usb (CDC ECM); cables and
cards that come and go. Env: SMP, CPU, ACCEL, EDK2_CODE, BUILD. Exit 1 on a
difference."""
import difflib, os, re, shutil, subprocess, sys, tempfile, threading, time
os.environ["ARCH"] = "amd64"
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import m10abi, m14usb, qmp

MODS = {"e1000e": ["net/ethernet/intel/e1000e/e1000e"], "igb": ["i2c/algos/i2c-algo-bit", "dca/dca", "net/ethernet/intel/igb/igb"],
        "usb": ["usb/common/usb-common", "usb/core/usbcore", "usb/host/xhci-hcd", "usb/host/xhci-pci", "net/mii", "net/usb/usbnet", "net/usb/cdc_ether"]}
DEVICE = {"e1000e": dict(driver="e1000e"), "igb": dict(driver="igb"), "usb": dict(driver="usb-net", bus="x.0", port="1")}


# What Linux says of an adapter that says nothing of its cable.
KNOWN = {"operstate unknown": "operstate up", "state 0 mtu": "state 6 mtu", "duplex half": "duplex unknown"}


def boot(kind, card, out, prog):
    t = tempfile.mkdtemp(prefix="ck", dir="/tmp")
    # (Linux calls a USB adapter usb0 if its address is a local one)
    more = {"usb": " net=pull net=nocable"}.get(card, "")  # (QEMU's adapter says nothing of its cable)
    dev = dict(DEVICE[card], id="card", netdev="n0", mac="50:54:00:12:34:56")
    args = [m10abi.QEMU, "-M", "q35,i8042=off", "-vga", "none", "-cpu", os.environ.get("CPU", "max"), "-accel", os.environ.get("ACCEL", "tcg"), "-m", "1G", "-smp", os.environ.get("SMP", "2"),
            "-display", "none", "-monitor", "none", "-serial", "stdio", "-no-reboot", "-qmp", "unix:%s/q,server=on,wait=off" % t, "-nodefaults",
            "-netdev", "user,id=n0,net=10.0.2.0/24,restrict=on,guestfwd=tcp:10.0.2.100:80-cmd:cat"]
    if card == "usb":
        args += ["-device", "qemu-xhci,id=x"]
    if kind == "linux":
        ref, have = m14usb.modules(MODS[card])
        open(t + "/order", "w").write("\n".join(os.path.basename(m) + ".ko" for m in MODS[card]))
        subprocess.run([sys.executable, "-I", m10abi.ROOT + "/scripts/mkcpio.py", t + "/cpio", "/init=" + prog, "/mods/order=" + t + "/order"] +
                       ["/mods/%s.ko=%s" % (os.path.basename(m), p) for m, p in have.items()], check=True)
        args += ["-kernel", ref + "/Image", "-initrd", t + "/cpio", "-append", "console=ttyS0 rdinit=/init quiet ipv6.disable=1" + more + os.environ.get("MORE", "")]
    else:
        os.makedirs(t + "/r/sbin")
        for d in "dev", "proc", "sys":
            os.mkdir(t + "/r/" + d)
        shutil.copy(prog, t + "/r/sbin/init")
        subprocess.run([m10abi.E2 + "/mke2fs", "-q", "-F", "-t", "ext4", "-d", t + "/r", t + "/root", "32M"], check=True)
        args += ["-kernel", m10abi.BUILD + "/cookie-m00.img", "-append", "boot root=/dev/vda rootfstype=ext4 rw" + more,
                 "-drive", "file=%s/root,if=none,format=raw,id=d0" % t, "-device", "virtio-blk-pci,drive=d0", "-device", "virtio-rng-pci",
                 "-drive", "if=pflash,format=raw,readonly=on,file=" + os.environ["EDK2_CODE"]]
    args += ["-device", ",".join([dev["driver"]] + ["%s=%s" % (k, v) for k, v in dev.items() if k != "driver"])]
    with open("%s/%s-%s.log" % (out, card, kind), "w") as log:
        p = subprocess.Popen(args, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
        timer = threading.Timer(150, p.kill)
        timer.start()
        q = qmp.QMP(t + "/q")
        for line in iter(p.stdout.readline, b""):
            line = line.decode(errors="replace").replace("\r", "")
            log.write(line)
            log.flush()
            if line in ("CABLE OUT\n", "CABLE IN\n"):
                q.cmd("set_link", name="n0", up=line == "CABLE IN\n")
            elif line == "PULL\n":
                q.cmd("device_del", id="card")
            elif line == "PUT\n":
                for i in range(50):
                    try:
                        q.cmd("device_add", **dev)
                        break
                    except RuntimeError as e:
                        log.write("qmp: %s\n" % e)
                        time.sleep(0.1)
        p.wait()
        timer.cancel()
    shutil.rmtree(t)


def main():
    out = os.path.abspath(sys.argv[1])
    cards = sys.argv[2:] or list(DEVICE)
    os.makedirs(out, exist_ok=True)
    prog = os.path.join(out, "net")
    subprocess.run(["go", "build", "-trimpath", "-o", prog, "./tests/m14/net"], cwd=m10abi.ROOT, check=True, env=dict(os.environ, GOOS="linux", GOARCH="amd64", CGO_ENABLED="0"))
    ts = [threading.Thread(target=boot, args=(k, c, out, prog)) for c in cards for k in ("cookie", "linux")]
    [t.start() for t in ts]
    [t.join() for t in ts]
    bad = 0
    for c in cards:
        logs = {}
        for k in "cookie", "linux":
            lines = m10abi.section("%s/%s-%s.log" % (out, c, k))
            if lines is not None:  # (the kernel may speak in the middle of a line of the program)
                lines = re.sub(r"\[(net|usb)\] [^\n]*\n", "", "\n".join(lines)).split("\n")
            if lines is None:
                print("NET %s: the run on %s did not finish" % (c, k))
                bad = 1
                continue
            print(k, c, *[l for l in lines if l.startswith("SPEED")])
            logs[k] = [l for l in lines if not l.startswith(("SPEED", "[usb]", "[net]", "usbnet:"))]
            for a, b in KNOWN.items() if k == "linux" and c == "usb" else ():
                logs[k] = [l.replace(a, b) for l in logs[k]]
        if len(logs) < 2:
            continue
        diff = [l for l in difflib.unified_diff(logs["linux"], logs["cookie"], "linux", "cookie", lineterm="", n=0) if not l.startswith(("---", "+++"))]
        open("%s/%s-diff.txt" % (out, c), "w").write("\n".join(diff) + "\n")
        print("\n".join(diff[:60]))
        print("NET %s lines=%d differences=%d" % (c, len(logs["linux"]), len(diff)))
        bad |= bool(diff) or len(logs["linux"]) < 12
    sys.exit(bad)


if __name__ == "__main__":
    main()
