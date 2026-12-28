"""m14battery.py OUT: a battery, a charger and a lid that the firmware's
bytecode describes (tests/m14/battery/ssdt.asl, given to QEMU) on Cookie and
on Linux 6.12, x86-64. Env: SMP, CPU, ACCEL, EDK2_CODE, BUILD, KINDS. Exit 1 on a
difference."""
import difflib, os, shutil, socket, subprocess, sys, tempfile, threading
os.environ["ARCH"] = "amd64"
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import m10abi, m14usb

HERE = m10abi.ROOT + "/tests/m14/battery"


def boot(kind, out, prog):
    t = tempfile.mkdtemp(prefix="ck", dir="/tmp")
    args = [m10abi.QEMU, "-M", "q35,i8042=off", "-vga", "none", "-cpu", os.environ.get("CPU", "max"), "-accel", os.environ.get("ACCEL", "tcg"), "-m", "1G", "-smp", os.environ.get("SMP", "2"),
            "-display", "none", "-monitor", "none", "-serial", "stdio", "-no-reboot", "-nodefaults", "-serial", "unix:%s/s,server=on,wait=off" % t, "-acpitable", "file=" + HERE + "/ssdt.aml"]
    if kind == "linux":
        ref, have = m14usb.modules(["input/evdev", "acpi/button", "acpi/ac", "acpi/battery"])
        subprocess.run([sys.executable, "-I", m10abi.ROOT + "/scripts/mkcpio.py", t + "/cpio", "/init=" + prog] +
                       ["/mods/%s.ko=%s" % (os.path.basename(m), p) for m, p in have.items()], check=True)
        args += ["-kernel", ref + "/Image", "-initrd", t + "/cpio", "-append", "console=ttyS0 rdinit=/init quiet"]
    else:
        os.makedirs(t + "/r/sbin")
        for d in "dev", "proc", "sys":
            os.mkdir(t + "/r/" + d)
        shutil.copy(prog, t + "/r/sbin/init")
        subprocess.run([m10abi.E2 + "/mke2fs", "-q", "-F", "-t", "ext4", "-d", t + "/r", t + "/root", "32M"], check=True)
        args += ["-kernel", m10abi.BUILD + "/cookie-m00.img", "-append", "boot root=/dev/vda rootfstype=ext4 rw",
                 "-drive", "file=%s/root,if=none,format=raw,id=d0" % t, "-device", "virtio-blk-pci,drive=d0", "-device", "virtio-rng-pci",
                 "-drive", "if=pflash,format=raw,readonly=on,file=" + os.environ["EDK2_CODE"]]
    with open("%s/%s.log" % (out, kind), "w") as log:
        p = subprocess.Popen(args, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
        timer = threading.Timer(120, p.kill)
        timer.start()
        com = None
        for line in iter(p.stdout.readline, b""):
            line = line.decode(errors="replace").replace("\r", "")
            log.write(line)
            log.flush()
            if line.startswith("HOST "):
                if not com:
                    com = socket.socket(socket.AF_UNIX)
                    com.connect(t + "/s")
                com.send(bytes([int(line.split()[1])]))
        p.wait()
        timer.cancel()
    shutil.rmtree(t)


def main():
    out = os.path.abspath(sys.argv[1])
    os.makedirs(out, exist_ok=True)
    prog = os.path.join(out, "battery")
    subprocess.run(["go", "build", "-trimpath", "-o", prog, "./tests/m14/battery"], cwd=m10abi.ROOT, check=True, env=dict(os.environ, GOOS="linux", GOARCH="amd64", CGO_ENABLED="0"))
    ts = [threading.Thread(target=boot, args=(k, out, prog)) for k in os.environ.get("KINDS", "linux cookie").split()]
    [t.start() for t in ts]
    [t.join() for t in ts]
    logs = {k: m10abi.section("%s/%s.log" % (out, k)) for k in ("linux", "cookie")}
    if None in logs.values():
        sys.exit("BATTERY: a run did not finish")
    own = [l for l in logs["cookie"] if l.startswith("OWN ")]
    logs["cookie"] = [l for l in logs["cookie"] if l not in own]
    diff = [l for l in difflib.unified_diff(logs["linux"], logs["cookie"], "linux", "cookie", lineterm="", n=0) if not l.startswith(("---", "+++"))]
    print("\n".join(logs["cookie"] if not diff else diff))
    print("BATTERY lines=%d differences=%d" % (len(logs["linux"]), len(diff)))
    print("\n".join(own))
    sys.exit(bool(diff) or own != ["OWN BAT1 is away: true"] or len(logs["linux"]) < 150)


if __name__ == "__main__":
    main()
