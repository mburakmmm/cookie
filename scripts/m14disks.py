"""m14disks.py OUT [cookie] [linux] [stall] [readonly]: the PC's own disks
(tests/m14/disks, x86-64) on Cookie and on Linux 6.12: two NVMe controllers,
one with two namespaces, and three SATA disks; GPT, MBR and none, a sector
that cannot be read. What is on the disks afterwards is compared too.
stall: Cookie with disks that stop answering for longer than a command may
take. readonly: Cookie without cookie.disks=rw, nothing may change.
Env: SMP, CPU, ACCEL, EDK2_CODE, BUILD. Exit 1 on a difference."""
import difflib, hashlib, json, os, random, shutil, struct, subprocess, sys, tempfile, threading, time
os.environ["ARCH"] = "amd64"
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import m10abi, m14usb, m14usbroot, qmp

MODS = ["nvme/common/nvme-auth", "nvme/host/nvme-core", "nvme/host/nvme", "scsi/scsi_common", "scsi/scsi_mod", "scsi/sd_mod", "ata/libata", "ata/libahci", "ata/ahci",
        "/lib/crc16", "/lib/libcrc32c", "/crypto/crc32c_generic", "/fs/mbcache", "/fs/jbd2/jbd2", "/fs/ext4/ext4"]
MIB = 1 << 20
DISKS = ["nv0a", "nv0b", "nv1", "sata0", "sata1", "sata2"]


def noise(seed, n):
    return random.Random(seed).randbytes(n)


def make(t):
    os.makedirs(t + "/r")
    open(t + "/r/hello", "w").write("hello from the disk")
    subprocess.run([m10abi.E2 + "/mke2fs", "-q", "-F", "-t", "ext4", "-b", "4096", "-U", "11111111-2222-3333-4444-555555555555", "-E", "hash_seed=11111111-2222-3333-4444-555555555556",
                    "-d", t + "/r", t + "/fs", "16M"], check=True, env=dict(os.environ, SOURCE_DATE_EPOCH="1700000000"))
    fs = open(t + "/fs", "rb").read()
    for i, n in enumerate(DISKS):
        d = bytearray(noise(i, 32 * MIB if n in ("nv0a", "sata0") else 20 * MIB))
        d[:MIB] = bytes(MIB)
        d[-MIB:] = bytes(MIB)
        parts = [(1, 9), (10, 16)]
        if n in ("nv0a", "sata0"):
            d[10 * MIB:26 * MIB] = fs
            m14usbroot.table(d, [(a * 2048, b * 2048) for a, b in parts])
        elif n in ("nv1",):
            struct.pack_into("<I", d, 440, 0x12345678)
            for k, (a, b) in enumerate(((1, 2), (4, 10))):
                struct.pack_into("<B3sB3sII", d, 446 + 16 * k, 0, b"", 0x83, b"", a * 2048, b * 2048)
            d[510:512] = b"\x55\xaa"
        open("%s/%s" % (t, n), "wb").write(d)


def boot(kind, out, prog, images):
    t = tempfile.mkdtemp(prefix="ck", dir="/tmp")
    for n in DISKS:
        shutil.copy(images + "/" + n, t + "/" + n)
    base = os.path.join(out, kind)
    args = [m10abi.QEMU, "-M", "q35,i8042=off", "-vga", "none", "-cpu", os.environ.get("CPU", "max"), "-accel", os.environ.get("ACCEL", "tcg"), "-m", "1G", "-smp", os.environ.get("SMP", "2"),
            "-nic", "none", "-display", "none", "-monitor", "none", "-serial", "stdio", "-no-reboot", "-qmp", "unix:%s/q,server=on,wait=off" % t]
    if kind == "linux":
        ref, have = m14usb.modules(MODS)
        open(t + "/order", "w").write("\n".join(os.path.basename(m) + ".ko" for m in MODS))
        subprocess.run([sys.executable, "-I", m10abi.ROOT + "/scripts/mkcpio.py", t + "/cpio", "/init=" + prog, "/mods/order=" + t + "/order"] +
                       ["/mods/%s.ko=%s" % (os.path.basename(m), p) for m, p in have.items()], check=True)
        args += ["-kernel", ref + "/Image", "-initrd", t + "/cpio", "-append", "console=ttyS0 rdinit=/init quiet loglevel=1"]
    else:
        os.makedirs(t + "/r/sbin")
        for d in "dev", "proc":
            os.mkdir(t + "/r/" + d)
        shutil.copy(prog, t + "/r/sbin/init")
        subprocess.run([m10abi.E2 + "/mke2fs", "-q", "-F", "-t", "ext4", "-d", t + "/r", t + "/root", "32M"], check=True)
        more = {"cookie": " cookie.disks=rw", "stall": " cookie.disks=rw cookie.disk_timeout=2s disks=stall", "readonly": " disks=readonly"}[kind]
        args += ["-kernel", m10abi.BUILD + "/cookie-m00.img", "-append", "boot root=/dev/vda rootfstype=ext4 rw" + more,
                 "-drive", "file=%s/root,if=none,format=raw,id=d0" % t, "-device", "virtio-blk-pci,drive=d0", "-device", "virtio-rng-pci",
                 "-drive", "if=pflash,format=raw,readonly=on,file=" + os.environ["EDK2_CODE"]]
    if kind == "stall":
        args += ["-object", json.dumps({"qom-type": "throttle-group", "id": "slow"})]
    for n in DISKS:
        d = {"driver": "raw", "node-name": n, "file": {"driver": "file", "filename": t + "/" + n}}
        if kind == "stall":
            d = {"driver": "throttle", "throttle-group": "slow", "node-name": n, "file": dict(d, **{"node-name": n + "-raw"})}
        elif n in ("nv0b", "sata2"):  # one bad sector
            d["file"] = {"driver": "blkdebug", "image": d["file"], "inject-error": [{"event": "none", "iotype": "read", "sector": 5000, "errno": 5, "once": False}]}
        args += ["-blockdev", json.dumps(d)]
    args += ["-device", "nvme,id=nv,serial=COOKIE1", "-device", "nvme-ns,bus=nv,drive=nv0a,nsid=1", "-device", "nvme-ns,bus=nv,drive=nv0b,nsid=2",
             "-device", "nvme,id=nw,serial=COOKIE2,drive=nv1", "-device", "ide-hd,bus=ide.0,drive=sata0", "-device", "ide-hd,bus=ide.2,drive=sata1",
             "-device", "ide-cd,bus=ide.3", "-device", "ide-hd,bus=ide.5,drive=sata2"]
    with open(base + ".log", "w") as log:
        p = subprocess.Popen(args, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
        timer = threading.Timer(150, p.kill)
        timer.start()
        q = qmp.QMP(t + "/q")
        for line in iter(p.stdout.readline, b""):
            line = line.decode(errors="replace").replace("\r", "")
            log.write(line)
            log.flush()
            if line == "STALL\n":
                def slow(n):
                    q.cmd("qom-set", path="/objects/slow", property="limits", value={"bps-total": n, "bps-total-max": n})
                try:
                    slow(10000)  # (a 64 KiB command waits longer than the driver does; QEMU 10 waits for it in a reset, so not for ever)
                    time.sleep(4.5)
                    slow(0)
                except (OSError, EOFError) as e:  # (QEMU ended: its status is below)
                    print("%s: %s" % (kind, e), flush=True)
        p.wait()
        timer.cancel()
    if p.returncode:
        print("%s: QEMU ended with %d" % (kind, p.returncode), flush=True)
    with open(base + ".after", "w") as f:
        for n in DISKS:
            d = open(t + "/" + n, "rb").read()
            if kind != "readonly" and n in ("nv0a", "sata0"):  # (each kernel lays its files out in its own way)
                open(t + "/fs", "wb").write(d[10 * MIB:26 * MIB])
                r = subprocess.run([m10abi.E2 + "/e2fsck", "-fn", t + "/fs"], capture_output=True)
                f.write("%s file system %s\n" % (n, "clean" if r.returncode == 0 else "damaged"))
                d = d[:10 * MIB] + d[26 * MIB:]
            f.write("%s %s\n" % (n, hashlib.sha256(d).hexdigest()))
    shutil.rmtree(t)


def main():
    out = os.path.abspath(sys.argv[1])
    kinds = sys.argv[2:] or ["cookie", "linux", "stall", "readonly"]
    os.makedirs(out, exist_ok=True)
    prog = os.path.join(out, "disks")
    subprocess.run(["go", "build", "-trimpath", "-o", prog, "./tests/m14/disks"], cwd=m10abi.ROOT, check=True, env=dict(os.environ, GOOS="linux", GOARCH="amd64", CGO_ENABLED="0"))
    images = tempfile.mkdtemp(prefix="ck", dir="/tmp")
    make(images)
    before = "".join("%s %s\n" % (n, hashlib.sha256(open(images + "/" + n, "rb").read()).hexdigest()) for n in DISKS)
    ts = [threading.Thread(target=boot, args=(k, out, prog, images)) for k in kinds]
    [t.start() for t in ts]
    [t.join() for t in ts]
    shutil.rmtree(images)
    bad = 0
    for k in "stall", "readonly":
        if k in kinds:
            print("\n".join(l for l in m10abi.section("%s/%s.log" % (out, k)) or ["%s: did not finish" % k]))
    if "readonly" in kinds:
        same = open(out + "/readonly.after").read() == before
        print("READONLY unchanged", same)
        bad |= not same
    logs = {}
    for k in ("cookie", "linux"):
        lines = m10abi.section("%s/%s.log" % (out, k)) if os.path.exists("%s/%s.log" % (out, k)) else None
        if lines is None:
            sys.exit("m14disks: the run on %s is missing or did not finish" % k)
        logs[k] = [l for l in lines if not l.startswith(("[nvme]", "[ahci]", "[disks]", "[usb]", "qemu-system"))] + open("%s/%s.after" % (out, k)).read().splitlines()
    diff = [l for l in difflib.unified_diff(logs["linux"], logs["cookie"], "linux", "cookie", lineterm="", n=0) if not l.startswith(("---", "+++"))]
    open(out + "/diff.txt", "w").write("\n".join(diff) + "\n")
    print("\n".join(diff[:90]))
    print("DISKS lines=%d differences=%d" % (len(logs["linux"]), len(diff)))
    sys.exit(bool(diff) or bad or len(logs["linux"]) < 50)


if __name__ == "__main__":
    main()
