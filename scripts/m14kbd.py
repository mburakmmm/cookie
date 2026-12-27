"""m14kbd.py OUT [cookie] [linux]: the PC's own keyboard (tests/m14/keyboard,
x86-64) on Cookie and on Linux 6.12: every key QEMU's keyboard has, two at
once, repeats; the lights and rate that reach the keyboard, from QEMU's
trace. Env: SMP, CPU, ACCEL, EDK2_CODE, BUILD. Exit 1 on a difference."""
import difflib, os, re, shutil, subprocess, sys, tempfile, threading, time
os.environ["ARCH"] = "amd64"
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import m10abi, qmp

KEYS = """esc 1 2 3 4 5 6 7 8 9 0 minus equal backspace tab q w e r t y u i o p bracket_left bracket_right ret ctrl
a s d f g h j k l semicolon apostrophe grave_accent shift backslash z x c v b n m comma dot slash shift_r asterisk alt spc
caps_lock caps_lock f1 f2 f3 f4 f5 f6 f7 f8 f9 f10 num_lock num_lock scroll_lock scroll_lock
kp_7 kp_8 kp_9 kp_subtract kp_4 kp_5 kp_6 kp_add kp_1 kp_2 kp_3 kp_0 kp_decimal less f11 f12
kp_enter ctrl_r kp_divide print alt_r home up pgup left right end down pgdn insert delete pause
meta_l meta_r menu power sleep wake audioprev audionext audioplay audiostop audiomute volumedown volumeup mediaselect
mail calculator computer ac_home ac_back ac_forward ac_refresh ac_bookmarks kp_equals
ro yen henkan muhenkan hiragana katakanahiragana kp_comma f13 f14 f15 f16 f17 f18 f19 f20 f21 f22 f23 f24 lang1 lang2""".split()


def typing(q, log):
    for k in KEYS:
        try:
            q.key(k, hold=0.02)
        except RuntimeError as e:
            log.write("no key: %s\n" % e)
    q.key("shift", "home")  # (the keyboard makes up shifts around it)
    q.key("ctrl", "alt", "delete")
    q.key("ctrl", "pause")
    q.key("alt", "print")
    down = {"type": "key", "data": {"down": True, "key": {"type": "qcode", "data": "x"}}}
    for wait in 0.02, 0.4, 0.03, 0.03:  # what a keyboard does while a key is held; one at once is not a repeat
        q.events(down)
        time.sleep(wait)
    q.key("x")
    for i in range(40):  # quicker than anybody types
        for d in (True, False):
            q.events(*({"type": "key", "data": {"down": d, "key": {"type": "qcode", "data": c}}} for c in "asdf"[i % 2 * 2:][:2]))
        time.sleep(0.004)


def boot(kind, out, prog):
    sock = tempfile.mkdtemp(prefix="ck", dir="/tmp") + "/q"
    base = os.path.join(out, kind)
    args = [m10abi.QEMU, "-M", "q35", "-vga", "none", "-cpu", os.environ.get("CPU", "max"), "-accel", os.environ.get("ACCEL", "tcg"), "-m", "1G", "-smp", os.environ.get("SMP", "2"),
            "-nic", "none", "-display", "none", "-monitor", "none", "-serial", "stdio", "-no-reboot", "-qmp", "unix:%s,server=on,wait=off" % sock,
            "-trace", "ps2_write_keyboard", "-D", base + ".trace"]
    if kind == "linux":
        ref = m10abi.reference()
        cpio = base + ".cpio"
        subprocess.run([sys.executable, "-I", m10abi.ROOT + "/scripts/mkcpio.py", cpio, "/init=" + prog, "/mods/evdev.ko=" + ref + "/mods/evdev.ko"], check=True)
        args += ["-kernel", ref + "/Image", "-initrd", cpio, "-append", "console=ttyS0 rdinit=/init quiet"]
    else:
        with tempfile.TemporaryDirectory() as d:
            for n in ("dev", "proc", "sbin"):
                os.mkdir(d + "/" + n)
            shutil.copy(prog, d + "/sbin/init")
            subprocess.run([m10abi.E2 + "/mke2fs", "-q", "-F", "-t", "ext4", "-d", d, base + ".img", "32M"], check=True)
        args += ["-kernel", m10abi.BUILD + "/cookie-m00.img", "-append", "boot root=/dev/vda rootfstype=ext4 rw",
                 "-drive", "file=%s.img,if=none,format=raw,id=d0" % base, "-device", "virtio-blk-pci,drive=d0", "-device", "virtio-rng-pci",
                 "-drive", "if=pflash,format=raw,readonly=on,file=" + os.environ["EDK2_CODE"]]
    mark = 0
    with open(base + ".log", "w") as log:
        p = subprocess.Popen(args, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
        timer = threading.Timer(120, p.kill)
        timer.start()
        q = qmp.QMP(sock)
        for line in iter(p.stdout.readline, b""):
            line = line.decode(errors="replace").replace("\r", "")
            log.write(line)
            if line == "KEYS\n":
                typing(q, log)
            elif line == "LIGHTS\n":
                mark = os.path.getsize(base + ".trace")
            elif line == "AGAIN\n":
                q.key("a")
        p.wait()
        timer.cancel()
    shutil.rmtree(os.path.dirname(sock))
    for e in (".img", ".cpio"):
        if os.path.exists(base + e):
            os.unlink(base + e)
    # What reached the keyboard from LIGHTS on (without Linux's last word at power-off).
    with open(base + ".trace") as f:
        f.seek(mark)
        sent = re.findall(r"ps2_write_keyboard .*?(\d+)$", f.read(), re.M)
    with open(base + ".sent", "w") as f:
        f.write(" ".join("%02x" % int(v) for v in sent).removesuffix(" f6") + "\n")


def main():
    out = os.path.abspath(sys.argv[1])
    kinds = sys.argv[2:] or ["cookie", "linux"]
    os.makedirs(out, exist_ok=True)
    prog = os.path.join(out, "keyboard")
    subprocess.run(["go", "build", "-trimpath", "-o", prog, "./tests/m14/keyboard"], cwd=m10abi.ROOT, check=True, env=dict(os.environ, GOOS="linux", GOARCH="amd64", CGO_ENABLED="0"))
    ts = [threading.Thread(target=boot, args=(k, out, prog)) for k in kinds]
    [t.start() for t in ts]
    [t.join() for t in ts]
    logs = {}
    for k in ("cookie", "linux"):
        lines = m10abi.section("%s/%s.log" % (out, k))
        if lines is None:
            sys.exit("m14kbd: the run on %s is missing or did not finish" % k)
        logs[k] = lines + ["sent " + s for s in open("%s/%s.sent" % (out, k)).read().replace(" ed", "\ned").replace(" f3", "\nf3").splitlines()]
    diff = [l for l in difflib.unified_diff(logs["linux"], logs["cookie"], "linux", "cookie", lineterm="", n=0) if not l.startswith(("---", "+++"))]
    open(out + "/diff.txt", "w").write("\n".join(diff) + "\n")
    print("\n".join(diff[:80]))
    n = sum(l.startswith("event") for l in logs["linux"])
    print("KEYBOARD events=%d lines=%d differences=%d" % (n, len(logs["linux"]), len(diff)))
    sys.exit(bool(diff) or n < 250)


if __name__ == "__main__":
    main()
