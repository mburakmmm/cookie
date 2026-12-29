"""m14sleep.py OUT: the machine sleeps, and wakes by the clock's alarm, a key
and the power button. Env: ARCH, SMP, CPU, ACCEL, EDK2_CODE (amd64),
BUILD."""
import os, shutil, subprocess, sys, tempfile, threading, time
ARCH = os.environ.setdefault("ARCH", "arm64")
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import m10abi
from qmp import QMP


def main():
    out = os.path.abspath(sys.argv[1])
    os.makedirs(out, exist_ok=True)
    t = tempfile.mkdtemp(prefix="ck", dir="/tmp")
    for d in "sbin", "dev", "proc", "sys":
        os.makedirs(t + "/r/" + d)
    subprocess.run(["go", "build", "-trimpath", "-o", t + "/r/sbin/init", "./tests/m14/sleep"], cwd=m10abi.ROOT, check=True, env=dict(os.environ, GOOS="linux", GOARCH=ARCH, CGO_ENABLED="0"))
    subprocess.run([m10abi.E2 + "/mke2fs", "-q", "-F", "-t", "ext4", "-d", t + "/r", t + "/root", "32M"], check=True)
    machine = "q35" if ARCH == "amd64" else "virt,gic-version=3"
    args = [m10abi.QEMU, "-M", machine, "-cpu", os.environ.get("CPU", "max"), "-accel", os.environ.get("ACCEL", "tcg"), "-m", "1G", "-smp", os.environ.get("SMP", "2"),
            "-display", "none", "-monitor", "none", "-serial", "stdio", "-no-reboot", "-nodefaults", "-qmp", "unix:%s/q,server=on,wait=off" % t,
            "-kernel", m10abi.BUILD + "/cookie-m00.img", "-append", "boot root=/dev/vda rootfstype=ext4 rw",
            "-drive", "file=%s/root,if=none,format=raw,id=d0" % t, "-device", "virtio-blk-pci,drive=d0", "-device", "virtio-rng-pci", "-device", "virtio-keyboard-pci"]
    if ARCH == "amd64":
        args += ["-drive", "if=pflash,format=raw,readonly=on,file=" + os.environ["EDK2_CODE"], "-vga", "none", "-device", "bochs-display,addr=0x7", "-acpitable", "file=" + m10abi.ROOT + "/tests/m14/backlight/ssdt.aml"]
    ok = False
    with open("%s/sleep-%s.log" % (out, ARCH), "w") as log:
        p = subprocess.Popen(args, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
        timer = threading.Timer(150, p.kill)
        timer.start()
        q = None

        def later(what):
            time.sleep(3)
            if what == "key":
                q.key("a")
            else:
                q.cmd("system_powerdown")

        for line in iter(p.stdout.readline, b""):
            line = line.decode(errors="replace").replace("\r", "")
            log.write(line)
            log.flush()
            if line.startswith(("PASS", "FAIL", "== END")):
                print(line.rstrip())
            if line.startswith("== END PASS"):
                ok = True
            if line.startswith("HOST "):
                q = q or QMP(t + "/q")
                threading.Thread(target=later, args=(line.split()[1],)).start()
        p.wait()
        timer.cancel()
    shutil.rmtree(t)
    sys.exit(not ok)


if __name__ == "__main__":
    main()
