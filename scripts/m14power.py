"""m14power.py OUT: the PC's power button (tests/m14/power, x86-64) on Cookie
and on Linux 6.12, and how each switches the machine off and restarts it.
Env: SMP, CPU, ACCEL, EDK2_CODE, BUILD. Exit 1 on a difference."""
import difflib, os, shutil, subprocess, sys, tempfile, threading
os.environ["ARCH"] = "amd64"
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import m10abi, m14usb, qmp


def boot(kind, how, out, prog, ends):
    t = tempfile.mkdtemp(prefix="ck", dir="/tmp")
    args = [m10abi.QEMU, "-M", "q35,i8042=off", "-vga", "none", "-cpu", os.environ.get("CPU", "max"), "-accel", os.environ.get("ACCEL", "tcg"), "-m", "1G", "-smp", os.environ.get("SMP", "2"),
            "-display", "none", "-monitor", "none", "-serial", "stdio", "-no-reboot", "-no-shutdown", "-qmp", "unix:%s/q,server=on,wait=off" % t, "-nodefaults"]
    if kind == "linux":
        ref, have = m14usb.modules(["input/evdev", "acpi/button"])
        subprocess.run([sys.executable, "-I", m10abi.ROOT + "/scripts/mkcpio.py", t + "/cpio", "/init=" + prog] +
                       ["/mods/%s.ko=%s" % (os.path.basename(m), p) for m, p in have.items()], check=True)
        args += ["-kernel", ref + "/Image", "-initrd", t + "/cpio", "-append", "console=ttyS0 rdinit=/init quiet how=" + how]
    else:
        os.makedirs(t + "/r/sbin")
        for d in "dev", "proc", "sys":
            os.mkdir(t + "/r/" + d)
        shutil.copy(prog, t + "/r/sbin/init")
        subprocess.run([m10abi.E2 + "/mke2fs", "-q", "-F", "-t", "ext4", "-d", t + "/r", t + "/root", "32M"], check=True)
        args += ["-kernel", m10abi.BUILD + "/cookie-m00.img", "-append", "boot root=/dev/vda rootfstype=ext4 rw how=" + how,
                 "-drive", "file=%s/root,if=none,format=raw,id=d0" % t, "-device", "virtio-blk-pci,drive=d0", "-device", "virtio-rng-pci",
                 "-drive", "if=pflash,format=raw,readonly=on,file=" + os.environ["EDK2_CODE"]]
    with open("%s/%s-%s.log" % (out, how, kind), "w") as log:
        p = subprocess.Popen(args, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
        timer = threading.Timer(90, p.kill)
        timer.start()
        q = qmp.QMP(t + "/q")

        def end():  # QEMU stays when the machine is off, to be asked how it went
            ends[kind, how] = q.wait_event("SHUTDOWN", 80)["data"]
            q.cmd("quit")
        w = None
        for line in iter(p.stdout.readline, b""):
            line = line.decode(errors="replace").replace("\r", "")
            log.write(line)
            log.flush()
            if line == "PRESS\n":
                q.cmd("system_powerdown")
            elif line == "== END\n":
                w = threading.Thread(target=end)
                w.start()
        p.wait()
        timer.cancel()
        if w:
            w.join()
    shutil.rmtree(t)


def main():
    out = os.path.abspath(sys.argv[1])
    os.makedirs(out, exist_ok=True)
    prog = os.path.join(out, "power")
    subprocess.run(["go", "build", "-trimpath", "-o", prog, "./tests/m14/power"], cwd=m10abi.ROOT, check=True, env=dict(os.environ, GOOS="linux", GOARCH="amd64", CGO_ENABLED="0"))
    ends = {}
    ts = [threading.Thread(target=boot, args=(k, h, out, prog, ends)) for h in ("poweroff", "reboot") for k in ("cookie", "linux")]
    [t.start() for t in ts]
    [t.join() for t in ts]
    bad = 0
    for h in "poweroff", "reboot":
        logs = {k: m10abi.section("%s/%s-%s.log" % (out, h, k)) for k in ("linux", "cookie")}
        if None in logs.values():
            print("POWER %s: a run did not finish" % h)
            bad = 1
            continue
        for k in logs:
            logs[k].append("the machine: %s" % ends.get((k, h)))
        diff = [l for l in difflib.unified_diff(logs["linux"], logs["cookie"], "linux", "cookie", lineterm="", n=0) if not l.startswith(("---", "+++"))]
        print("\n".join(logs["cookie"] if not diff else diff))
        print("POWER %s lines=%d differences=%d" % (h, len(logs["linux"]), len(diff)))
        bad |= bool(diff) or len(logs["linux"]) < 15
    sys.exit(bad)


if __name__ == "__main__":
    main()
