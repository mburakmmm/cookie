"""m14sound.py OUT cookie|linux: sound on QEMU's HD Audio card. Alpine's own
aplay, arecord and amixer (unmodified) and tests/m14/sound on Cookie, and on
Linux 6.12 with its driver; what the card played is a file, in which the
tones, their loudness and gaps are looked for. Env: ARCH, SMP, CPU, ACCEL,
BUILD, EDK2_CODE, CACHE (the Alpine packages), CODEC. Exit 1 if something is
wrong. Linux: x86-64 only (Debian's arm64 machine has no such card)."""
import array, difflib, json, math, os, re, shutil, subprocess, sys, tarfile, tempfile, threading, wave
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import m10abi

ARCH, AMD64 = m10abi.ARCH, m10abi.AMD64
HERE = m10abi.ROOT + "/tests/m14/sound"
SND = ["sound/soundcore", "sound/core/snd", "sound/core/snd-timer", "sound/core/snd-pcm", "sound/core/snd-hwdep", "sound/core/snd-seq-device",
       "sound/hda/snd-intel-sdw-acpi", "sound/hda/snd-intel-dspcfg", "sound/hda/snd-hda-core", "sound/pci/hda/snd-hda-codec",
       "sound/pci/hda/snd-hda-codec-generic", "sound/pci/hda/snd-hda-intel"]


def tree(d, kind, prog):
    """The root file system: Alpine, its packages, the tests."""
    env = dict(os.environ, ALPINE_LOCK=HERE + "/packages.lock")
    files = subprocess.run([sys.executable, "-I", m10abi.ROOT + "/scripts/alpine.py", "fetch", os.environ["CACHE"]], env=env, check=True, stdout=subprocess.PIPE, text=True).stdout.split()
    mini = [os.path.join(os.environ["CACHE"], n) for n in os.listdir(os.environ["CACHE"]) if n.startswith("alpine-minirootfs")][0]
    for f in [mini] + [f.split("=", 1)[1] for f in files if f.endswith(".apk")]:
        with tarfile.open(f, "r:gz") as t:
            for m in t:
                if not m.name.startswith(".") or m.name.startswith("./"):
                    t.extract(m, d, filter="tar")
    os.makedirs(d + "/t", exist_ok=True)
    shutil.copy(prog, d + "/t/abi")
    shutil.copy(HERE + "/init.sh", d + "/init")
    shutil.copy(HERE + "/init.sh", d + "/sbin/first")
    for f in ("/init", "/sbin/first"):
        os.chmod(d + f, 0o755)
    for name, hz in ("a", 440), ("b", 1000), ("c", 3000):  # 2 s; c in another form
        rate, ch = (44100, 1) if name == "c" else (48000, 2)
        with wave.open("%s/t/%s.wav" % (d, name), "wb") as w:
            w.setparams((ch, 2, rate, 0, "NONE", ""))
            w.writeframes(array.array("h", (int(6000 * math.sin(2 * math.pi * hz * (i // ch) / rate)) for i in range(rate * 2 * ch))).tobytes())
    if kind == "linux":
        ref = m10abi.reference()
        os.makedirs(d + "/mods")
        want = ["./usr/lib/modules/6.12.107+deb13-%s/kernel/%s.ko.xz" % (ARCH, m) for m in SND]
        with tempfile.TemporaryDirectory() as x:
            subprocess.run(["ar", "x", ref + "/k.deb", "data.tar.xz"], cwd=x, check=True)
            subprocess.run(["tar", "-xf", "data.tar.xz"] + want, cwd=x, check=True)
            for i, p in enumerate(want):
                with open("%s/mods/%02d.ko" % (d, i), "wb") as f:
                    subprocess.run(["xz", "-dc", os.path.join(x, p)], stdout=f, check=True)


def boot(kind, out, prog, capture=False, icount=True):
    """One run; whether the machine's time followed its instructions, or may."""
    base = os.path.join(out, kind + "-capture" * capture)
    machine = ["-M", "q35", "-vga", "none", "-cpu", os.environ.get("CPU", "max")] if AMD64 else ["-M", "virt,gic-version=3", "-cpu", os.environ.get("CPU", "cortex-a72"), "-global", "virtio-mmio.force-legacy=false"]
    args = [m10abi.QEMU] + machine + ["-accel", os.environ.get("ACCEL", "tcg"), "-m", "1G", "-smp", os.environ.get("SMP", "2"), "-nic", "none", "-display", "none", "-monitor", "none",
            "-serial", "stdio", "-no-reboot", "-audiodev", "none,id=a" if capture else "wav,id=a,path=%s.wav,out.frequency=48000" % base,
            "-device", "ich9-intel-hda", "-device", os.environ.get("CODEC", "hda-micro") + ",audiodev=a"]
    if os.environ.get("ACCEL", "tcg") == "tcg" and os.environ.get("ICOUNT", "1") != "" and icount:
        # The machine's time follows its instructions, not the host's clock:
        # otherwise QEMU's codec loses 2048 frames, also of what Linux plays,
        # each time that the host does not run QEMU for some 40 ms.
        args += ["-icount", "shift=%s,sleep=off" % os.environ.get("ICOUNT", "1")]
    with tempfile.TemporaryDirectory() as d:
        tree(d, kind, prog)
        if kind == "linux":
            with open(base + ".cpio", "wb") as f:
                names = subprocess.run(["find", "."], cwd=d, stdout=subprocess.PIPE, check=True).stdout
                subprocess.run(["cpio", "-o", "-H", "newc", "--quiet"], cwd=d, input=names, stdout=f, stderr=subprocess.DEVNULL, check=True)
            args += ["-kernel", m10abi.reference() + "/Image", "-initrd", base + ".cpio", "-append", "console=ttyS0 quiet" + " capture" * capture]
        else:
            subprocess.run([m10abi.E2 + "/mke2fs", "-q", "-F", "-t", "ext4", "-E", "root_owner=0:0", "-d", d, base + ".img", "96M"], check=True)
            args += ["-kernel", m10abi.BUILD + "/cookie-m00.img", "-append", "boot root=/dev/vda rootfstype=ext4 rw init=/sbin/first" + " capture" * capture,
                     "-drive", "file=%s.img,if=none,format=raw,id=d0" % base, "-device", "virtio-blk-%s,drive=d0" % ("pci" if AMD64 else "device"), "-device", "virtio-rng-" + ("pci" if AMD64 else "device")]
            if AMD64:
                args += ["-drive", "if=pflash,format=raw,readonly=on,file=" + os.environ["EDK2_CODE"]]
    with open(base + ".log", "w") as log:
        p = subprocess.Popen(args, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
        timer = threading.Timer(float(os.environ.get("TIMEOUT", "150")), p.kill)
        timer.start()
        for line in iter(p.stdout.readline, b""):
            log.write(line.decode(errors="replace").replace("\r", ""))
            log.flush()
        p.wait()
        timer.cancel()
    if icount and "qemu-system-x86_64: Bad icount read" in open(base + ".log", errors="replace").read():
        # QEMU 11.1 gives up where the firmware or a kernel reads the time
        # in the middle of a block (11.2 does not): without it, then.
        print("%s: this QEMU cannot count instructions here; its sound follows the host's clock" % kind)
        return boot(kind, out, prog, capture, False)
    for e in (".img", ".cpio"):
        if os.path.exists(base + e):
            os.unlink(base + e)
    return os.environ.get("ACCEL", "tcg") != "tcg" or os.environ.get("ICOUNT", "1") != "" and icount


def heard(path):
    """What was played, in pieces of 100 ms: loudness of the tones, left and
    right, and the pieces of silence between sounds."""
    b = open(path, "rb").read()[44:]  # (QEMU does not finish the header when killed)
    s = array.array("h", b[:len(b) // 4 * 4])
    n = 4800
    rows = []
    for at in range(0, len(s) // 2 - n, n):
        row = {}
        for hz in 440, 1000, 3000:
            k = 2 * math.cos(2 * math.pi * hz / 48000)
            for side in 0, 1:
                s1 = s2 = 0.0
                for i in range(at, at + n):
                    s1, s2 = s[2 * i + side] + k * s1 - s2, s1
                row["%d%s" % (hz, "LR"[side])] = round(2 * math.sqrt(max(0, s1 * s1 + s2 * s2 - k * s1 * s2)) / n)
        row["peak"] = max(map(abs, s[2 * at:2 * (at + n)]), default=0)
        rows.append(row)
    return rows


def tones(rows, gap):
    """The sounds between silences: (tones, pieces of 100 ms), and what is wrong."""
    out, bad = [], []
    for i, r in enumerate(rows):
        on = tuple(hz for hz in (440, 1000, 3000) if r["%dL" % hz] > 5800)
        if any(abs(r["%dL" % hz] - r["%dR" % hz]) > 60 for hz in (440, 1000, 3000)):
            bad.append("left and right differ at %d: %s" % (i, r))
        if not on:
            continue
        if out and out[-1][0] == on and i - out[-1][2] <= 1 + gap:
            out[-1][1:] = [out[-1][1] + 1, i]
        else:
            out.append([on, 1, i])
    return [(o[0], o[1]) for o in out], bad


def joined(found, expect):
    """For a machine whose time was the host's: QEMU's codec drops pieces then,
    of what any system plays, so gaps and exact lengths say nothing. Left are
    which tones sound, in which order, and at least half of each."""
    def one(l):
        out = []
        for on, n in l:
            if out and out[-1][0] == on:
                out[-1][1] += n
            else:
                out.append([on, n])
        return out
    f, e = one(found), one(expect)
    return [x[0] for x in f] == [x[0] for x in e] and all(2 * x[1] >= y[1] for x, y in zip(f, e))


def lines(out, kind):
    return [l for n in (kind, kind + "-capture") for l in open(os.path.join(out, n + ".log")) if l.startswith("S ")]


if __name__ == "__main__":
    out, kinds = sys.argv[1], sys.argv[2:] or ["cookie"]
    os.makedirs(out, exist_ok=True)
    os.environ.setdefault("CACHE", os.path.join(m10abi.BUILD, "alpine"))
    os.makedirs(os.environ["CACHE"], exist_ok=True)
    prog = os.path.join(out, "abi")
    subprocess.run(["go", "build", "-trimpath", "-o", prog, "./tests/m14/sound"], cwd=m10abi.ROOT, env=dict(os.environ, GOOS="linux", GOARCH=ARCH, CGO_ENABLED="0"), check=True)
    counted = {}
    for k in kinds:  # one after the other: beside another machine the sound has gaps
        counted[k] = all([boot(k, out, prog, c) for c in (False, True)])
    bad = 0
    # what Linux said, now or when tests/m14/sound/linux.txt was written. The
    # volume at the start is Cookie's own.
    want = open(HERE + "/linux.txt").readlines()
    for k in kinds:
        got = lines(out, k)
        if not counted[k]:  # (how long something took is the host's affair, the rest of the line is not)
            for l in got:
                if "WRONG: " in l:
                    print("%s: a time not judged, the host's clock: %s" % (k, l.rstrip()))
            got = [re.sub(r"WRONG: \d+, not \d+", "about right", l) for l in got]
        for l in difflib.unified_diff(want, got, "linux.txt", k, n=0, lineterm=""):
            if l[:1] in "+-" and l[:3] not in ("+++", "---") and "amixer sget Capture" not in l:
                print(k + ": " + l.rstrip())
                bad += 1
        text = "".join(open(os.path.join(out, k + c + ".log")).read() for c in ("", "-capture"))
        rows = heard(os.path.join(out, k + ".wav"))
        with open(os.path.join(out, k + ".tones"), "w") as f:
            f.writelines(json.dumps(r) + "\n" for r in rows)
        late = re.findall(r"sound: -(\d+) ms were left", text)
        found, wrong = tones(rows, 2 * bool(late))
        if late:  # (a busy machine: said, and not a failure of the sound path; each time costs a piece)
            print("%s: the mixer was late %d times: %s ms" % (k, len(late), " ".join(late)))
        a, b, c, ab = (440,), (1000,), (3000,), (440, 1000)
        expect = [(a, 18), (c, 18), (a, 18)] if k == "linux" else [(a, 18), (c, 18), (a, 3), (ab, 13), (b, 3), (b, 18), (a, 18)]
        if not counted[k]:
            print("%s: gaps and lengths not judged, the host's clock: heard %s" % (k, found))
            if not joined(found, expect):
                wrong.append("heard %s, not %s" % (found, expect))
        elif [f[0] for f in found] != [e[0] for e in expect] or any(f[1] < e[1] - len(late) for f, e in zip(found, expect)):
            wrong.append("heard %s, not %s" % (found, expect))
        if re.findall(r"^exit (\d+)", text, re.M) != ["0"] * (4 if k == "linux" else 6):
            wrong.append("a program failed")
        for w in wrong:
            print(k + ": " + w)
        bad += len(wrong)
        print("%s: %d results, heard %s" % (k, len(got), found))
    sys.exit(bad != 0)
