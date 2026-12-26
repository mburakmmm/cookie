#!/usr/bin/env python3
"""Hang a running guest kernel: freeze.py GDB_SOCKET CONSOLE_LOG TEXT QEMU_PID

When TEXT appears in the console log ("a|b": a, and later b), QEMU's GDB stub stops the machine;
the instruction at every CPU's pc becomes "b ." and all interrupts are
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
PC, CPSR = 32, 33
for attempt in range(200):
    cpus = []
    ids, r = [], cmd("qfThreadInfo")
    while r.startswith("m"):  # one CPU per answer
        ids += r[1:].split(",")
        r = cmd("qsThreadInfo")
    for t in ids:
        cmd("Hg" + t)
        cpus.append((t, reg(PC), reg(CPSR)))
    # All started, at EL1 and in the kernel's code.
    if all(c >> 2 & 3 == 1 and pc >> 47 for _, pc, c in cpus):
        break
    cmd("c", reply=False)
    time.sleep(0.01)
    s.sendall(b"\x03")
    recv()
else:
    raise SystemExit("freeze: the CPUs are never all in the kernel")
for t, pc, cpsr in cpus:
    cmd("Hg" + t)
    for c in ("M%x,4:00000014" % pc, "P%x=%s" % (CPSR, (cpsr | 0x3C0).to_bytes(4, "little").hex())):
        r = cmd(c)
        if r != "OK":
            raise SystemExit("freeze: %s: %r" % (c, r))
    print("frozen: cpu %s pc=%#x pstate=%#x" % (t, pc, cpsr | 0x3C0))
cmd("D")
