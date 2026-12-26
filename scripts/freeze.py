#!/usr/bin/env python3
"""Hang a running guest kernel: freeze.py GDB_SOCKET CONSOLE_LOG TEXT QEMU_PID

When TEXT appears in the console log ("a|b": a, and later b), QEMU's GDB stub stops the machine;
the instruction at every CPU's pc becomes a jump to itself and all interrupts are
masked there, so each CPU loops for ever once the machine goes on. Virtual
time and the devices go on too. The kernel needs no hook for this.
"""
import os, re, signal, socket, sys, time

path, log, text = sys.argv[1], sys.argv[2], sys.argv[3].encode()
at = 0
for part in text.split(b"|"):
    while (i := open(log, "rb").read().find(part, at)) < 0:
        time.sleep(0.02)
    at = i + len(part)
s = socket.socket(socket.AF_UNIX)
s.connect(path)
s.settimeout(10)
buf = b""


def recv():
    """The next packet, without acknowledgements."""
    global buf
    while True:
        m = re.search(rb"\$([^#]*)#[0-9a-f]{2}", buf)
        if m:
            buf = buf[m.end():]
            s.sendall(b"+")
            return m.group(1).decode()
        try:
            d = s.recv(65536)
        except TimeoutError:
            # QEMU itself hangs (HVF: its GDB stub waits for a CPU that
            # sleeps in the hypervisor). Nothing can be learned from this run.
            print("freeze: QEMU does not answer")
            os.kill(int(sys.argv[4]), signal.SIGKILL)
            sys.exit(1)
        if not d:
            raise SystemExit("freeze: the GDB connection closed")
        buf += d


def cmd(c, reply=True):
    s.sendall(b"$" + c.encode() + b"#%02x" % (sum(c.encode()) & 255))
    return recv() if reply else None


def reg(n):
    v = cmd("p%x" % n)
    return int.from_bytes(bytes.fromhex(v), "little")


cmd("qXfer:features:read:target.xml:0,ffb")  # QEMU serves p/P only after this
cmd("?")
X86 = os.environ.get("ARCH") == "amd64"
# Register numbers, the endless loop, and the flags with interrupts masked.
PC, FLAGS = (16, 17) if X86 else (32, 33)
LOOP = "2:ebfe" if X86 else "4:00000014"


def in_kernel(pc, flags):
    """In the kernel's code: at EL1, or in ring 0 (register 18 is CS)."""
    return pc >> 47 and (reg(18) & 3 == 0 if X86 else flags >> 2 & 3 == 1)


def masked(flags):
    return flags & ~0x200 if X86 else flags | 0x3C0


for attempt in range(200):
    cpus = []
    ids, r = [], cmd("qfThreadInfo")
    while r.startswith("m"):  # one CPU per answer
        ids += r[1:].split(",")
        r = cmd("qsThreadInfo")
    for t in ids:
        cmd("Hg" + t)
        pc, flags = reg(PC), reg(FLAGS)
        cpus.append((t, pc, flags, in_kernel(pc, flags)))
    # All started, at EL1 and in the kernel's code.
    if all(c[3] for c in cpus):
        break
    cmd("c", reply=False)
    time.sleep(0.01)
    s.sendall(b"\x03")
    recv()
else:
    raise SystemExit("freeze: the CPUs are never all in the kernel")
for t, pc, flags, _ in cpus:
    cmd("Hg" + t)
    for c in ("M%x,%s" % (pc, LOOP), "P%x=%s" % (FLAGS, masked(flags).to_bytes(4, "little").hex())):
        r = cmd(c)
        if r != "OK":
            raise SystemExit("freeze: %s: %r" % (c, r))
    print("frozen: cpu %s pc=%#x flags=%#x" % (t, pc, masked(flags)))
cmd("D")
