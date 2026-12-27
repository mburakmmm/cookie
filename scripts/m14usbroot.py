"""m14usbroot.py OUT: Cookie (x86-64) with its root on a memory stick (GPT,
root= not given) and no other disk; a second stick is pulled out while it is
written to and put back (tests/m14/usbroot). Then e2fsck on both. Env: SMP,
CPU, ACCEL, EDK2_CODE, BUILD."""
import json, os, shutil, struct, subprocess, sys, tempfile, threading, time, uuid, zlib
os.environ["ARCH"] = "amd64"
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import m10abi, qmp

ROOT_TYPE = uuid.UUID("4f68bce3-e8cd-4db1-96e7-fbcaf984b709")  # Linux root, x86-64
MIB = 1 << 20


def table(d, parts):
    """Writes a GPT with these partitions (first sector, sectors) on the disk
    d, a bytearray."""
    sectors, entries = len(d) // 512, b""
    for i, (a, n) in enumerate(parts):
        entries += ROOT_TYPE.bytes_le + uuid.uuid4().bytes_le + struct.pack("<QQQ", a, a + n - 1, 0) + ("part%d" % i).encode("utf-16le").ljust(72, b"\0")
    entries = entries.ljust(128 * 128, b"\0")
    guid = uuid.uuid4().bytes_le

    def header(at, other, table):
        h = struct.pack("<8sIIIIQQQQ16sQIII", b"EFI PART", 0x10000, 92, 0, 0, at, other, 34, sectors - 34, guid, table, 128, 128, zlib.crc32(entries))
        return (h[:16] + struct.pack("<I", zlib.crc32(h)) + h[20:]).ljust(512, b"\0")
    struct.pack_into("<B3sB3sII", d, 446, 0, b"", 0xee, b"", 1, sectors - 1)
    first, last = b"\x55\xaa" + header(1, sectors - 1, 2) + entries, entries + header(sectors - 1, 1, sectors - 33)
    d[510:510 + len(first)] = first
    d[-len(last):] = last


def gpt(path, fs, size):
    """A disk of the given size with fs as its only partition, at 1 MiB."""
    d, b = bytearray(size), open(fs, "rb").read()
    d[MIB:MIB + len(b)] = b
    table(d, [(2048, len(b) // 512)])
    open(path, "wb").write(d)


def main():
    out = os.path.abspath(sys.argv[1])
    os.makedirs(out, exist_ok=True)
    t = tempfile.mkdtemp(prefix="ck", dir="/tmp")
    for d in "sbin", "dev", "proc", "mnt":
        os.makedirs(t + "/r/" + d)
    subprocess.run(["go", "build", "-trimpath", "-o", t + "/r/sbin/init", "./tests/m14/usbroot"], cwd=m10abi.ROOT, check=True, env=dict(os.environ, GOOS="linux", GOARCH="amd64", CGO_ENABLED="0"))
    subprocess.run([m10abi.E2 + "/mke2fs", "-q", "-F", "-t", "ext4", "-b", "4096", "-d", t + "/r", t + "/fs", "64M"], check=True)
    subprocess.run([m10abi.E2 + "/mke2fs", "-q", "-F", "-t", "ext4", t + "/second", "64M"], check=True)
    gpt(t + "/first", t + "/fs", 66 * MIB)
    args = [m10abi.QEMU, "-M", "q35,i8042=off", "-vga", "none", "-cpu", os.environ.get("CPU", "max"), "-accel", os.environ.get("ACCEL", "tcg"), "-m", "1G", "-smp", os.environ.get("SMP", "2"),
            "-nic", "none", "-display", "none", "-monitor", "none", "-serial", "stdio", "-no-reboot", "-qmp", "unix:%s/q,server=on,wait=off" % t,
            "-drive", "if=pflash,format=raw,readonly=on,file=" + os.environ["EDK2_CODE"], "-kernel", m10abi.BUILD + "/cookie-m00.img", "-append", "boot rw",
            "-device", "virtio-rng-pci", "-device", "qemu-xhci,id=x", "-device", "usb-hub,bus=x.0,port=1"]
    for n in "first", "second":
        args += ["-blockdev", json.dumps({"driver": "raw", "node-name": n, "file": {"driver": "file", "filename": t + "/" + n}})]
    args += ["-device", "usb-storage,bus=x.0,port=2,drive=first", "-device", "usb-storage,id=two,bus=x.0,port=1.3,drive=second"]
    ok = False
    with open(out + "/serial.log", "w") as log:
        p = subprocess.Popen(args, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
        timer = threading.Timer(120, p.kill)
        timer.start()
        q = qmp.QMP(t + "/q")
        for line in iter(p.stdout.readline, b""):
            line = line.decode(errors="replace").replace("\r", "")
            log.write(line)
            log.flush()
            if line.startswith("USBROOT"):
                print(line, end="")
            if line == "PULL\n":
                time.sleep(1)
                q.cmd("device_del", id="two")
            elif line == "PUT\n":
                for i in range(50):  # (QEMU takes the first one away in its own time)
                    try:
                        q.cmd("device_add", driver="usb-storage", id="two", bus="x.0", port="1.3", drive="second")
                        break
                    except RuntimeError as e:
                        log.write("qmp: %s\n" % e)
                        time.sleep(0.1)
        p.wait()
        timer.cancel()
    with open(t + "/first", "rb") as f, open(t + "/fs", "wb") as g:
        f.seek(MIB)
        g.write(f.read(64 * MIB))
    for n in "fs", "second":
        r = subprocess.run([m10abi.E2 + "/e2fsck", "-fn", t + "/" + n], capture_output=True, text=True)
        open("%s/fsck-%s.txt" % (out, n), "w").write(r.stdout + r.stderr)
        print("FSCK", n, "clean" if r.returncode == 0 else "errors")
    shutil.rmtree(t)


if __name__ == "__main__":
    main()
